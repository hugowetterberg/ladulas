package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/internal/auditdb"
	"github.com/hugowetterberg/ladulas/pkg/keystore"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// Observe: the window is told, not asking (decision CE, §14).
//
// A stream holds the set of topics its client asked for. It sends a topic's
// whole state when the topic joins the set, and again whenever the state is
// different from what this stream last sent — worked out here, in process,
// from the sources the unary calls read, and compared with proto.Equal, so a
// change that changes nothing a client draws is not sent at all.
//
// When it looks is the hub's business (hub.go): a producer's touch for the
// topics it moved, a lock transition for all of them — and, for what changes
// with time alone, the instant the stream worked out it would (observer.due).

// observeCoalesce is the least time between two events for one bursty topic
// on one stream. It caps an agent's burst at ten events a second instead of
// one per request, and is still well inside the 300 ms a person notices.
const observeCoalesce = 100 * time.Millisecond

// observeRetry is how long a topic that could not be worked out waits
// before it is tried again.
const observeRetry = time.Second

// observeActivityLimit is how many decisions the activity topic's first
// event carries, and the most any later one does.
const observeActivityLimit = 50

// coalescedTopics are sent at most once per observeCoalesce. The others —
// lock, pending, children above all — are sent the moment they change.
var coalescedTopics = map[ladulasv1.ObserveTopic]bool{
	ladulasv1.ObserveTopic_OBSERVE_TOPIC_GRANTS:     true,
	ladulasv1.ObserveTopic_OBSERVE_TOPIC_GRANT_USES: true,
	ladulasv1.ObserveTopic_OBSERVE_TOPIC_ACTIVITY:   true,
	ladulasv1.ObserveTopic_OBSERVE_TOPIC_PEERS:      true,
}

// Observe serves one stream until the client hangs up.
//
// A client that closes its sending side has said it will not change the set,
// not that it is leaving: the stream goes on until the call's context ends.
func (s *controlService) Observe(
	ctx context.Context,
	stream *connect.BidiStream[ladulasv1.ObserveRequest, ladulasv1.ObserveEvent],
) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	sub, unsubscribe := s.app.hub.Subscribe()
	defer unsubscribe()

	requests := make(chan *ladulasv1.ObserveRequest, 1)
	received := make(chan error, 1)

	go func() {
		for {
			req, err := stream.Receive()
			if err != nil {
				received <- err

				return
			}

			select {
			case requests <- req:
			case <-ctx.Done():
				return
			}
		}
	}()

	o := newObserver(s, stream.Send)

	var (
		wait  *time.Timer
		waitC <-chan time.Time
	)

	defer func() {
		if wait != nil {
			wait.Stop()
		}
	}()

	for {
		next, err := o.flush(ctx)
		if err != nil {
			return err
		}

		if wait != nil {
			wait.Stop()
			wait, waitC = nil, nil
		}

		if !next.IsZero() {
			wait = time.NewTimer(time.Until(next))
			waitC = wait.C
		}

		select {
		case <-ctx.Done():
			return nil
		case err := <-received:
			if errors.Is(err, io.EOF) {
				received = nil

				continue
			}

			if ctx.Err() != nil {
				return nil
			}

			return err
		case req := <-requests:
			o.setTopics(req)
		case <-sub.C():
			o.moved()
		case <-waitC:
		}
	}
}

// observer is one stream's memory: what it watches, and what it last sent.
type observer struct {
	s    *controlService
	send func(*ladulasv1.ObserveEvent) error

	wanted  map[ladulasv1.ObserveTopic]bool
	grantID string
	// last is the state last sent per topic, nil for a topic not sent since
	// it joined the set.
	last map[ladulasv1.ObserveTopic]*ladulasv1.ObserveEvent
	// seen is the hub's version of each topic when it was last worked out.
	seen map[ladulasv1.ObserveTopic]uint64
	// sentAt is when each coalesced topic was last sent.
	sentAt map[ladulasv1.ObserveTopic]time.Time
	dirty  map[ladulasv1.ObserveTopic]bool
	// due is when each topic next changes by itself, with nothing written:
	// the first grant to run out, the first ended one to leave the list.
	due map[ladulasv1.ObserveTopic]time.Time
	// activityHead is the audit log's newest row when activity was last
	// read; zero before the first read.
	activityHead int64
	seq          uint64
}

func newObserver(
	s *controlService, send func(*ladulasv1.ObserveEvent) error,
) *observer {
	return &observer{
		s:      s,
		send:   send,
		wanted: map[ladulasv1.ObserveTopic]bool{},
		last:   map[ladulasv1.ObserveTopic]*ladulasv1.ObserveEvent{},
		seen:   map[ladulasv1.ObserveTopic]uint64{},
		sentAt: map[ladulasv1.ObserveTopic]time.Time{},
		dirty:  map[ladulasv1.ObserveTopic]bool{},
		due:    map[ladulasv1.ObserveTopic]time.Time{},
	}
}

// setTopics replaces the set. A topic that was already in it is left alone,
// which is what makes sending the same set twice send nothing; one that
// joined is sent at once.
func (o *observer) setTopics(req *ladulasv1.ObserveRequest) {
	wanted := map[ladulasv1.ObserveTopic]bool{}

	for _, topic := range req.GetTopics() {
		if _, known := ladulasv1.ObserveTopic_name[int32(topic)]; !known ||
			topic == ladulasv1.ObserveTopic_OBSERVE_TOPIC_UNSPECIFIED {
			continue
		}

		wanted[topic] = true
	}

	for topic := range o.wanted {
		if !wanted[topic] {
			o.forget(topic)
		}
	}

	grantUses := ladulasv1.ObserveTopic_OBSERVE_TOPIC_GRANT_USES

	if req.GetGrantId() != o.grantID {
		o.grantID = req.GetGrantId()

		// Another grant is another topic as far as the client is concerned:
		// its state is sent at once, whatever was sent for the last one.
		if o.wanted[grantUses] && wanted[grantUses] {
			o.forget(grantUses)
			delete(o.wanted, grantUses)
		}
	}

	for topic := range wanted {
		if o.wanted[topic] {
			continue
		}

		o.wanted[topic] = true
		o.dirty[topic] = true
	}
}

func (o *observer) forget(topic ladulasv1.ObserveTopic) {
	delete(o.wanted, topic)
	delete(o.last, topic)
	delete(o.seen, topic)
	delete(o.sentAt, topic)
	delete(o.dirty, topic)
	delete(o.due, topic)

	if topic == ladulasv1.ObserveTopic_OBSERVE_TOPIC_ACTIVITY {
		o.activityHead = 0
	}
}

// moved marks the watched topics whose version has moved since they were
// last worked out.
func (o *observer) moved() {
	for topic := range o.wanted {
		if o.s.app.hub.Version(topic) != o.seen[topic] {
			o.dirty[topic] = true
		}
	}
}

// flush works out and sends every dirty topic that may be sent now, and
// returns when the earliest one held back by coalescing may be, or zero when
// none is.
func (o *observer) flush(ctx context.Context) (time.Time, error) {
	var next time.Time

	now := time.Now()

	sooner := func(at time.Time) {
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}

	for topic, at := range o.due {
		if now.Before(at) {
			continue
		}

		delete(o.due, topic)
		o.dirty[topic] = true
	}

	// Dirty topics go out in the enum's order, which puts lock first. A seal
	// or an unlock touches every topic, and a client that heard a sealed key
	// list before the lock would rebuild a page of emptied lists before
	// putting its gate up; map order made that a coin toss.
	order := make([]ladulasv1.ObserveTopic, 0, len(o.dirty))
	for topic := range o.dirty {
		order = append(order, topic)
	}

	slices.Sort(order)

	for _, topic := range order {
		if coalescedTopics[topic] {
			if at, sent := o.sentAt[topic]; sent {
				due := at.Add(observeCoalesce)
				if now.Before(due) {
					sooner(due)

					continue
				}
			}
		}

		delete(o.dirty, topic)

		if err := o.update(ctx, topic); err != nil {
			return time.Time{}, err
		}
	}

	for _, at := range o.due {
		sooner(at)
	}

	return next, nil
}

// update works a topic out and sends it if it changed. A topic that cannot
// be worked out this time is logged and tried again after
// observeRetry, since a quiet store may have no next change to carry it;
// only a failure to send ends the stream.
func (o *observer) update(ctx context.Context, topic ladulasv1.ObserveTopic) error {
	// The version is read before the state, so that a touch arriving while
	// the state is being read marks the topic again rather than being lost.
	o.seen[topic] = o.s.app.hub.Version(topic)

	event, err := o.state(ctx, topic)
	if err != nil {
		o.s.app.log.Debug("an observed topic could not be read",
			"topic", topic.String(), "error", err.Error())

		o.due[topic] = time.Now().Add(observeRetry)

		return nil
	}

	if event == nil {
		return nil
	}

	if at := dueOf(event, time.Now()); at.IsZero() {
		delete(o.due, topic)
	} else {
		o.due[topic] = at
	}

	if topic != ladulasv1.ObserveTopic_OBSERVE_TOPIC_ACTIVITY {
		if previous := o.last[topic]; previous != nil && proto.Equal(previous, event) {
			return nil
		}

		o.last[topic] = event
	}

	o.seq++

	out := proto.CloneOf(event)
	out.Topic = topic
	out.Seq = o.seq

	if coalescedTopics[topic] {
		o.sentAt[topic] = time.Now()
	}

	if err := o.send(out); err != nil {
		return fmt.Errorf("send %s: %w", topic, err)
	}

	return nil
}

// state is a topic's state now, without topic and seq. Nil with no error
// means there is nothing to send, which only activity says.
func (o *observer) state(
	ctx context.Context, topic ladulasv1.ObserveTopic,
) (*ladulasv1.ObserveEvent, error) {
	s := o.s

	switch topic {
	case ladulasv1.ObserveTopic_OBSERVE_TOPIC_LOCK:
		return &ladulasv1.ObserveEvent{State: &ladulasv1.ObserveEvent_Lock{
			Lock: s.observedLock(),
		}}, nil
	case ladulasv1.ObserveTopic_OBSERVE_TOPIC_CHILDREN:
		return &ladulasv1.ObserveEvent{State: &ladulasv1.ObserveEvent_Children{
			Children: &ladulasv1.ObservedChildren{Children: s.app.ChildStatus()},
		}}, nil
	case ladulasv1.ObserveTopic_OBSERVE_TOPIC_PENDING:
		return &ladulasv1.ObserveEvent{State: &ladulasv1.ObserveEvent_Pending{
			Pending: s.observedPending(),
		}}, nil
	case ladulasv1.ObserveTopic_OBSERVE_TOPIC_PEERS:
		return &ladulasv1.ObserveEvent{State: &ladulasv1.ObserveEvent_Peers{
			Peers: s.observedPeers(),
		}}, nil
	case ladulasv1.ObserveTopic_OBSERVE_TOPIC_PAIRINGS:
		pairings, err := s.observedPairings(ctx)
		if err != nil {
			return nil, err
		}

		return &ladulasv1.ObserveEvent{State: &ladulasv1.ObserveEvent_Pairings{
			Pairings: pairings,
		}}, nil
	case ladulasv1.ObserveTopic_OBSERVE_TOPIC_KEYS:
		keys, err := s.observedKeys(ctx)
		if err != nil {
			return nil, err
		}

		return &ladulasv1.ObserveEvent{State: &ladulasv1.ObserveEvent_Keys{
			Keys: keys,
		}}, nil
	case ladulasv1.ObserveTopic_OBSERVE_TOPIC_GRANTS:
		grants, err := s.observedGrants(ctx)
		if err != nil {
			return nil, err
		}

		return &ladulasv1.ObserveEvent{State: &ladulasv1.ObserveEvent_Grants{
			Grants: grants,
		}}, nil
	case ladulasv1.ObserveTopic_OBSERVE_TOPIC_GRANT_USES:
		uses, err := s.observedGrantUses(ctx, o.grantID)
		if err != nil {
			return nil, err
		}

		return &ladulasv1.ObserveEvent{State: &ladulasv1.ObserveEvent_GrantUses{
			GrantUses: uses,
		}}, nil
	case ladulasv1.ObserveTopic_OBSERVE_TOPIC_ENDORSEMENTS:
		endorsements, err := s.observedEndorsements(ctx)
		if err != nil {
			return nil, err
		}

		return &ladulasv1.ObserveEvent{State: &ladulasv1.ObserveEvent_Endorsements{
			Endorsements: endorsements,
		}}, nil
	case ladulasv1.ObserveTopic_OBSERVE_TOPIC_ACTIVITY:
		return o.activity()
	case ladulasv1.ObserveTopic_OBSERVE_TOPIC_SETTINGS:
		return &ladulasv1.ObserveEvent{State: &ladulasv1.ObserveEvent_Settings{
			Settings: s.observedSettings(),
		}}, nil
	case ladulasv1.ObserveTopic_OBSERVE_TOPIC_TOOLS:
		tools, err := s.observedTools(ctx)
		if err != nil {
			return nil, err
		}

		return &ladulasv1.ObserveEvent{State: &ladulasv1.ObserveEvent_Tools{
			Tools: tools,
		}}, nil
	case ladulasv1.ObserveTopic_OBSERVE_TOPIC_UNSPECIFIED:
	}

	return nil, fmt.Errorf("no such topic %v", topic)
}

// activity is the append-only topic: the latest decisions on the first read,
// and after that only the ones written since. Answered while sealed, because
// the audit log is outside the store (decision BP).
func (o *observer) activity() (*ladulasv1.ObserveEvent, error) {
	first := o.last[ladulasv1.ObserveTopic_OBSERVE_TOPIC_ACTIVITY] == nil

	entries, head, err := auditdb.Decisions(
		o.s.app.Config.AuditPath(), o.activityHead, observeActivityLimit)
	if err != nil {
		return nil, err
	}

	o.activityHead = head

	if !first && len(entries) == 0 {
		return nil, nil
	}

	for _, entry := range entries {
		// The diff is the one part of an entry with any size, and a list
		// does not draw it; opening the decision fetches the whole entry.
		if git := entry.GetRequest().GetSshsig().GetGitContext(); git != nil {
			git.Diff = nil
		}
	}

	event := &ladulasv1.ObserveEvent{State: &ladulasv1.ObserveEvent_Activity{
		Activity: &ladulasv1.ObservedActivity{
			Snapshot: first,
			Entries:  entries,
		},
	}}

	// Remembered only as the mark that the snapshot went out.
	o.last[ladulasv1.ObserveTopic_OBSERVE_TOPIC_ACTIVITY] = event

	return event, nil
}

func (s *controlService) observedLock() *ladulasv1.ObservedLock {
	state, since, reason := s.app.StateDetail()

	out := &ladulasv1.ObservedLock{
		State:        state,
		Since:        timestamppb.New(since),
		Reason:       reason,
		Away:         true,
		UnlockPrompt: s.app.UnsealPrompt(),
	}

	if engine := s.app.Engine(); engine != nil {
		out.Away = engine.Away()
	}

	out.PassphraseWrapping, out.KeyringEnrolled = s.wrapping()
	out.InstanceName, out.Fingerprint = s.identity()

	return out
}

func (s *controlService) observedPending() *ladulasv1.ObservedPending {
	engine := s.app.Engine()
	if engine == nil {
		return &ladulasv1.ObservedPending{Sealed: true}
	}

	out := &ladulasv1.ObservedPending{}

	for _, req := range engine.Pending() {
		out.Requests = append(out.Requests, &ladulasv1.PendingRequestSummary{
			RequestId: req.Msg.GetRequestId(),
			Kind:      req.Msg.GetKind(),
			Title:     req.Prompt.Title,
			Subject:   req.Prompt.Subject,
			Requester: req.Msg.GetRequester(),
			CreatedAt: req.Msg.GetCreatedAt(),
		})
	}

	return out
}

func (s *controlService) observedPeers() *ladulasv1.ObservedPeers {
	if !s.app.Unsealed() {
		return &ladulasv1.ObservedPeers{Sealed: true}
	}

	node := s.app.Peer()
	if node == nil {
		// Peering is off: an open store with nobody to list.
		return &ladulasv1.ObservedPeers{}
	}

	return &ladulasv1.ObservedPeers{
		Peers:           node.PeerStatuses(),
		InboundTunnels:  node.InboundTunnels(),
		ListenAddresses: node.Addresses(),
	}
}

func (s *controlService) observedPairings(
	ctx context.Context,
) (*ladulasv1.ObservedPairings, error) {
	if !s.app.Unsealed() {
		return &ladulasv1.ObservedPairings{Sealed: true}, nil
	}

	if s.app.Peer() == nil {
		return &ladulasv1.ObservedPairings{}, nil
	}

	pending, err := s.ListPendingPairings(ctx,
		connect.NewRequest(&ladulasv1.ListPendingPairingsRequest{}))
	if err != nil {
		return nil, err
	}

	// Only the pairings. Until 2026-12-16 this also called Mesh for a count
	// of introductions, and Mesh counts nothing: it introduces every pair of
	// peers, and queueing the notices writes the store. A store write touches
	// every store topic, this one included, so working the topic out caused
	// itself to be worked out again, as fast as the store could be written,
	// for as long as a window was open. Each round gave every pair a fresh
	// session, so a phone was shown a card for the same machine over and
	// over, each one dropped when the other side said it held a different
	// session, and the audit log took a lifecycle line per round. Nothing
	// read the count. Introducing is an act (`ladulas mesh`, a pairing made
	// with mesh on), never a side effect of looking (§14, decision CE).
	return &ladulasv1.ObservedPairings{
		Pairings: pending.Msg.GetPairings(),
	}, nil
}

func (s *controlService) observedKeys(ctx context.Context) (*ladulasv1.ObservedKeys, error) {
	if !s.app.Unsealed() {
		return &ladulasv1.ObservedKeys{Sealed: true}, nil
	}

	stored, err := s.ListStoredKeys(ctx,
		connect.NewRequest(&ladulasv1.ListStoredKeysRequest{}))
	if err != nil {
		return nil, err
	}

	offers, err := s.ListKeyOffers(ctx,
		connect.NewRequest(&ladulasv1.ListKeyOffersRequest{}))
	if err != nil {
		return nil, err
	}

	out := &ladulasv1.ObservedKeys{
		Stored: stored.Msg.GetKeys(),
		Local:  s.app.Parked.List(),
		Offers: offers.Msg.GetOffers(),
	}

	if node := s.app.Peer(); node != nil {
		out.Borrowed = node.BorrowedKeys()
	}

	return out, nil
}

func (s *controlService) observedGrants(ctx context.Context) (*ladulasv1.ObservedGrants, error) {
	if !s.app.Unsealed() {
		return &ladulasv1.ObservedGrants{Sealed: true}, nil
	}

	grants, err := s.ListGrants(ctx, connect.NewRequest(&ladulasv1.ListGrantsRequest{}))
	if err != nil {
		return nil, err
	}

	delegations, err := s.ListDelegations(ctx,
		connect.NewRequest(&ladulasv1.ListDelegationsRequest{}))
	if err != nil {
		return nil, err
	}

	return &ladulasv1.ObservedGrants{
		Grants:      grants.Msg.GetGrants(),
		Ended:       grants.Msg.GetEnded(),
		Delegations: delegations.Msg.GetDelegations(),
	}, nil
}

func (s *controlService) observedGrantUses(
	ctx context.Context, id string,
) (*ladulasv1.ObservedGrantUses, error) {
	if !s.app.Unsealed() {
		return &ladulasv1.ObservedGrantUses{Sealed: true, GrantId: id}, nil
	}

	grants, err := s.ListGrants(ctx, connect.NewRequest(&ladulasv1.ListGrantsRequest{}))
	if err != nil {
		return nil, err
	}

	out := &ladulasv1.ObservedGrantUses{GrantId: id}

	found := func(grant *ladulasv1.Grant) {
		out.Found = true
		out.UseCount = grant.GetUseCount()
		out.Uses = grant.GetRecentUses()
	}

	for _, grant := range grants.Msg.GetGrants() {
		if grant.GetGrantId() == id {
			found(grant)

			return out, nil
		}
	}

	for _, ended := range grants.Msg.GetEnded() {
		if ended.GetGrant().GetGrantId() == id {
			found(ended.GetGrant())

			return out, nil
		}
	}

	return out, nil
}

func (s *controlService) observedEndorsements(
	ctx context.Context,
) (*ladulasv1.ObservedEndorsements, error) {
	if !s.app.Unsealed() {
		return &ladulasv1.ObservedEndorsements{Sealed: true}, nil
	}

	held, err := s.ListEndorsements(ctx,
		connect.NewRequest(&ladulasv1.ListEndorsementsRequest{}))
	if err != nil {
		return nil, err
	}

	return &ladulasv1.ObservedEndorsements{
		Endorsements: held.Msg.GetEndorsements(),
		Retractions:  held.Msg.GetRetractions(),
	}, nil
}

// observedSettings is partly answered while sealed: the policy, the listen
// setting, the tunnel and the locations are outside the store, as the unary
// calls for them already say.
func (s *controlService) observedSettings() *ladulasv1.ObservedSettings {
	out := &ladulasv1.ObservedSettings{
		Policy: s.settings(),
		Listen: s.app.PeerListenState(),
		Tunnel: s.app.TunnelState(),
		Locations: &ladulasv1.InstanceLocations{
			Store:         s.app.Config.StorePath(),
			Policy:        s.app.Config.PolicyPath(),
			AuditLog:      s.app.Config.AuditPath(),
			AgentSocket:   s.app.Config.SocketPath,
			ControlSocket: s.app.Config.ControlSocket,
		},
	}

	vault := s.app.Vault()
	if vault == nil {
		out.Sealed = true

		return out
	}

	out.Keyring = &ladulasv1.KeyringStatusResponse{
		Enrolled:           vault.KeyringEnrolled(),
		PassphraseWrapping: vault.HasPassphraseWrapping(),
	}

	return out
}

func (s *controlService) observedTools(ctx context.Context) (*ladulasv1.ObservedTools, error) {
	if !s.app.Unsealed() {
		return &ladulasv1.ObservedTools{Sealed: true}, nil
	}

	config := s.toolsConfig()

	secrets, err := s.ListSecrets(ctx, connect.NewRequest(&ladulasv1.ListSecretsRequest{}))
	if err != nil {
		return nil, err
	}

	return &ladulasv1.ObservedTools{
		Rules:             s.toolRulesResponse(),
		McpServers:        int32(len(config.GetServers())),    //nolint:gosec // a file of servers does not overflow an int32
		PublishedCommands: int32(len(config.GetCommands())),   //nolint:gosec // likewise
		Secrets:           int32(len(secrets.Msg.GetNames())), //nolint:gosec // likewise
	}, nil
}

// dueOf is when what event says next changes with time alone, zero when
// nothing in it does. Only grants and endorsements run out by themselves;
// everything else changes because something was written, and a write
// touches its topic.
//
// A parked key's lifetime is not here: the agent ends it with a timer of its
// own and says so (agent.LocalKeysOptions.OnEvent), which touches the keys
// topic.
func dueOf(event *ladulasv1.ObserveEvent, now time.Time) time.Time {
	var next time.Time

	consider := func(at time.Time) {
		if !at.After(now) {
			return
		}

		if next.IsZero() || at.Before(next) {
			next = at
		}
	}

	switch state := event.GetState().(type) {
	case *ladulasv1.ObserveEvent_Grants:
		for _, grant := range state.Grants.GetGrants() {
			if grant.GetExpiresAt() != nil {
				consider(grant.GetExpiresAt().AsTime())
			}
		}

		// An ended grant is listed for a day, then leaves the list.
		for _, ended := range state.Grants.GetEnded() {
			if ended.GetEndedAt() != nil {
				consider(ended.GetEndedAt().AsTime().Add(keystore.EndedGrantRetention))
			}
		}

		for _, held := range state.Grants.GetDelegations() {
			if at := held.GetDelegation().GetExpiresAt(); at != nil {
				consider(at.AsTime())
			}
		}
	case *ladulasv1.ObserveEvent_Endorsements:
		for _, held := range state.Endorsements.GetEndorsements() {
			if at := held.GetEndorsement().GetExpiresAt(); at != nil {
				consider(at.AsTime())
			}
		}
	}

	return next
}
