package approval_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/pkg/approval"
	"github.com/hugowetterberg/ladulas/pkg/identity"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// relayStub is a remote approver that may be passed a request from a peer: a
// device of the same person's that draws where the request started (decision
// BY).
type relayStub struct {
	remoteStub

	draws bool
}

func (h *relayStub) TakesRelayed() bool {
	return h.draws
}

var _ approval.RelayApprover = (*relayStub)(nil)

// fromPeer is a request from Horatio, as this instance's peer service hands it
// to the engine: its requester is what the channel proved.
func fromPeer() *ladulasv1.ApprovalRequest {
	msg := gitSignRequest()
	msg.Requester = &ladulasv1.RequesterInfo{InstanceId: "SHA256:horatio", Name: "Horatio"}
	msg.PayloadSha256 = []byte("the commit")

	return msg
}

func approving(id string) stubHandler {
	return stubHandler{id: id, answer: &approval.Answer{
		Decision: ladulasv1.Decision_DECISION_APPROVE, Reason: "approved at " + id,
	}}
}

// A request from a peer — a borrowed signature, or a decision about a key the
// peer holds — is passed on, one hop, to the devices that draw where it
// started: never back to the machine that sent it, never to a device that
// cannot draw it, and never again once it has been passed on (decision BY).
func TestARequestFromAPeerGoesOneHop(t *testing.T) {
	type fixture struct {
		f     *engineFixture
		phone *relayStub
		self  *relayStub
		old   *relayStub
		plain *remoteStub
	}

	newFixture := func() fixture {
		policy := approval.NewPolicy(&ladulasv1.PolicyDocument{
			Defaults: &ladulasv1.Defaults{SignTimeout: durationOf(2 * time.Second)},
		})
		f := newEngine(t, policy)

		x := fixture{
			f:     f,
			phone: &relayStub{remoteStub: remoteStub{stubHandler: approving("phone"), peer: "SHA256:phone"}, draws: true},
			// The machine the request came from, which also approves for
			// this one: never asked about its own request.
			self: &relayStub{remoteStub: remoteStub{stubHandler: approving("horatio"), peer: "SHA256:horatio"}, draws: true},
			// A device on a build that would draw this instance as the
			// machine asking.
			old:   &relayStub{remoteStub: remoteStub{stubHandler: approving("old"), peer: "SHA256:old"}},
			plain: &remoteStub{stubHandler: approving("plain"), peer: "SHA256:plain"},
		}

		f.engine.Register(x.phone)
		f.engine.Register(x.self)
		f.engine.Register(x.old)
		f.engine.Register(x.plain)

		return x
	}

	for name, submit := range map[string]func(*approval.Engine, *ladulasv1.ApprovalRequest) (*ladulasv1.ApprovalResponse, error){
		"borrowed signature": func(e *approval.Engine, msg *ladulasv1.ApprovalRequest) (*ladulasv1.ApprovalResponse, error) {
			resp, _, err := e.SubmitPeerSigning(context.Background(), msg, nil)

			return resp, err
		},
		"decision": func(e *approval.Engine, msg *ladulasv1.ApprovalRequest) (*ladulasv1.ApprovalResponse, error) {
			resp, _, err := e.SubmitPeer(context.Background(), msg, nil)

			return resp, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			x := newFixture()

			resp, err := submit(x.f.engine, fromPeer())
			if err != nil {
				t.Fatal(err)
			}

			if resp.GetDecision() != ladulasv1.Decision_DECISION_APPROVE || !strings.Contains(resp.GetReason(), "phone") {
				t.Errorf("%v %q, want the phone's approval", resp.GetDecision(), resp.GetReason())
			}

			if x.phone.lastRequest() == nil {
				t.Error("the device was never asked")
			}

			if x.self.lastRequest() != nil {
				t.Error("the machine that asked was asked about its own request")
			}

			if x.old.lastRequest() != nil {
				t.Error("a device that cannot draw the relay was passed the request")
			}

			if x.plain.lastRequest() != nil {
				t.Error("a peer that takes no relayed request was passed one")
			}
		})
	}

	// Once passed on, a request goes no further.
	x := newFixture()

	relayed := fromPeer()
	relayed.Requester = &ladulasv1.RequesterInfo{InstanceId: "SHA256:guppy", Name: "guppy"}
	relayed.Relay = &ladulasv1.Relay{Origin: &ladulasv1.RequesterInfo{InstanceId: "SHA256:horatio", Name: "Horatio"}}

	resp, _, err := x.f.engine.SubmitPeer(context.Background(), relayed, nil)
	if err != nil {
		t.Fatal(err)
	}

	if x.phone.lastRequest() != nil || x.self.lastRequest() != nil {
		t.Error("a request that had been passed on was passed on again")
	}

	if resp.GetDecision() == ladulasv1.Decision_DECISION_APPROVE {
		t.Errorf("a relayed request was approved with nobody here to ask: %q", resp.GetReason())
	}

	// A pairing is settled between two machines at their two screens.
	x = newFixture()

	pairing := fromPeer()
	pairing.Kind = ladulasv1.RequestKind_REQUEST_KIND_PAIRING
	pairing.Operation = &ladulasv1.ApprovalRequest_Pairing{Pairing: &ladulasv1.PairingRequest{}}

	if _, _, err := x.f.engine.SubmitPeer(context.Background(), pairing, nil); err != nil {
		t.Fatal(err)
	}

	if x.phone.lastRequest() != nil {
		t.Error("a pairing was passed on")
	}
}

// On the device, a request another machine passed on is drawn for the machine
// it started on, says whose word that is, and a promise made on it is a
// delegation to the machine that passed it on, about the machine it started on
// (decision BY).
func TestARelayedCardNamesWhereItStartedAndPlacesThePromise(t *testing.T) {
	f := newEngine(t, approval.DefaultPolicy())

	phone := stubHandler{id: "the phone", answer: &approval.Answer{
		Decision: ladulasv1.Decision_DECISION_APPROVE, GrantTTL: time.Hour,
		GrantReach: approval.GrantReachMachine,
	}}
	f.engine.Register(&phone)

	msg := fromPeer()
	msg.Requester = &ladulasv1.RequesterInfo{InstanceId: "SHA256:guppy", Name: "guppy"}
	msg.Relay = &ladulasv1.Relay{
		Origin:     &ladulasv1.RequesterInfo{InstanceId: "SHA256:horatio", Name: "Horatio"},
		RelaySigns: true,
	}
	msg.GetSshsig().GitContext = &ladulasv1.GitContext{RepositoryPath: "/home/u/Projects/ladulas"}

	resp, _, err := f.engine.SubmitPeer(context.Background(), msg, nil)
	if err != nil {
		t.Fatal(err)
	}

	shown := phone.lastRequest()
	if shown == nil {
		t.Fatal("the card was never shown")
	}

	p := shown.Prompt

	if p.Title != "Git signature for Horatio in ladulas" {
		t.Errorf("title %q", p.Title)
	}

	found := false

	for _, d := range p.Details {
		if d.Label == "Requested by" {
			found = d.Value == "Horatio, borrowing guppy's key"
		}
	}

	if !found {
		t.Errorf("no requester line naming where it started: %+v", p.Details)
	}

	if !strings.Contains(strings.Join(p.Warnings, " "), "guppy's word") {
		t.Errorf("no note that where it started is guppy's word: %q", p.Warnings)
	}

	if shown.GrantMachine != "Horatio" {
		t.Errorf("the promise is offered to %q, want Horatio", shown.GrantMachine)
	}

	d, _, err := identity.VerifyDelegation(resp.GetDelegation())
	if err != nil {
		t.Fatalf("no delegation: %v", err)
	}

	if d.GetRequesterFingerprint() != "SHA256:guppy" {
		t.Errorf("delegated to %q, want guppy, which passed it on", d.GetRequesterFingerprint())
	}

	if d.GetScope().GetRequesterInstanceId() != "SHA256:horatio" {
		t.Errorf("a promise about %q, want Horatio", d.GetScope().GetRequesterInstanceId())
	}

	// A relay from anywhere but a peer is dropped: only a machine passing a
	// request on says one.
	local := gitSignRequest()
	local.Relay = &ladulasv1.Relay{Origin: &ladulasv1.RequesterInfo{Name: "somebody"}}

	screen := approving("screen")
	g := newEngine(t, approval.DefaultPolicy())
	g.engine.Register(&screen)

	if _, err := g.engine.Submit(context.Background(), local); err != nil {
		t.Fatal(err)
	}

	if shown := screen.lastRequest(); shown == nil || strings.Contains(shown.Prompt.Title, "somebody") {
		t.Errorf("a local request kept a relay: %+v", shown)
	}
}

// A request that reaches this machine by two roads at once — signed here as a
// holder of the key, and passed on by another holder — is one card on this
// machine's screen. The answer goes to the road the person placed the promise
// on, and the other road is told it was answered elsewhere, which is a report
// rather than a decision (decision BY).
func TestOneRequestByTwoRoadsIsOneCard(t *testing.T) {
	for _, tc := range []struct {
		name    string
		place   string
		toGuppy bool
	}{
		{name: "kept here", place: "", toGuppy: false},
		{name: "kept on guppy", place: "SHA256:guppy", toGuppy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEngine(t, approval.DefaultPolicy())

			screen := &localWaiting{newWaitingHandler("screen")}
			f.engine.Register(screen)

			// Horatio asked this machine to sign, as one holder of the key.
			direct := fromPeer()

			// And guppy, another holder, passed the same request on.
			passed := fromPeer()
			passed.Requester = &ladulasv1.RequesterInfo{InstanceId: "SHA256:guppy", Name: "guppy"}
			passed.Relay = &ladulasv1.Relay{
				Origin:     &ladulasv1.RequesterInfo{InstanceId: "SHA256:horatio", Name: "Horatio"},
				RelaySigns: true,
			}

			type result struct {
				resp *ladulasv1.ApprovalResponse
				err  error
			}

			here := make(chan result, 1)
			there := make(chan result, 1)

			go func() {
				resp, _, err := f.engine.SubmitPeerSigning(context.Background(), direct, nil)
				here <- result{resp, err}
			}()

			screen.waitUntilAsked(t)

			go func() {
				resp, _, err := f.engine.SubmitPeer(context.Background(), passed, nil)
				there <- result{resp, err}
			}()

			waitForWaiting(t, f.engine, 2)

			if screen.count() != 1 {
				t.Fatalf("the screen was asked %d times, want once", screen.count())
			}

			screen.release <- &approval.Answer{
				Decision:   ladulasv1.Decision_DECISION_APPROVE,
				GrantTTL:   time.Hour,
				GrantReach: approval.GrantReachMachine,
				GrantPlace: tc.place,
			}

			h, g := <-here, <-there
			if h.err != nil || g.err != nil {
				t.Fatal(h.err, g.err)
			}

			answered, other := h.resp, g.resp
			if tc.toGuppy {
				answered, other = g.resp, h.resp
			}

			if answered.GetDecision() != ladulasv1.Decision_DECISION_APPROVE {
				t.Errorf("the road the answer was for: %v %q", answered.GetDecision(), answered.GetReason())
			}

			if other.GetDecision() == ladulasv1.Decision_DECISION_APPROVE ||
				other.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_NO_APPROVER {
				t.Errorf("the other road: %v %v %q, want a report that it was answered elsewhere",
					other.GetDecision(), other.GetSource(), other.GetReason())
			}

			if tc.toGuppy {
				if g.resp.GetDelegation() == nil {
					t.Error("the promise placed on guppy was not delegated to it")
				}
			} else if h.resp.GetGrant() == nil || h.resp.GetDelegation() != nil {
				t.Error("the promise kept here is not a grant here")
			}

			if screen.count() != 1 {
				t.Errorf("the screen was asked %d times, want once", screen.count())
			}
		})
	}
}
