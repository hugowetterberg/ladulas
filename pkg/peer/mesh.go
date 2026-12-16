package peer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"connectrpc.com/connect"
	"golang.org/x/crypto/ssh"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/pkg/identity"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
	"github.com/hugowetterberg/ladulas/pkg/transport"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// The mesh (§7, decision BV): a trusted machine introduces the machines it is
// paired with to each other, and tells them when it has revoked one.
//
// An introduction is half of a pairing made by somebody else, and everything
// after it is the pairing machinery in pending.go, unchanged. The introducer
// mints a session and sends each side what it knows about the other; each
// writes a pending pairing with the other's key pinned on the introducer's
// word, asks its own person (or accepts, see autoAccepts), and the two settle
// over SettlePairing as any pending pairing does. Until the second side has
// its half, its gate refuses the first side's identity at the handshake, which
// the first side's loop reads as unreachable and tries again: nothing is lost
// by the halves arriving at different times.
//
// What the introducer sends waits in an outbox until the recipient has taken
// it: pushed to a machine that can be dialled, on the convergence cadence, and
// collected by one that cannot, on its poll.

// IntroductionWindow is how long a pairing that said to bring in the other
// machines keeps accepting introductions from the machine it paired with,
// without asking. The introductions are sent the moment the pairing
// completes; the window is for a recipient that collects rather than being
// dialled, which is a phone, which is open while somebody pairs it.
const IntroductionWindow = time.Hour

// MeshStore is the mesh's state: the notices this instance owes, and the
// machines it has revoked. keystore.Vault implements it.
type MeshStore interface {
	QueueNotices(queued []*storepb.QueuedNotice) error
	QueuedNotices(recipient string) []*storepb.QueuedNotice
	DropNotices(recipient string, ids []string) (int, error)
	DropNoticesFor(recipient string) (int, error)
	NoteRevoked(revoked *storepb.RevokedPeer) error
	Revoked(fingerprint string) (time.Time, bool)
	ForgetRevoked(fingerprint string) error

	// The introducer's ledger and the recipient's memory of declines
	// (decision CF).
	Introductions() []*storepb.IntroductionEntry
	PutIntroduction(entry *storepb.IntroductionEntry) error
	RemoveIntroduction(session string) error
	DeclinedIntroductions() []*storepb.DeclinedIntroduction
	PutDeclinedIntroduction(declined *storepb.DeclinedIntroduction) error
	ForgetDeclinedIntroduction(subject string) error
	QueueIntroductionNotice(queued *storepb.QueuedNotice) error
	DropSessionNotices(session string) (int, error)
	QueuedNotice(recipient, id string) (*storepb.QueuedNotice, bool)
}

// ErrNoMesh is returned by the mesh's operations on an instance without a
// mesh store.
var ErrNoMesh = errors.New("peer: this instance keeps no mesh state")

// meshKey is the attempted-map key the outbox paces a recipient by.
func meshKey(fingerprint string) string {
	return "mesh\x00" + fingerprint
}

// introducible says whether this instance may introduce a peer: it is
// trusted for it, which is a trusted peer or an agent machine it approves
// for. A record from before the tiers never qualifies, as for administration.
func introducible(record *storepb.TrustRecord) bool {
	switch trust.TierFromWire(record.GetTier()) {
	case trust.TierTrusted, trust.TierPeerAgent:
		return true
	case trust.TierThisAgent, trust.TierUnspecified:
	}

	return false
}

// introductionTier is how a records x, when this instance introduces them,
// and whether the two may be introduced at all: two trusted machines are
// trusted to each other, an agent machine is approved for by a trusted one,
// and two agent machines have nothing to pair for. Nor do two machines
// neither of which can be dialled — two phones — because a pairing is
// settled, and a paired machine reached, by one side dialling the other.
func introductionTier(a, x *storepb.TrustRecord) (trust.Tier, bool) {
	ta := trust.TierFromWire(a.GetTier())
	tx := trust.TierFromWire(x.GetTier())

	switch {
	case !introducible(a) || !introducible(x):
		return trust.TierUnspecified, false
	case a.GetFingerprint() == x.GetFingerprint():
		return trust.TierUnspecified, false
	case !reachable(a.GetAddresses(), a.GetTunnel()) &&
		!reachable(x.GetAddresses(), x.GetTunnel()):
		return trust.TierUnspecified, false
	case ta == trust.TierTrusted && tx == trust.TierTrusted:
		return trust.TierTrusted, true
	case ta == trust.TierTrusted && tx == trust.TierPeerAgent:
		return trust.TierPeerAgent, true
	case ta == trust.TierPeerAgent && tx == trust.TierTrusted:
		return trust.TierThisAgent, true
	}

	return trust.TierUnspecified, false
}

// unmeetable is why two machines that never listen are not paired.
const unmeetable = "neither machine can dial the other, so they cannot pair"

// reachable says whether anybody could dial a machine with these addresses
// and this tunnel offer: a direct address, or an offer that names a server.
// A phone has neither, since it never listens and its offer is a client key
// only (decision BA). Whether this instance itself could raise a client
// against the offer is beside the point: the question is about the two
// machines being introduced, not about the introducer.
func reachable(addresses []string, offer *ladulasv1.TunnelOffer) bool {
	return len(trust.DirectAddresses(addresses)) > 0 || trust.TunnelServes(offer)
}

// introduction is what this instance tells a recipient about a subject.
func introduction(
	session string, subject *storepb.TrustRecord, tier trust.Tier,
) *ladulasv1.Introduction {
	return &ladulasv1.Introduction{
		SessionId:         session,
		IdentityPublicKey: subject.GetIdentityPublicKey(),
		Name:              subject.GetName(),
		Addresses:         trust.DirectAddresses(subject.GetAddresses()),
		Tunnel:            proto.CloneOf(subject.GetTunnel()),
		Tier:              trust.TierToWire(tier),
		SubjectPairedAt:   subject.GetPairedAt(),
	}
}

// introducePairs introduces each pair through the ledger (decision CF): the
// pair's one session, reused, and a half queued to each side that needs one.
// It returns the pairs it introduced in words.
func (n *Node) introducePairs(pairs [][2]*storepb.TrustRecord) ([]string, error) {
	if n.mesh == nil {
		return nil, ErrNoMesh
	}

	var named []string

	for _, pair := range pairs {
		introduced, err := n.introducePair(pair[0], pair[1], false)
		if err != nil {
			return named, err
		}

		if introduced {
			named = append(named, pair[0].GetName()+" ↔ "+pair[1].GetName())
		}
	}

	if len(named) == 0 {
		return nil, nil
	}

	n.engine.LogLifecycle("introduced " + strings.Join(named, ", "))
	n.pokeConvergence()

	return named, nil
}

// MeshAll introduces every pair of the machines this instance is trusted for
// (decision BV). A pair that is already paired is told so by its recipients
// and nothing changes; that is what lets this send every pair without first
// asking who knows whom. A pair keeps its ledger entry and session across
// runs, and one closed by a decline stays closed (decision CF).
func (n *Node) MeshAll() ([]string, error) {
	peers := n.trust.Peers()

	var pairs [][2]*storepb.TrustRecord

	for i, a := range peers {
		for _, x := range peers[i+1:] {
			pairs = append(pairs, [2]*storepb.TrustRecord{a, x})
		}
	}

	return n.introducePairs(pairs)
}

// meshNew introduces a peer this instance has just paired with to the others,
// when the pairing said to.
func (n *Node) meshNew(record *storepb.TrustRecord) {
	if n.mesh == nil || !introducible(record) {
		return
	}

	var pairs [][2]*storepb.TrustRecord

	for _, other := range n.trust.Peers() {
		if other.GetFingerprint() != record.GetFingerprint() {
			pairs = append(pairs, [2]*storepb.TrustRecord{record, other})
		}
	}

	if _, err := n.introducePairs(pairs); err != nil {
		n.log.Error("could not introduce a new peer to the others",
			"peer", record.GetName(), "error", err.Error())
	}
}

// Mesh is the control call behind `ladulas mesh`.
func (n *Node) Mesh(
	_ context.Context, req *connect.Request[ladulasv1.MeshRequest],
) (*connect.Response[ladulasv1.MeshResponse], error) {
	var (
		pairs []string
		err   error
	)

	switch again := req.Msg.GetAgain(); len(again) {
	case 0:
		pairs, err = n.MeshAll()
	case 2:
		var pair string

		pair, err = n.MeshAgain(again[0], again[1])
		if errors.Is(err, trust.ErrNoSuchPeer) {
			return nil, connect.NewError(connect.CodeNotFound, err)
		}

		pairs = []string{pair}
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument,
			errors.New("asking again names exactly two machines"))
	}

	if err != nil {
		if errors.Is(err, ErrNoMesh) {
			return nil, connect.NewError(connect.CodeUnimplemented, err)
		}

		return nil, connect.NewError(connect.CodeInternal, err)
	}

	return connect.NewResponse(&ladulasv1.MeshResponse{
		Introductions: int32(2 * len(pairs)), //nolint:gosec // bounded by the peer count squared
		Pairs:         pairs,
	}), nil
}

// deliverNotices takes queued notices to the recipients that can be dialled,
// on the convergence cadence. A recipient that cannot be dialled is a phone,
// which collects its own.
func (n *Node) deliverNotices(ctx context.Context) {
	if n.mesh == nil {
		return
	}

	byRecipient := map[string][]*storepb.QueuedNotice{}

	for _, q := range n.mesh.QueuedNotices("") {
		byRecipient[q.GetRecipient()] = append(byRecipient[q.GetRecipient()], q)
	}

	for recipient, queued := range byRecipient {
		if ctx.Err() != nil {
			return
		}

		record, ok := n.trust.Peer(recipient)
		if !ok {
			// Revoked since it was queued, or never paired: nothing is owed a
			// machine this one does not trust.
			if _, err := n.mesh.DropNoticesFor(recipient); err != nil {
				n.log.Warn("could not drop notices for a peer that is gone",
					"peer", recipient, "error", err.Error())
			}

			continue
		}

		if !n.dialable(record) || !n.dueFor(meshKey(recipient)) {
			continue
		}

		n.deliverTo(ctx, record, queued)
	}

	// A machine with an open introduction that reports is dialled for its
	// report even with nothing queued: a report is how the ledger learns
	// anything (decision CF).
	for _, recipient := range n.reportRecipients() {
		if ctx.Err() != nil {
			return
		}

		if _, queued := byRecipient[recipient]; queued {
			continue
		}

		record, ok := n.trust.Peer(recipient)
		if !ok || !n.dialable(record) || !n.dueFor(meshKey(recipient)) {
			continue
		}

		n.deliverReportsTo(ctx, record)
	}

	n.tendIntroductions()
}

// dueFor paces one recipient by the pairing retry, as shouldSettle does a
// session.
func (n *Node) dueFor(key string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()

	last, seen := n.attempted[key]
	if seen && time.Since(last) < n.retry {
		return false
	}

	n.attempted[key] = time.Now()

	return true
}

func (n *Node) deliverTo(
	ctx context.Context, record *storepb.TrustRecord, queued []*storepb.QueuedNotice,
) {
	ctx, cancel := context.WithTimeout(ctx, settleTimeout)
	defer cancel()

	notices := make([]*ladulasv1.Notice, 0, len(queued))
	for _, q := range queued {
		notices = append(notices, n.handout(q.GetNotice()))
	}

	var (
		results []*ladulasv1.NoticeResult
		reports []*ladulasv1.IntroductionReport
		capable bool
	)

	err := n.call(ctx, record, func(
		ctx context.Context, client *http.Client, baseURL string,
	) error {
		resp, err := ladulasv1connect.NewMeshServiceClient(client, baseURL).
			DeliverNotices(ctx, connect.NewRequest(
				&ladulasv1.DeliverNoticesRequest{Notices: notices}))
		if err != nil {
			return err //nolint:wrapcheck // call wraps it with the address
		}

		results = resp.Msg.GetResults()
		reports = resp.Msg.GetReports()
		capable = resp.Msg.GetReportsIntroductions()

		return nil
	})
	if err != nil {
		n.log.Debug("could not deliver notices",
			"peer", record.GetName(), "error", err.Error())

		return
	}

	n.noteResults(record, results)
	n.noteReports(record, reports, capable)
}

// noteResults forgets the notices a recipient answered, and logs what it
// made of them.
func (n *Node) noteResults(record *storepb.TrustRecord, results []*ladulasv1.NoticeResult) {
	// What the recipient made of each introduction, before the notices
	// are forgotten and with them what each result was about.
	n.noteNoticeResults(record.GetFingerprint(), results)

	ids := make([]string, 0, len(results))

	for _, result := range results {
		ids = append(ids, result.GetId())

		if result.GetOutcome() == ladulasv1.NoticeOutcome_NOTICE_OUTCOME_REFUSED {
			n.log.Info("a peer refused a notice",
				"peer", record.GetName(), "reason", result.GetReason())
		}
	}

	if _, err := n.mesh.DropNotices(record.GetFingerprint(), ids); err != nil {
		n.log.Warn("could not forget delivered notices",
			"peer", record.GetName(), "error", err.Error())
	}
}

// collectNotices is a collector's half: it asks a peer for what it has
// queued here, takes it, and says what became of it until there is nothing
// left. It runs on the poll, which is the one thing a phone reliably does.
func (n *Node) collectNotices(ctx context.Context, record *storepb.TrustRecord) {
	// Only a machine trusted for this one sends it anything.
	if !trust.Administers(record) {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, settleTimeout)
	defer cancel()

	var results []*ladulasv1.NoticeResult

	// Bounded: each round answers the last, so a peer that keeps handing over
	// the same notices is a peer with a bug, not a reason to spin.
	for round := range 4 {
		var notices []*ladulasv1.Notice

		req := &ladulasv1.CollectNoticesRequest{Results: results}

		// How this machine stands with what the peer introduced, unprompted,
		// in the first request of the poll (decision CF). Only to a machine
		// that administers this one, checked above.
		if round == 0 {
			req.Reports = n.buildReports(record.GetFingerprint())
			req.ReportsIntroductions = true
		}

		err := n.call(ctx, record, func(
			ctx context.Context, client *http.Client, baseURL string,
		) error {
			resp, err := ladulasv1connect.NewMeshServiceClient(client, baseURL).
				CollectNotices(ctx, connect.NewRequest(req))
			if err != nil {
				return err //nolint:wrapcheck // call wraps it with the address
			}

			notices = resp.Msg.GetNotices()

			return nil
		})
		if err != nil {
			// An older peer answers Unimplemented, which is the same as having
			// nothing to hand over.
			n.log.Debug("could not collect notices",
				"peer", record.GetName(), "error", err.Error())

			return
		}

		if len(notices) == 0 {
			return
		}

		results = n.handleNotices(record, notices)
	}
}

// DeliverNotices is the recipient's half of a push.
func (s *peerService) DeliverNotices(
	ctx context.Context, req *connect.Request[ladulasv1.DeliverNoticesRequest],
) (*connect.Response[ladulasv1.DeliverNoticesResponse], error) {
	record, err := s.node.noticeSender(ctx)
	if err != nil {
		return nil, err
	}

	resp := &ladulasv1.DeliverNoticesResponse{
		Results: s.node.handleNotices(record, req.Msg.GetNotices()),
	}

	// How this machine stands with what the caller introduced, after the
	// notices are applied (decision CF). Only to a machine that administers
	// this one: it may already see all of it, and nobody else may.
	if trust.Administers(record) {
		resp.Reports = s.node.buildReports(record.GetFingerprint())
		resp.ReportsIntroductions = true
	}

	return connect.NewResponse(resp), nil
}

// CollectNotices is the sender's half of a collection.
func (s *peerService) CollectNotices(
	ctx context.Context, req *connect.Request[ladulasv1.CollectNoticesRequest],
) (*connect.Response[ladulasv1.CollectNoticesResponse], error) {
	peer := transport.PeerFrom(ctx)
	if peer == nil {
		return nil, connect.NewError(connect.CodeUnauthenticated,
			errors.New("the connection is not authenticated"))
	}

	record, ok := s.node.trust.Peer(peer.Fingerprint)
	if !ok {
		return nil, connect.NewError(connect.CodePermissionDenied, errNotPaired)
	}

	if s.node.mesh == nil {
		return connect.NewResponse(&ladulasv1.CollectNoticesResponse{}), nil
	}

	if results := req.Msg.GetResults(); len(results) > 0 {
		s.node.noteResults(record, results)
	}

	s.node.noteReports(record, req.Msg.GetReports(), req.Msg.GetReportsIntroductions())

	queued := s.node.mesh.QueuedNotices(record.GetFingerprint())

	notices := make([]*ladulasv1.Notice, 0, len(queued))
	for _, q := range queued {
		notices = append(notices, s.node.handout(q.GetNotice()))
	}

	return connect.NewResponse(&ladulasv1.CollectNoticesResponse{Notices: notices}), nil
}

// noticeSender is the record of a machine that may send this one notices: a
// trusted machine, from either side of the tier (decision BV).
func (n *Node) noticeSender(ctx context.Context) (*storepb.TrustRecord, error) {
	peer := transport.PeerFrom(ctx)
	if peer == nil {
		return nil, connect.NewError(connect.CodeUnauthenticated,
			errors.New("the connection is not authenticated"))
	}

	record, ok := n.trust.Peer(peer.Fingerprint)
	if !ok {
		return nil, connect.NewError(connect.CodePermissionDenied, errNotPaired)
	}

	return record, nil
}

// handleNotices applies what a sender handed over, one answer per notice.
func (n *Node) handleNotices(
	sender *storepb.TrustRecord, notices []*ladulasv1.Notice,
) []*ladulasv1.NoticeResult {
	results := make([]*ladulasv1.NoticeResult, 0, len(notices))

	for _, notice := range notices {
		outcome, reason := n.handleNotice(sender, notice)

		results = append(results, &ladulasv1.NoticeResult{
			Id:      notice.GetId(),
			Outcome: outcome,
			Reason:  reason,
		})
	}

	return results
}

func (n *Node) handleNotice(
	sender *storepb.TrustRecord, notice *ladulasv1.Notice,
) (ladulasv1.NoticeOutcome, string) {
	// Only a trusted machine introduces or revokes, written at pairing: a
	// trusted peer, or the trusted machine this agent machine is paired to.
	// The same rule as administration, so a record from before the tiers
	// never qualifies.
	if !trust.Administers(sender) {
		return ladulasv1.NoticeOutcome_NOTICE_OUTCOME_REFUSED,
			"only a trusted machine may introduce or revoke machines here"
	}

	switch body := notice.GetBody().(type) {
	case *ladulasv1.Notice_Introduction:
		return n.acceptIntroduction(sender, body.Introduction)
	case *ladulasv1.Notice_Revocation:
		return n.applyRevocation(sender, body.Revocation)
	case *ladulasv1.Notice_Settled:
		return n.applyIntroductionSettled(sender, body.Settled)
	}

	return ladulasv1.NoticeOutcome_NOTICE_OUTCOME_REFUSED,
		"this instance does not understand that notice"
}

// acceptIntroduction writes an introduction down as a pending pairing.
func (n *Node) acceptIntroduction(
	sender *storepb.TrustRecord, intro *ladulasv1.Introduction,
) (ladulasv1.NoticeOutcome, string) {
	refused := ladulasv1.NoticeOutcome_NOTICE_OUTCOME_REFUSED
	already := ladulasv1.NoticeOutcome_NOTICE_OUTCOME_ALREADY

	key, err := ssh.ParsePublicKey(intro.GetIdentityPublicKey())
	if err != nil {
		return refused, "the introduced machine's key does not parse"
	}

	fingerprint := ssh.FingerprintSHA256(key)

	switch {
	case intro.GetSessionId() == "":
		return refused, "the introduction names no session"
	case fingerprint == n.identity.Fingerprint():
		return already, "that is this machine"
	case fingerprint == sender.GetFingerprint():
		return already, "that is the machine introducing it"
	case n.neverListens &&
		!reachable(intro.GetAddresses(), n.normalizeOffer(intro.GetName(), intro.GetTunnel())):
		// Judged on the offer as this machine would keep it: one whose server
		// it refuses (a region it will not use) reaches nothing from here,
		// and accepting it only to drop it on the next loop is a card that
		// comes and goes (decision CF).
		//
		// Two phones. Neither would ever dial the other, so the pairing
		// could be agreed on both sides and never settled; until
		// 2026-12-15 it was, and both sat waiting with nothing to say why.
		return refused, unmeetable
	}

	// A record paired before the tiers is not a reason to stop. It can never
	// administer, and pairing again is the only way to make it one that can
	// (§7), so answering "already paired" left it stuck at that for good: the
	// mesh offered the pairing again on every run and was turned away every
	// time, saying nothing. The introduction goes ahead as for a stranger,
	// with the same confirmation, and completePending replaces the old record
	// by fingerprint when both sides have said yes. Until then the old record
	// stands and keeps working. The key is the one already paired, so the
	// introducer's word adds nothing about identity here; what is decided is
	// the tier, and that is decided the way any introduction's is.
	if existing, paired := n.trust.Peer(fingerprint); paired &&
		trust.TierFromWire(existing.GetTier()) != trust.TierUnspecified {
		return already, "already paired"
	}

	// The tier, held to the rule from this side. An agent machine is
	// introduced only to trusted machines, which approve for it; a trusted
	// machine to trusted machines and to agent machines it will approve for.
	// Two agent machines are never paired by anybody's word.
	tier := trust.TierFromWire(intro.GetTier())
	senderTier := trust.TierFromWire(sender.GetTier())

	switch {
	case senderTier == trust.TierThisAgent && tier != trust.TierThisAgent:
		return refused, "an agent machine is introduced only to the trusted machines that approve for it"
	case senderTier == trust.TierTrusted &&
		tier != trust.TierTrusted && tier != trust.TierPeerAgent:
		return refused, "that is not a pairing a trusted machine is introduced to"
	}

	// A machine revoked here since the sender paired with it stays revoked:
	// the sender has not heard yet, or disagrees, and either way it is not the
	// sender's word that undoes a revocation made here.
	if n.mesh != nil {
		if revokedAt, revoked := n.mesh.Revoked(fingerprint); revoked &&
			!intro.GetSubjectPairedAt().AsTime().After(revokedAt) {
			return refused, "that machine was revoked here"
		}
	}

	// Somebody here said no to this machine, and nobody asked again on
	// purpose: another run of anybody's mesh, the introducer's re-send, or
	// an agent machine's standing rule does not get to overrule that
	// (decision CF).
	if declined, ok := n.declinedSubject(fingerprint); ok && !intro.GetAskedAgain() {
		return ladulasv1.NoticeOutcome_NOTICE_OUTCOME_DECLINED,
			refusalMessage(declined.GetAnswer(), ladulasv1.PairingAnswer_PAIRING_ANSWER_UNSPECIFIED,
				declined.GetReason())
	}

	n.pairingMu.Lock()
	defer n.pairingMu.Unlock()

	alias := &storepb.IntroductionAlias{
		Introducer:     sender.GetFingerprint(),
		IntroducerName: sender.GetName(),
		SessionId:      intro.GetSessionId(),
		ReceivedAt:     timestamppb.Now(),
		Ledger:         intro.GetLedger(),
		PartnerReports: intro.GetPartnerReports(),
	}

	if existing, pending := n.pendingWith(fingerprint); pending {
		return n.aliasIntroduction(sender, existing, alias, tier)
	}

	// A session is one pairing's name: one already held for another machine
	// is not taken over by an introduction.
	if other, held := n.pendingBySession(intro.GetSessionId()); held &&
		other.GetFingerprint() != fingerprint {
		return refused, "that session belongs to another pairing here"
	}

	accept, why := n.autoAccepts(sender, tier)

	pending := &storepb.PendingPairing{
		SessionId:         intro.GetSessionId(),
		Fingerprint:       fingerprint,
		Name:              intro.GetName(),
		IdentityPublicKey: key.Marshal(),
		Addresses:         trust.DirectAddresses(intro.GetAddresses()),
		MayApprove:        tier.PeerMayApprove(),
		MayRequest:        tier.PeerMayRequest(),
		// Pinned on the sender's word, as a scanned code pins it: there is
		// nothing to compare by hand.
		KeyFromCode: true,
		StartedAt:   timestamppb.Now(),
		Tunnel:      n.pendingOffer(intro.GetName(), intro.GetTunnel()),
		IntroducedBy: &storepb.IntroducedBy{
			Fingerprint: sender.GetFingerprint(),
			Name:        sender.GetName(),
		},
		Aliases: []*storepb.IntroductionAlias{alias},
	}

	if accept {
		pending.OurAnswer = ladulasv1.PairingAnswer_PAIRING_ANSWER_ACCEPTED
		pending.AnsweredAt = timestamppb.Now()
	}

	if err := n.trust.PutPendingPairing(pending); err != nil {
		n.log.Error("could not write down an introduction",
			"peer", intro.GetName(), "error", err.Error())

		return refused, "this machine could not write it down"
	}

	n.log.Info("a machine was introduced",
		"peer", fingerprint, "name", intro.GetName(),
		"by", sender.GetName(), "accepted", accept)

	if accept {
		n.engine.LogLifecycle(fmt.Sprintf("accepted %q, %s, introduced by %q: %s",
			intro.GetName(), fingerprint, sender.GetName(), why))
		n.pokeConvergence()

		return ladulasv1.NoticeOutcome_NOTICE_OUTCOME_ACCEPTED, why
	}

	n.raisePrompt(pending)
	n.pokeConvergence()

	return ladulasv1.NoticeOutcome_NOTICE_OUTCOME_PENDING, "waiting for this machine's person"
}

// aliasIntroduction adds an introducer's word to a pairing already under way
// with the subject (decision CF). Callers hold pairingMu.
//
// Until 2026-12-16 a second introduction of a subject was refused as "already
// under way", or replaced the first when it came from the same introducer;
// two introducers, or one introducer's two runs, therefore left the two sides
// holding different sessions, each asking the other about one it had never
// heard of. An alias is what lets the pairing answer to both. What the alias
// may not do is change what the pairing is: a different tier is deferred
// rather than merged, and the key and the tunnel client key stay the ones the
// first introduction pinned, so a second introducer cannot swap what is
// admitted.
func (n *Node) aliasIntroduction(
	sender *storepb.TrustRecord, existing *storepb.PendingPairing,
	alias *storepb.IntroductionAlias, tier trust.Tier,
) (ladulasv1.NoticeOutcome, string) {
	deferred := ladulasv1.NoticeOutcome_NOTICE_OUTCOME_DEFERRED

	if !introduced(existing) {
		return deferred, "a pairing with it is already under way by code"
	}

	if pendingTier(existing) != tier {
		return deferred, "a pairing with it is already under way at another tier"
	}

	if current := aliasFrom(existing, sender.GetFingerprint()); current != nil &&
		current.GetSessionId() == alias.GetSessionId() &&
		current.GetLedger() == alias.GetLedger() &&
		current.GetPartnerReports() == alias.GetPartnerReports() {
		return pendingOutcome(existing), "already written down"
	}

	updated := withAlias(existing, alias)

	answered := false

	if updated.GetOurAnswer() == ladulasv1.PairingAnswer_PAIRING_ANSWER_UNSPECIFIED {
		if accept, why := n.autoAccepts(sender, tier); accept {
			updated.OurAnswer = ladulasv1.PairingAnswer_PAIRING_ANSWER_ACCEPTED
			updated.AnsweredAt = timestamppb.Now()
			answered = true

			n.engine.LogLifecycle(fmt.Sprintf("accepted %q, %s, introduced by %q: %s",
				existing.GetName(), existing.GetFingerprint(), sender.GetName(), why))
		}
	}

	if err := n.trust.PutPendingPairing(updated); err != nil {
		n.log.Error("could not add an introducer's word to a pairing",
			"peer", existing.GetName(), "error", err.Error())

		return ladulasv1.NoticeOutcome_NOTICE_OUTCOME_REFUSED,
			"this machine could not write it down"
	}

	if answered {
		n.cancelPrompt(existing.GetSessionId())
	}

	n.pokeConvergence()

	return pendingOutcome(updated), "added to the pairing already under way"
}

// pendingOutcome is how a pending pairing stands, as a notice's answer.
func pendingOutcome(pending *storepb.PendingPairing) ladulasv1.NoticeOutcome {
	if pending.GetOurAnswer() == ladulasv1.PairingAnswer_PAIRING_ANSWER_ACCEPTED {
		return ladulasv1.NoticeOutcome_NOTICE_OUTCOME_ACCEPTED
	}

	return ladulasv1.NoticeOutcome_NOTICE_OUTCOME_PENDING
}

// applyIntroductionSettled takes an introducer's word on how the other side of
// an introduction it made stands (decision CF).
//
// Only for the introduction it made: the pending pairing with the subject must
// hold this sender's alias under exactly this session. Anything else is
// dropped without a word, because a trusted peer that did not introduce the
// pair has no standing to say the other side agreed, and an older session's
// settlement has nothing to say about a newer one.
func (n *Node) applyIntroductionSettled(
	sender *storepb.TrustRecord, settled *ladulasv1.IntroductionSettled,
) (ladulasv1.NoticeOutcome, string) {
	already := ladulasv1.NoticeOutcome_NOTICE_OUTCOME_ALREADY

	n.pairingMu.Lock()
	defer n.pairingMu.Unlock()

	pending, ok := n.pendingWith(settled.GetSubject())
	if !ok {
		return already, "no pairing with it is under way here"
	}

	alias := aliasFrom(pending, sender.GetFingerprint())
	if alias == nil || alias.GetSessionId() != settled.GetSessionId() ||
		settled.GetSessionId() == "" {
		return already, "not an introduction of yours that is under way here"
	}

	if settled.GetEnded() {
		reason := "ended by " + sender.GetName()
		if settled.GetReason() != "" {
			reason += ": " + settled.GetReason()
		}

		n.dropAliasLocked(pending, sender.GetFingerprint(), reason)

		return ladulasv1.NoticeOutcome_NOTICE_OUTCOME_APPLIED, ""
	}

	switch answer := settled.GetSubjectAnswer(); answer {
	case ladulasv1.PairingAnswer_PAIRING_ANSWER_ACCEPTED,
		ladulasv1.PairingAnswer_PAIRING_ANSWER_DECLINED,
		ladulasv1.PairingAnswer_PAIRING_ANSWER_WITHDRAWN:
		pending.TheirAnswer = answer
	default:
		return ladulasv1.NoticeOutcome_NOTICE_OUTCOME_REFUSED, "the settlement carries no answer"
	}

	if _, _, err := n.advance(pending, settled.GetReason(), false); err != nil {
		return ladulasv1.NoticeOutcome_NOTICE_OUTCOME_REFUSED, err.Error()
	}

	return ladulasv1.NoticeOutcome_NOTICE_OUTCOME_APPLIED, ""
}

// autoAccepts says whether an introduction is accepted without asking, and
// why (decision BV). Two cases, both of which are a decision somebody already
// made:
//
//   - an agent machine is introduced to a trusted machine by one of its own
//     approvers. Everything an agent machine does is decided by those
//     approvers already, so one of them adding another adds no new trust.
//   - the pairing with the sender said to bring in its other machines, which
//     was this side's person's consent, given on its own pairing screen, for
//     IntroductionWindow afterwards.
func (n *Node) autoAccepts(sender *storepb.TrustRecord, tier trust.Tier) (bool, string) {
	if trust.TierFromWire(sender.GetTier()) == trust.TierThisAgent &&
		tier == trust.TierThisAgent {
		return true, "an agent machine takes the trusted machines its approvers introduce"
	}

	if until := sender.GetAcceptIntroductionsUntil(); until != nil &&
		time.Now().Before(until.AsTime()) {
		return true, "the pairing with " + sender.GetName() + " said to bring in its other machines"
	}

	return false, ""
}

// applyRevocation forgets a machine another trusted machine has revoked.
//
// It does not ask: revoking is the safe direction, and a revocation nobody
// wanted costs a pairing. It is not passed on either: the machine that revoked
// told every machine it is paired with, which in a mesh is everyone.
func (n *Node) applyRevocation(
	sender *storepb.TrustRecord, rev *ladulasv1.Revocation,
) (ladulasv1.NoticeOutcome, string) {
	fingerprint := rev.GetFingerprint()

	switch fingerprint {
	case "":
		return ladulasv1.NoticeOutcome_NOTICE_OUTCOME_REFUSED, "the revocation names no machine"
	case n.identity.Fingerprint():
		return ladulasv1.NoticeOutcome_NOTICE_OUTCOME_REFUSED, "that is this machine"
	case sender.GetFingerprint():
		return ladulasv1.NoticeOutcome_NOTICE_OUTCOME_REFUSED, "a machine does not revoke itself"
	}

	if n.mesh != nil {
		if err := n.mesh.NoteRevoked(&storepb.RevokedPeer{
			Fingerprint: fingerprint,
			Name:        rev.GetName(),
			RevokedAt:   rev.GetRevokedAt(),
			RevokedBy:   sender.GetFingerprint(),
		}); err != nil {
			n.log.Warn("could not remember a revocation",
				"peer", fingerprint, "error", err.Error())
		}
	}

	n.dropPendingFor(fingerprint, "revoked by "+sender.GetName())

	record, paired := n.trust.Peer(fingerprint)
	if !paired {
		return ladulasv1.NoticeOutcome_NOTICE_OUTCOME_ALREADY, "not paired here"
	}

	if err := n.revokeHere(record,
		fmt.Sprintf("revoked the pairing with %q, %s, following %q",
			record.GetName(), fingerprint, sender.GetName())); err != nil {
		return ladulasv1.NoticeOutcome_NOTICE_OUTCOME_REFUSED, err.Error()
	}

	return ladulasv1.NoticeOutcome_NOTICE_OUTCOME_APPLIED, ""
}

// dropPendingFor ends a pending pairing with a machine that has been revoked,
// or that this one can never meet, without holding a refusal for it: nothing
// is owed a revoked machine, and a refusal could not be delivered to the
// other.
func (n *Node) dropPendingFor(fingerprint, reason string) {
	n.pairingMu.Lock()
	defer n.pairingMu.Unlock()

	pending, ok := n.trust.PendingPairing(fingerprint)
	if !ok || pending.GetFingerprint() != fingerprint {
		return
	}

	if _, err := n.trust.RemovePendingPairing(pending.GetSessionId()); err != nil {
		n.log.Debug("a pending pairing was already gone",
			"session", pending.GetSessionId(), "error", err.Error())
	}

	n.cancelPrompt(pending.GetSessionId())
	n.forgetPendingTunnel(pending)

	n.engine.LogLifecycle(fmt.Sprintf("the pairing with %q, %s, ended: %s",
		pending.GetName(), fingerprint, reason))

	n.notifyPairing(pending.GetSessionId(), pairingEvent{
		kind:    pairingEnded,
		message: reason,
	})
}

// revokeHere forgets a peer and drops what it was holding. Both halves are
// necessary: forgetting the record stops the next call being authorized, and
// dropping the connection stops the current one continuing.
func (n *Node) revokeHere(record *storepb.TrustRecord, lifecycle string) error {
	if _, err := n.trust.RemovePeer(record.GetFingerprint()); err != nil {
		return fmt.Errorf("forget the peer: %w", err)
	}

	n.dropPeerKeys(record)
	n.dropPeerHandovers(record)
	n.forgetRecordTunnel(record)

	if n.mesh != nil {
		if _, err := n.mesh.DropNoticesFor(record.GetFingerprint()); err != nil {
			n.log.Warn("could not drop notices for a revoked peer",
				"peer", record.GetName(), "error", err.Error())
		}
	}

	// Its word stops standing behind the pairings it introduced here and
	// that are still under way, and the introductions it was part of here
	// are over (decision CF).
	n.dropAliasesOf(record.GetFingerprint())
	n.closeIntroductionsWith(record.GetFingerprint())

	n.Disconnect(record.GetFingerprint())
	n.Reconcile()

	n.engine.LogLifecycle(lifecycle)

	return nil
}

// propagateRevocation queues a revocation for every machine this one is
// trusted for, and remembers it here (decision BV). It returns how many were
// told.
func (n *Node) propagateRevocation(revoked *storepb.TrustRecord) int {
	if n.mesh == nil {
		return 0
	}

	now := timestamppb.Now()

	if err := n.mesh.NoteRevoked(&storepb.RevokedPeer{
		Fingerprint: revoked.GetFingerprint(),
		Name:        revoked.GetName(),
		RevokedAt:   now,
	}); err != nil {
		n.log.Warn("could not remember a revocation",
			"peer", revoked.GetName(), "error", err.Error())
	}

	var queued []*storepb.QueuedNotice

	for _, record := range n.trust.Peers() {
		if !introducible(record) || record.GetFingerprint() == revoked.GetFingerprint() {
			continue
		}

		queued = append(queued, &storepb.QueuedNotice{
			Recipient: record.GetFingerprint(),
			QueuedAt:  now,
			Notice: &ladulasv1.Notice{
				Id:       identity.NewRequestID(),
				IssuedAt: now,
				Body: &ladulasv1.Notice_Revocation{Revocation: &ladulasv1.Revocation{
					Fingerprint: revoked.GetFingerprint(),
					Name:        revoked.GetName(),
					RevokedAt:   now,
				}},
			},
		})
	}

	if len(queued) == 0 {
		return 0
	}

	if err := n.mesh.QueueNotices(queued); err != nil {
		n.log.Error("could not queue a revocation for the other machines",
			"peer", revoked.GetName(), "error", err.Error())

		return 0
	}

	n.pokeConvergence()

	return len(queued)
}

// introducedBy is the peers the named machine introduced here.
func (n *Node) introducedBy(fingerprint string) []*storepb.TrustRecord {
	var out []*storepb.TrustRecord

	for _, record := range n.trust.Peers() {
		if vouchedBy(record, fingerprint) {
			out = append(out, record)
		}
	}

	return out
}

// vouchedBy says whether a machine's word was behind a record: its first
// introducer, or any of the introducers the pairing stood on (decision CF).
func vouchedBy(record *storepb.TrustRecord, introducer string) bool {
	if record.GetIntroducedBy().GetFingerprint() == introducer {
		return true
	}

	for _, by := range record.GetIntroducers() {
		if by.GetFingerprint() == introducer {
			return true
		}
	}

	return false
}
