package app_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net/http"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	sshagent "golang.org/x/crypto/ssh/agent"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/internal/app"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
)

// Every topic is pushed (decision CE): whatever changes a topic's source
// says so, and the stream sends the new state at once: within 50 ms, and
// within the 100 ms a bursty topic is held to on top of that for the
// coalesced ones. There is no slow tick to
// fall back on, so a producer that forgot to touch fails here by timing out.

// observeLimit is how long a change may take to reach a client: the budget for
// the topics sent the moment they change, and the coalescing window on top of
// it for the ones that are not.
func observeLimit(topic ladulasv1.ObserveTopic) time.Duration {
	switch topic {
	case ladulasv1.ObserveTopic_OBSERVE_TOPIC_GRANTS,
		ladulasv1.ObserveTopic_OBSERVE_TOPIC_GRANT_USES,
		ladulasv1.ObserveTopic_OBSERVE_TOPIC_ACTIVITY,
		ladulasv1.ObserveTopic_OBSERVE_TOPIC_PEERS:
		return 150 * time.Millisecond
	default:
		return 50 * time.Millisecond
	}
}

func TestObserveEveryProducerTouchesItsTopic(t *testing.T) {
	kids := &fakeChildren{state: ladulasv1.ChildState_CHILD_READY}

	cases := []struct {
		name  string
		topic ladulasv1.ObserveTopic
		grant string
		// setup runs before the stream opens, act after its first event.
		setup func(t *testing.T, inst *instance)
		act   func(t *testing.T, inst *instance)
		// moved says the event carries the change.
		moved func(event *ladulasv1.ObserveEvent) bool
	}{
		{
			name:  "a setting written",
			topic: ladulasv1.ObserveTopic_OBSERVE_TOPIC_SETTINGS,
			act: func(t *testing.T, inst *instance) {
				t.Helper()

				_, err := inst.client.Control().SetSignTimeout(context.Background(),
					connect.NewRequest(&ladulasv1.SetSignTimeoutRequest{
						SignTimeout: durationpb.New(97 * time.Second),
					}))
				if err != nil {
					t.Fatalf("set the signing timeout: %v", err)
				}
			},
			moved: func(event *ladulasv1.ObserveEvent) bool {
				return event.GetSettings().GetPolicy().GetSignTimeout().AsDuration() == 97*time.Second
			},
		},
		{
			name:  "a key generated",
			topic: ladulasv1.ObserveTopic_OBSERVE_TOPIC_KEYS,
			act: func(t *testing.T, inst *instance) {
				t.Helper()

				_, err := inst.client.Control().GenerateKey(context.Background(),
					connect.NewRequest(&ladulasv1.GenerateKeyRequest{Label: "fresh"}))
				if err != nil {
					t.Fatalf("generate a key: %v", err)
				}
			},
			moved: func(event *ladulasv1.ObserveEvent) bool {
				return len(event.GetKeys().GetStored()) == 2
			},
		},
		{
			name:  "a grant made",
			topic: ladulasv1.ObserveTopic_OBSERVE_TOPIC_GRANTS,
			act: func(t *testing.T, inst *instance) {
				t.Helper()

				addGrant(t, inst, "grant-1", time.Hour)
			},
			moved: func(event *ladulasv1.ObserveEvent) bool {
				return len(event.GetGrants().GetGrants()) == 1
			},
		},
		{
			name:  "a grant used",
			topic: ladulasv1.ObserveTopic_OBSERVE_TOPIC_GRANT_USES,
			grant: "grant-1",
			setup: func(t *testing.T, inst *instance) {
				t.Helper()

				addGrant(t, inst, "grant-1", time.Hour)
			},
			act: func(t *testing.T, inst *instance) {
				t.Helper()

				err := inst.Vault().RecordGrantUses([]*ladulasv1.GrantUse{{
					GrantId:   "grant-1",
					RequestId: "used-1",
					UsedAt:    timestamppb.Now(),
				}})
				if err != nil {
					t.Fatalf("record a use: %v", err)
				}
			},
			moved: func(event *ladulasv1.ObserveEvent) bool {
				return event.GetGrantUses().GetUseCount() == 1
			},
		},
		{
			name:  "a peer paired",
			topic: ladulasv1.ObserveTopic_OBSERVE_TOPIC_PEERS,
			act: func(t *testing.T, inst *instance) {
				t.Helper()

				err := inst.Vault().PutPeer(&storepb.TrustRecord{
					Name:        "guppy",
					Fingerprint: "SHA256:guppy",
				})
				if err != nil {
					t.Fatalf("put a peer: %v", err)
				}
			},
			moved: func(event *ladulasv1.ObserveEvent) bool {
				return len(event.GetPeers().GetPeers()) == 1
			},
		},
		{
			name:  "a pairing under way",
			topic: ladulasv1.ObserveTopic_OBSERVE_TOPIC_PAIRINGS,
			act: func(t *testing.T, inst *instance) {
				t.Helper()

				err := inst.Vault().PutPendingPairing(&storepb.PendingPairing{
					SessionId:   "session-1",
					Fingerprint: "SHA256:pairing",
					Name:        "pietro",
				})
				if err != nil {
					t.Fatalf("put a pending pairing: %v", err)
				}
			},
			moved: func(event *ladulasv1.ObserveEvent) bool {
				return len(event.GetPairings().GetPairings()) == 1
			},
		},
		{
			name:  "a secret stored",
			topic: ladulasv1.ObserveTopic_OBSERVE_TOPIC_TOOLS,
			act: func(t *testing.T, inst *instance) {
				t.Helper()

				_, err := inst.client.Control().SetSecret(context.Background(),
					connect.NewRequest(&ladulasv1.SetSecretRequest{Name: "TOKEN", Value: "s3cret"}))
				if err != nil {
					t.Fatalf("set a secret: %v", err)
				}
			},
			moved: func(event *ladulasv1.ObserveEvent) bool {
				return event.GetTools().GetSecrets() == 1
			},
		},
		{
			name:  "a decision logged",
			topic: ladulasv1.ObserveTopic_OBSERVE_TOPIC_ACTIVITY,
			act: func(t *testing.T, inst *instance) {
				t.Helper()

				err := inst.Audit.Append(&ladulasv1.AuditEntry{
					Event: ladulasv1.AuditEvent_AUDIT_EVENT_DECISION,
					Request: &ladulasv1.ApprovalRequest{
						RequestId: "decided-1",
						Kind:      ladulasv1.RequestKind_REQUEST_KIND_SSH_AUTH,
					},
				})
				if err != nil {
					t.Fatalf("append a decision: %v", err)
				}
			},
			moved: func(event *ladulasv1.ObserveEvent) bool {
				entries := event.GetActivity().GetEntries()

				return !event.GetActivity().GetSnapshot() && len(entries) == 1 &&
					entries[0].GetRequest().GetRequestId() == "decided-1"
			},
		},
		{
			name:  "a child going down",
			topic: ladulasv1.ObserveTopic_OBSERVE_TOPIC_CHILDREN,
			setup: func(t *testing.T, inst *instance) {
				t.Helper()

				inst.SetChildren(kids)
			},
			act: func(t *testing.T, inst *instance) {
				t.Helper()

				kids.set(ladulasv1.ChildState_CHILD_RESTARTING)
				inst.ChildrenChanged()
			},
			moved: func(event *ladulasv1.ObserveEvent) bool {
				children := event.GetChildren().GetChildren()

				return len(children) == 1 &&
					children[0].GetState() == ladulasv1.ChildState_CHILD_RESTARTING
			},
		},
		{
			name:  "a request waiting for a person",
			topic: ladulasv1.ObserveTopic_OBSERVE_TOPIC_PENDING,
			setup: func(t *testing.T, inst *instance) {
				t.Helper()

				t.Cleanup(inst.RegisterApprover(&countingHandler{}))
			},
			act: func(t *testing.T, inst *instance) {
				t.Helper()

				ctx, cancel := context.WithCancel(context.Background())
				t.Cleanup(cancel)

				go func() {
					_, _ = inst.Engine().Submit(ctx, waitingRequest())
				}()
			},
			moved: func(event *ladulasv1.ObserveEvent) bool {
				return len(event.GetPending().GetRequests()) == 1
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inst := start(t)

			if tc.setup != nil {
				tc.setup(t, inst)
			}

			o := observe(t, inst)
			o.wantGrant(t, tc.grant, tc.topic)

			if first := o.next(t, 5*time.Second); first.GetTopic() != tc.topic {
				t.Fatalf("the first event is %v", first)
			}

			// The clock starts before the act: a producer that touches
			// inside the act has already started the stream's work, and
			// the budget is from the change to the client.
			acted := time.Now()
			tc.act(t, inst)

			limit := observeLimit(tc.topic)

			for {
				event := o.next(t, time.Second)
				if event.GetTopic() != tc.topic {
					t.Fatalf("an event for %v arrived", event.GetTopic())
				}

				if !tc.moved(event) {
					continue
				}

				if elapsed := time.Since(acted); elapsed > limit {
					t.Errorf("the change took %v to arrive, over %v", elapsed, limit)
				}

				return
			}
		})
	}
}

// What runs out by itself is sent when it does, with nothing written.
func TestObserveAGrantRunningOutIsSent(t *testing.T) {
	inst := start(t)

	addGrant(t, inst, "short", 300*time.Millisecond)

	o := observe(t, inst)
	o.want(t, ladulasv1.ObserveTopic_OBSERVE_TOPIC_GRANTS)

	if grants := o.next(t, 5*time.Second).GetGrants().GetGrants(); len(grants) != 1 {
		t.Fatalf("the first event lists %d grants", len(grants))
	}

	event := o.next(t, 2*time.Second)

	if grants := event.GetGrants().GetGrants(); len(grants) != 0 {
		t.Fatalf("after running out the event lists %d grants", len(grants))
	}
}

func addGrant(t *testing.T, inst *instance, id string, ttl time.Duration) {
	t.Helper()

	now := time.Now()

	err := inst.Vault().AddGrant(&ladulasv1.Grant{
		GrantId:   id,
		CreatedAt: timestamppb.New(now),
		ExpiresAt: timestamppb.New(now.Add(ttl)),
	})
	if err != nil {
		t.Fatalf("add a grant: %v", err)
	}
}

// waitingRequest is a login nothing decides without asking.
func waitingRequest() *ladulasv1.ApprovalRequest {
	return &ladulasv1.ApprovalRequest{
		RequestId: "waiting-1",
		Kind:      ladulasv1.RequestKind_REQUEST_KIND_SSH_AUTH,
		CreatedAt: timestamppb.Now(),
		Key: &ladulasv1.KeyRef{
			Fingerprint: "SHA256:workkey",
			Label:       "work",
			Algorithm:   "ssh-ed25519",
		},
		Requester: &ladulasv1.RequesterInfo{
			InstanceId: "SHA256:instance",
			Local:      true,
			Process:    &ladulasv1.ClientProcess{Pid: 42, Executable: "/usr/bin/ssh"},
		},
		Operation: &ladulasv1.ApprovalRequest_SshAuth{SshAuth: &ladulasv1.SshAuthRequest{
			Username:         "git",
			Service:          "ssh-connection",
			DestinationLabel: "example.net",
		}},
	}
}

// fakeChildren is one child whose state the test sets.
type fakeChildren struct {
	mu    sync.Mutex
	state ladulasv1.ChildState
}

var _ app.Children = (*fakeChildren)(nil)

func (c *fakeChildren) set(state ladulasv1.ChildState) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.state = state
}

func (c *fakeChildren) Status() []*ladulasv1.ChildStatus {
	c.mu.Lock()
	defer c.mu.Unlock()

	return []*ladulasv1.ChildStatus{{Name: "sync", State: c.state}}
}

func (c *fakeChildren) Control(
	string, ladulasv1.ChildAction,
) (*ladulasv1.ChildStatus, error) {
	return nil, app.ErrNoChildren
}

func (c *fakeChildren) Transport(string) http.RoundTripper {
	return http.DefaultTransport
}

// Time passing is not a change (decision CE). Every topic carries instants
// rather than "in 4h 31m" or "last seen 4m ago", so a topic worked out again
// a second later — with a parked key counting down, a grant running, and a
// phone last seen a while ago — is the state already sent, and nothing goes
// out. A field that ticked by itself would be an event every minute that
// carries no news, which is what made the window's old poll deliver with
// nothing having happened.
func TestObserveTimePassingSendsNothing(t *testing.T) {
	inst := start(t)

	addGrant(t, inst, "grant-1", time.Hour)

	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("make a key: %v", err)
	}

	err = inst.Parked.Add(sshagent.AddedKey{
		PrivateKey:   private,
		Comment:      "parked",
		LifetimeSecs: 3600,
	}, nil)
	if err != nil {
		t.Fatalf("park a key: %v", err)
	}

	err = inst.Vault().PutPeer(&storepb.TrustRecord{
		Name:        "phone",
		Fingerprint: "SHA256:phone",
	})
	if err != nil {
		t.Fatalf("put a peer: %v", err)
	}

	var every []ladulasv1.ObserveTopic

	for value := range ladulasv1.ObserveTopic_name {
		if topic := ladulasv1.ObserveTopic(value); topic != ladulasv1.ObserveTopic_OBSERVE_TOPIC_UNSPECIFIED {
			every = append(every, topic)
		}
	}

	o := observe(t, inst)
	o.wantGrant(t, "grant-1", every...)

	seen := map[ladulasv1.ObserveTopic]bool{}
	for len(seen) < len(every) {
		seen[o.next(t, 5*time.Second).GetTopic()] = true
	}

	o.quiet(t, 300*time.Millisecond)

	// Long enough for a second, or a minute's half-minute rounding, to read
	// differently; then every topic worked out again.
	time.Sleep(1100 * time.Millisecond)

	if err := inst.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}

	o.quiet(t, 300*time.Millisecond)
}

// Looking at the pairings introduces nobody. Until 2026-12-16 working the
// topic out called Mesh for a count, Mesh introduces every pair of peers, and
// the store write that queued the notices touched the topic again: a loop
// that ran for as long as a window was open, showed a phone a card for the
// same machine over and over, and wrote a lifecycle line per round. It
// queued 256 notices for one peer inside this test's wait.
func TestObservingPairingsIntroducesNobody(t *testing.T) {
	inst := start(t)

	for _, name := range []string{"guppy", "goldie"} {
		err := inst.Vault().PutPeer(&storepb.TrustRecord{
			Name:        name,
			Fingerprint: "SHA256:" + name,
			Tier:        ladulasv1.PairingTier_PAIRING_TIER_TRUSTED,
			Addresses:   []string{name + ".example:7373"},
		})
		if err != nil {
			t.Fatalf("put a peer: %v", err)
		}
	}

	o := observe(t, inst)
	o.want(t, ladulasv1.ObserveTopic_OBSERVE_TOPIC_PAIRINGS)
	o.next(t, 5*time.Second)

	// Long enough for a loop to show itself; the old one went round
	// hundreds of times in it.
	time.Sleep(2 * time.Second)

	for _, name := range []string{"guppy", "goldie"} {
		if queued := inst.Vault().QueuedNotices("SHA256:" + name); len(queued) > 0 {
			t.Errorf("observing queued %d notices for %s", len(queued), name)
		}
	}
}
