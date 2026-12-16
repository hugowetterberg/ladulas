package peer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
)

// The approver's half of poll-on-open (§11).
//
// This is what the phone does when the app opens: dial every instance it has
// agreed to approve for, ask what is waiting, and decide it here. The decision
// itself is the engine's ordinary peer path — the same hard rules, the same
// policy, the same check that the commit shown is the commit being signed, and
// the same human — so what is new is only how the request arrived.
//
// Poll-on-open is the baseline that never goes away (§11): losing every wake-up
// channel degrades to this, and it needs no infrastructure at all. A wake-up
// push, when the wake-up milestone builds one, is an optimization that makes the
// app open sooner.

// DefaultCollectWait is how long a foreground poll holds each call open. It
// makes an open app a real-time approver, which is what "live connection" means
// on a platform that will not let one listen.
const DefaultCollectWait = 30 * time.Second

// Collect runs one round of poll-on-open against every requester.
//
// It returns when it has asked everybody, not when the requests it found have
// been decided: a prompt is a person, and the poll that put it on screen has no
// business waiting for them. Deciding continues on its own, and the answers are
// posted back as they arrive.
func (n *Node) Collect(ctx context.Context, wait time.Duration) error {
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		first error
	)

	// Off the critical path, because the poll below is what somebody opening the
	// app is waiting for and this is bookkeeping. It is here rather than on a
	// timer of its own because a poll is the one thing a phone reliably does,
	// and it happens at exactly the moments a route changes (see wakeup.go) or
	// somebody lends a machine a key (see announcekeys.go). Poll does the same.
	go n.AnnounceWakeups(ctx)
	go n.AnnounceKeys(ctx)

	for _, record := range n.requesters() {
		wg.Add(1)

		go func() {
			defer wg.Done()

			// Before the long poll, because collecting a key is a short call
			// and the poll below holds the connection open for half a minute.
			// A key waiting at a peer is what the wake-up that opened the app
			// was about as often as an approval is (decision S).
			n.collectKeys(ctx, record)

			// And what it has queued for this instance: introductions and
			// revocations, which a machine nobody dials can only collect
			// (decision BV).
			n.collectNotices(ctx, record)

			_, err := n.collectFrom(ctx, record, wait)
			if err == nil || ctx.Err() != nil {
				return
			}

			n.log.Debug("could not collect from a requester",
				"peer", record.GetName(), "error", err.Error())

			mu.Lock()

			if first == nil {
				first = err
			}

			mu.Unlock()
		}()
	}

	wg.Wait()

	return first
}

// reconcileOne runs the delegation round trip against one requester, on its own
// budget. It is not what the caller was waiting for, and a requester that
// cannot be reached for it is a requester still honouring what it holds.
func (n *Node) reconcileOne(ctx context.Context, record *storepb.TrustRecord) {
	if n.delegations == nil || ctx.Err() != nil {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, reconcileTimeout)
	defer cancel()

	if err := n.reconcileWith(ctx, record); err != nil {
		n.log.Debug("could not reconcile delegated grants",
			"peer", record.GetName(), "error", err.Error())
	}
}

// requesters is every peer this instance has agreed to approve for and can
// reach. A peer that is not dialable is one neither side can dial, which is two
// phones paired to each other and nothing this milestone has to solve.
func (n *Node) requesters() []*storepb.TrustRecord {
	var out []*storepb.TrustRecord

	for _, record := range n.trust.Peers() {
		if record.GetMayRequest() && n.dialable(record) {
			out = append(out, record)
		}
	}

	return out
}

// Poll keeps collecting until the context is done.
//
// It is what the app runs while it is in the foreground, and it holds one long
// poll open at every requester, each on a loop of its own. Each poll is idle
// rather than busy, and a requester whose poll failed backs off the same way a
// link does — a phone that walked out of range should be approving again
// within a minute of walking back in.
//
// The loops are independent because a request is only as fast as the poll it
// lands on. Until 2026-12-16 Poll ran rounds: every requester was polled at
// once and the next round started when the slowest had answered. A requester
// that handed over a request had its poll answered at once, and then had no
// poll open until every other requester's thirty seconds were up — so the
// second request from the same machine found nobody listening, waited out the
// wake-up delay (decision CA), and reached a phone that had been connected the
// whole time up to half a minute late. One loop per requester puts a poll
// back the moment the last one is answered.
//
// A requester with something parked answers a poll at once, so while somebody
// is reading a card the long poll is not one: a poll that comes back with the
// request already on screen waits a beat instead, which is the difference
// between one call a second and as many as the link will carry.
func (n *Node) Poll(ctx context.Context, wait time.Duration) {
	var wg sync.WaitGroup

	loops := make(map[string]context.CancelFunc)

	defer func() {
		for _, cancel := range loops {
			cancel()
		}

		wg.Wait()
	}()

	refresh := time.NewTicker(pollRefresh)
	defer refresh.Stop()

	for {
		// Bookkeeping, off the polls' path. It runs as often as the rounds
		// used to, and at once when the loop starts, which is when a route
		// has changed (see wakeup.go) or somebody lent a machine a key (see
		// announcekeys.go).
		go n.AnnounceWakeups(ctx)
		go n.AnnounceKeys(ctx)

		current := make(map[string]bool)

		for _, record := range n.requesters() {
			fingerprint := record.GetFingerprint()
			current[fingerprint] = true

			if loops[fingerprint] != nil {
				continue
			}

			loopCtx, cancel := context.WithCancel(ctx)
			loops[fingerprint] = cancel

			wg.Go(func() {
				n.pollRequester(loopCtx, fingerprint, wait)
			})
		}

		// A requester that is no longer one — unpaired, or no longer
		// dialable — stops being polled.
		for fingerprint, cancel := range loops {
			if !current[fingerprint] {
				cancel()
				delete(loops, fingerprint)
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-refresh.C:
		}
	}
}

// pollRefresh is how often Poll looks for requesters that have come or gone.
const pollRefresh = 30 * time.Second

// pollRequester keeps one long poll open at one requester until the context is
// done or the machine stops being a requester.
func (n *Node) pollRequester(
	ctx context.Context, fingerprint string, wait time.Duration,
) {
	delay := n.floor

	for {
		record := n.requester(fingerprint)
		if record == nil {
			return
		}

		// Before the long poll, because collecting a key is a short call and
		// the poll holds the connection open for half a minute. A key waiting
		// at a peer is what the wake-up that opened the app was about as
		// often as an approval is (decision S). Then what it has queued for
		// this instance: introductions and revocations, which a machine
		// nobody dials can only collect (decision BV).
		n.collectKeys(ctx, record)
		n.collectNotices(ctx, record)

		// While a card from this requester is on screen here, the poll is
		// not held: the requester's set is what says the request ended
		// elsewhere, and a held poll with nothing else waiting would sit on
		// that news for the whole wait. An open poll is woken when a request
		// is unparked (inbox.go, unpark), but this one is usually between
		// polls, in the pause below, when that happens; and an older
		// requester does not wake it at all.
		showing := n.showingFrom(fingerprint)

		pollWait := wait
		if showing {
			pollWait = 0
		}

		withheld, err := n.collectFrom(ctx, record, pollWait)

		if ctx.Err() != nil {
			return
		}

		var pause time.Duration

		switch {
		case err != nil:
			n.log.Debug("could not collect from a requester",
				"peer", record.GetName(), "error", err.Error())

			pause = jitter(delay)

			delay = min(delay*2, n.ceiling)
		case withheld || showing:
			delay = n.floor
			pause = busyPollPause
		default:
			delay = n.floor

			continue
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
	}
}

// requester is the trust record of one requester, read afresh, or nil when the
// machine is no longer one.
func (n *Node) requester(fingerprint string) *storepb.TrustRecord {
	for _, record := range n.requesters() {
		if record.GetFingerprint() == fingerprint {
			return record
		}
	}

	return nil
}

// busyPollPause is how long the foreground loop waits before asking a requester
// that has nothing for it but the request it is already dealing with.
const busyPollPause = time.Second

// given is what this instance answered a collected request with: the signed
// decision, and the signature beside it when the request was for a key this
// instance holds and the requester does not (decision T).
//
// The two travel together for the same reason they are delivered together: a
// redelivery has to be able to repeat the whole answer, and an approval that
// arrived without the signature it promised is no use to the requester.
type given struct {
	approval  *ladulasv1.SignedApproval
	signature []byte
}

// handledRequest is what this instance has already done about a request it took
// out of an inbox.
type handledRequest struct {
	// answer is nil while somebody is still looking at the request, and is the
	// decision once there is one.
	answer *given
	// delivered says the requester has heard it, and delivering that somebody
	// is telling it right now — so that a run of polls produces one attempt
	// rather than one per poll.
	delivered  bool
	delivering bool
	// until is when the requester said it would stop waiting, and therefore
	// when this stops being an answer to anything.
	until time.Time
	// cancel ends the deciding while somebody is still looking, and withdrawn
	// says it was ended because the requester stopped offering the request:
	// there is then nobody to deliver an answer to.
	cancel    context.CancelFunc
	withdrawn bool
}

// claim asks for the right to decide a collected request, and is the whole of
// what makes delivery idempotent.
//
// The entry it leaves behind outlives the deciding, which is the point. A poll
// is answered from the requester's parked set before the approver's answer has
// reached it, and under a relayed link — a phone on 4G, which is the connection
// this is for (§11) — that response can arrive after the answer has been
// delivered and the request unparked. An approver that forgot a request the
// moment it answered would take that response for a new one and put the same
// commit in front of its owner a second time.
func (n *Node) claim(id string, until time.Time) bool {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.forgetStale()

	if _, known := n.handled[id]; known {
		return false
	}

	n.handled[id] = &handledRequest{until: until}

	return true
}

// forgetStale drops what no requester can still be waiting for. Callers hold
// the lock.
func (n *Node) forgetStale() {
	now := time.Now()

	for id, entry := range n.handled {
		if entry.until.After(now) {
			continue
		}

		delete(n.handled, id)
	}
}

// deciding records how to take a collected request off screen while it is
// being decided.
func (n *Node) deciding(id string, cancel context.CancelFunc) {
	n.mu.Lock()
	defer n.mu.Unlock()

	if entry, known := n.handled[id]; known {
		entry.cancel = cancel
	}
}

// wasWithdrawn says whether withdrawMissing ended the deciding.
func (n *Node) wasWithdrawn(id string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()

	entry, known := n.handled[id]

	return known && entry.withdrawn
}

// showingFrom says whether a request from this requester is on screen here,
// still waiting for somebody to answer it.
func (n *Node) showingFrom(fingerprint string) bool {
	prefix := parkKey(fingerprint, "")

	n.mu.Lock()
	defer n.mu.Unlock()

	for id, entry := range n.handled {
		if strings.HasPrefix(id, prefix) && entry.answer == nil &&
			entry.cancel != nil && !entry.withdrawn {
			return true
		}
	}

	return false
}

// withdrawMissing takes off screen every request from this requester that is
// still being decided here and is no longer in its set.
//
// A poll is answered with everything the requester has waiting for this
// instance (inbox.go, pendingApprovals), and the polls to one requester run
// one after another, so a request missing from a later answer has ended at
// the requester: answered by another approver, withdrawn, or timed out. Its
// prompt is cancelled, which is what takes the card and the notification
// down (the bridge dismisses a request whose context ends). Until 2026-12-16
// nothing did, and a request settled at the desk stayed on the phone until
// its own deadline.
func (n *Node) withdrawMissing(
	fingerprint string, pending []*ladulasv1.PendingApproval,
) {
	offered := make(map[string]bool, len(pending))

	for _, item := range pending {
		offered[parkKey(fingerprint, item.GetRequestId())] = true
	}

	prefix := parkKey(fingerprint, "")

	var cancels []context.CancelFunc

	n.mu.Lock()

	for id, entry := range n.handled {
		if !strings.HasPrefix(id, prefix) || offered[id] ||
			entry.answer != nil || entry.cancel == nil || entry.withdrawn {
			continue
		}

		entry.withdrawn = true
		cancels = append(cancels, entry.cancel)
	}

	n.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}
}

// forget takes a request back out, so that a later poll may offer it again. It
// is for the case where nobody was asked anything: a request that could not be
// put to the engine at all has not been decided, and the record of a decision
// would be a lie.
func (n *Node) forget(id string) {
	n.mu.Lock()
	delete(n.handled, id)
	n.mu.Unlock()
}

// answerGiven records the decision, which from here on is the only one this
// request will get from this instance.
func (n *Node) answerGiven(id string, answer *given) {
	n.mu.Lock()
	defer n.mu.Unlock()

	entry, known := n.handled[id]
	if !known {
		return
	}

	entry.answer = answer
}

// answerDelivered records that the requester has it.
func (n *Node) answerDelivered(id string) {
	n.mu.Lock()
	defer n.mu.Unlock()

	entry, known := n.handled[id]
	if !known {
		return
	}

	entry.delivered = true
	entry.delivering = false
}

// answerToRedeliver is the decision a requester is still asking about because
// it never heard it, and claims the job of telling it. A caller that gets an
// answer owes a redeliveryDone.
func (n *Node) answerToRedeliver(id string) *given {
	n.mu.Lock()
	defer n.mu.Unlock()

	entry, known := n.handled[id]
	if !known || entry.answer == nil || entry.delivered || entry.delivering {
		return nil
	}

	entry.delivering = true

	return entry.answer
}

func (n *Node) redeliveryDone(id string) {
	n.mu.Lock()
	defer n.mu.Unlock()

	entry, known := n.handled[id]
	if !known {
		return
	}

	entry.delivering = false
}

// collectFrom asks one requester what it is waiting for, and says whether it
// offered anything this instance already has in hand.
func (n *Node) collectFrom(
	ctx context.Context, record *storepb.TrustRecord, wait time.Duration,
) (bool, error) {
	var pending []*ladulasv1.PendingApproval

	var (
		owed      bool
		addresses []string
		tunnel    *ladulasv1.TunnelOffer
	)

	err := n.call(ctx, record, func(
		ctx context.Context, client *http.Client, baseURL string,
	) error {
		inbox := ladulasv1connect.NewInboxServiceClient(client, baseURL,
			connect.WithReadMaxBytes(maxRequestBytes))

		// The collector's own tunnel offer goes on the poll, because a
		// collector opens no Watch and the poll is the only way back for a
		// rotated key (decision AX).
		resp, err := inbox.FetchPending(ctx, connect.NewRequest(
			&ladulasv1.FetchPendingRequest{
				Wait:   durationpb.New(wait),
				Tunnel: n.offer(),
				// This build's cards draw where a request passed on to
				// it started (decision BY).
				ShowsRelay: true,
			}))
		if err != nil {
			return err //nolint:wrapcheck // call wraps it with the address
		}

		pending = resp.Msg.GetPending()
		owed = resp.Msg.GetGrantActivityWaiting()
		addresses = resp.Msg.GetListenAddresses()
		tunnel = resp.Msg.GetTunnel()

		return nil
	})
	if err != nil {
		return false, err
	}

	// The requester said where it can be dialled, and call has just remembered
	// where it was (decision AQ).
	n.learnAddresses(record.GetFingerprint(), addresses)
	n.learnTunnel(record.GetFingerprint(), tunnel)

	// The requester says it has done things under a delegation that this
	// instance has not been told about, so go and get them. It is bookkeeping
	// and gets its own budget: a card somebody is waiting on has already been
	// handled above.
	if owed {
		n.reconcileOne(ctx, record)
	}

	return n.handleCollected(record, pending), nil
}

// handleCollected is what a poll's answer asks for: decide what is new, deliver
// again what has been decided and not heard, and say whether there was any of
// the second kind.
func (n *Node) handleCollected(
	record *storepb.TrustRecord, pending []*ladulasv1.PendingApproval,
) bool {
	var withheld bool

	n.withdrawMissing(record.GetFingerprint(), pending)

	for _, item := range pending {
		id := item.GetRequestId()
		// By requester and id, not id alone: one request can reach this
		// instance from several machines at once (decision BY), and each of
		// them is owed its own answer, signed over its own bytes. Keyed by id
		// alone, the second was taken for the first and handed its answer.
		key := parkKey(record.GetFingerprint(), id)

		if n.claim(key, time.Now().Add(collectedTimeout(item))) {
			go n.decideCollected(record, item)

			continue
		}

		withheld = true

		// Already this instance's request. Either somebody is looking at it, or
		// it has been answered and the requester is asking again because the
		// answer never arrived — which is a delivery to retry, not a question to
		// ask twice.
		answer := n.answerToRedeliver(key)
		if answer == nil {
			continue
		}

		go n.redeliver(record, id, answer)
	}

	return withheld
}

// decideCollected puts a collected request through this instance's engine and
// posts the answer back.
//
// It runs detached from the poll that found it, under a lifetime of its own:
// the app may well be backgrounded while the prompt is up, and the answer is
// still worth delivering when it comes back.
func (n *Node) decideCollected(
	record *storepb.TrustRecord, item *ladulasv1.PendingApproval,
) {
	ctx, cancel := context.WithTimeout(n.lifetime(), collectedTimeout(item))
	defer cancel()

	key := parkKey(record.GetFingerprint(), item.GetRequestId())

	n.deciding(key, cancel)

	answer, err := n.decideFor(ctx, record, item)

	if n.wasWithdrawn(key) {
		// The requester stopped offering it while it was on screen here, so
		// the prompt has been taken down and nobody is owed an answer. The
		// entry stays until its deadline, so a late poll response that still
		// lists it is not asked again.
		n.log.Debug("a collected request was settled elsewhere",
			"request_id", item.GetRequestId(), "peer", record.GetName())

		return
	}

	if err != nil {
		// Nobody was asked anything, so nothing is remembered: whatever went
		// wrong here may well not go wrong at the next poll.
		n.forget(key)

		n.log.Error("could not decide a collected request",
			"request_id", item.GetRequestId(),
			"peer", record.GetName(), "error", err.Error())

		return
	}

	n.answerGiven(key, answer)

	err = n.answerCollected(ctx, record, item.GetRequestId(), answer)
	if err != nil {
		// The decision stands and is kept. The request is still parked at the
		// requester, which will offer it again at the next poll, and what it is
		// owed then is the answer that has already been given rather than a
		// second question for the person who gave it.
		n.log.Error("could not deliver a decision to a requester",
			"request_id", item.GetRequestId(),
			"peer", record.GetName(), "error", err.Error())

		return
	}

	n.answerDelivered(key)
}

// redeliver takes a decision back to a requester that is still asking about the
// request it answered.
func (n *Node) redeliver(
	record *storepb.TrustRecord, requestID string,
	answer *given,
) {
	key := parkKey(record.GetFingerprint(), requestID)

	defer n.redeliveryDone(key)

	err := n.answerCollected(n.lifetime(), record, requestID, answer)
	if err != nil {
		n.log.Error("could not deliver a decision to a requester again",
			"request_id", requestID,
			"peer", record.GetName(), "error", err.Error())

		return
	}

	n.answerDelivered(key)
}

// lifetime is what a decision runs under: the node's own context, since the app
// may well be backgrounded while the prompt is up and the poll that found the
// request is long gone.
func (n *Node) lifetime() context.Context {
	n.mu.Lock()
	defer n.mu.Unlock()

	if n.ctx == nil {
		return context.Background()
	}

	return n.ctx
}

// collectedTimeout is what the requester said it would wait, bounded so that a
// requester claiming a day cannot leave a prompt on a phone for one.
func collectedTimeout(item *ladulasv1.PendingApproval) time.Duration {
	remaining := item.GetExpiresIn().AsDuration()
	if remaining <= 0 || remaining > maxCollectedTimeout {
		return maxCollectedTimeout
	}

	return remaining
}

// maxCollectedTimeout is the longest a collected request stays on screen. It
// tracks the signing budget in §9: a cap below it takes the prompt off the
// phone while the requester is still waiting, which is the case the budget
// exists for — somebody away from the desk, answering on the phone they had
// with them. It was fifteen minutes against a five-minute budget, so it never
// bit; against an hour it would have been the shorter of the two.
const maxCollectedTimeout = time.Hour

// decideFor is the engine's peer path, with the requester's account of itself
// replaced by what the channel proved — the same substitution RequestApproval
// makes, for the same reason.
func (n *Node) decideFor(
	ctx context.Context, record *storepb.TrustRecord,
	item *ladulasv1.PendingApproval,
) (*given, error) {
	body := item.GetRequest()
	if len(body) == 0 {
		return nil, errors.New("peer: the collected request is empty")
	}

	var msg ladulasv1.ApprovalRequest

	if err := proto.Unmarshal(body, &msg); err != nil {
		return nil, fmt.Errorf("peer: the collected request does not parse: %w", err)
	}

	if msg.GetRequestId() != item.GetRequestId() {
		return nil, errors.New(
			"peer: the collected request is not the one it was listed as")
	}

	// Pairing is settled by the pairing service and never by something picked up
	// out of an inbox; a requester that could raise a pairing prompt this way
	// could ask to be granted anything.
	if msg.GetKind() == ladulasv1.RequestKind_REQUEST_KIND_PAIRING {
		return nil, errors.New("peer: pairing changes are not requested this way")
	}

	requester := &ladulasv1.RequesterInfo{
		InstanceId: record.GetFingerprint(),
		Name:       record.GetName(),
		Local:      false,
		Headless:   msg.GetRequester().GetHeadless(),
		// The process behind the request is the requesting machine's word for
		// it, and it is the requesting machine we distrust (§5, §16).
		Process: msg.GetRequester().GetProcess(),
	}

	// A request that arrived with the bytes to sign is a key of this instance's
	// being borrowed by a requester that cannot hold it (decision T). It goes
	// through the same reconstruction and the same permission check a dialled
	// RemoteSign would have gone through — this is the same function — and the
	// only difference is which side dialled.
	if len(item.GetPayload()) > 0 {
		// The same statement a dialled requester presents, checked by the same
		// code before anything is decided (decision AG).
		n.acceptPresented(record.GetFingerprint(), item.GetEndorsement())

		signed, signature, err := n.signForPeer(ctx, record, requester, &msg,
			body, item.GetPayload(), item.GetWrapSshsig())
		if err != nil {
			return nil, fmt.Errorf("peer: sign a collected request: %w", err)
		}

		return &given{approval: signed, signature: signature}, nil
	}

	msg.Requester = requester

	_, signed, err := n.engine.SubmitPeer(ctx, &msg, body)
	if err != nil {
		return nil, fmt.Errorf("peer: decide a collected request: %w", err)
	}

	return &given{approval: signed}, nil
}

func (n *Node) answerCollected(
	ctx context.Context, record *storepb.TrustRecord,
	requestID string, answer *given,
) error {
	// The answer is worth a moment of its own: the decision has been made and
	// logged, and a context that expired while somebody was reading should not
	// stop it being delivered.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), answerTimeout)
	defer cancel()

	return n.call(ctx, record, func(
		ctx context.Context, client *http.Client, baseURL string,
	) error {
		inbox := ladulasv1connect.NewInboxServiceClient(client, baseURL,
			connect.WithSendMaxBytes(maxRequestBytes))

		_, err := inbox.AnswerPending(ctx, connect.NewRequest(
			&ladulasv1.AnswerPendingRequest{
				RequestId: requestID,
				Approval:  answer.approval,
				Signature: answer.signature,
			}))
		if err != nil {
			return err //nolint:wrapcheck // call wraps it with the address
		}

		return nil
	})
}

// answerTimeout bounds delivering a decision that has already been made.
const answerTimeout = 20 * time.Second
