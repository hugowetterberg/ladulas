package approval_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/pkg/approval"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// A rule saved while a request waits settles the request (decision BC).
//
// Writing a rule at a card and then having to approve the card as well was
// asking the same question twice. What these check is that the rules are
// applied to a waiting request with the semantics they have at submit — deny
// always, allow only while somebody is here, a peer's request never — and
// that the answer is settled as an approver's is, including when a person
// answers at the same moment.

// switchRules is a ToolRules whose verdict a test changes while a request
// waits, the way saving a rule changes the store's.
type switchRules struct {
	mu      sync.Mutex
	verdict approval.ToolVerdict
}

func (r *switchRules) Evaluate(
	*ladulasv1.ApprovalRequest, time.Time,
) (approval.ToolVerdict, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.verdict, nil
}

func (r *switchRules) set(v approval.ToolVerdict) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.verdict = v
}

// desk is a local front end that holds a card until it is answered or taken
// away, and remembers which of the two happened and what it was told.
type desk struct {
	*waitingHandler

	mu        sync.Mutex
	withdrawn int
	notified  []*ladulasv1.ApprovalResponse
}

var (
	_ approval.LocalPrompt = (*desk)(nil)
	_ approval.Notifier    = (*desk)(nil)
)

func newDesk(id string) *desk {
	return &desk{waitingHandler: newWaitingHandler(id)}
}

func (d *desk) LocalPrompt() {
}

func (d *desk) Decide(
	ctx context.Context, req *approval.Request,
) (*approval.Answer, error) {
	answer, err := d.waitingHandler.Decide(ctx, req)
	if err != nil && ctx.Err() != nil {
		d.mu.Lock()
		d.withdrawn++
		d.mu.Unlock()
	}

	return answer, err
}

func (d *desk) Notify(_ *approval.Request, resp *ladulasv1.ApprovalResponse) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.notified = append(d.notified, resp)
}

func (d *desk) counts() (withdrawn, notified int) {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.withdrawn, len(d.notified)
}

func (d *desk) waitUntilWithdrawn(t *testing.T) {
	t.Helper()

	deadline := time.Now().Add(2 * time.Second)

	for {
		if withdrawn, _ := d.counts(); withdrawn > 0 {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("%s's card was never taken away", d.id)
		}

		time.Sleep(time.Millisecond)
	}
}

// submitWaiting raises a request in the background and returns where its
// answer will arrive.
func submitWaiting(
	f *engineFixture, msg *ladulasv1.ApprovalRequest, peer bool,
) <-chan *ladulasv1.ApprovalResponse {
	out := make(chan *ladulasv1.ApprovalResponse, 1)

	go func() {
		var (
			resp *ladulasv1.ApprovalResponse
			err  error
		)

		if peer {
			resp, _, err = f.engine.SubmitPeer(context.Background(), msg, nil)
		} else {
			resp, err = f.engine.Submit(context.Background(), msg)
		}

		if err != nil {
			out <- nil

			return
		}

		out <- resp
	}()

	return out
}

func awaitResponse(
	t *testing.T, ch <-chan *ladulasv1.ApprovalResponse,
) *ladulasv1.ApprovalResponse {
	t.Helper()

	select {
	case resp := <-ch:
		if resp == nil {
			t.Fatal("the request ended in an error")
		}

		return resp
	case <-time.After(2 * time.Second):
		t.Fatal("the request was never answered")

		return nil
	}
}

// decisionsFor is how many decisions the audit log holds for a request.
func decisionsFor(t *testing.T, f *engineFixture, requestID string) int {
	t.Helper()

	entries, err := approval.ReadAuditLog(f.auditLog, 0)
	if err != nil {
		t.Fatalf("read the audit log: %v", err)
	}

	n := 0

	for _, entry := range entries {
		if entry.GetEvent() == ladulasv1.AuditEvent_AUDIT_EVENT_DECISION &&
			entry.GetRequestId() == requestID {
			n++
		}
	}

	return n
}

func TestASavedDenyRuleSettlesAWaitingRequest(t *testing.T) {
	f := newEngine(t, approval.DefaultPolicy())

	rules := &switchRules{}
	f.engine.SetToolRules(rules)

	here := newDesk("desktop")
	f.engine.Register(here)

	msg := toolRequest()
	decided := submitWaiting(f, msg, false)

	here.waitUntilAsked(t)

	rules.set(approval.ToolVerdict{
		Effect: approval.ToolEffectDeny, Rule: "no-merge", Reason: "merges are mine",
	})
	f.engine.ReconsiderToolRequests()

	resp := awaitResponse(t, decided)

	if resp.GetDecision() != ladulasv1.Decision_DECISION_DENY ||
		resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_POLICY ||
		resp.GetReason() != "no-merge: merges are mine" {
		t.Fatalf("got %v from %v (%q)", resp.GetDecision(), resp.GetSource(), resp.GetReason())
	}

	here.waitUntilWithdrawn(t)

	if _, notified := here.counts(); notified != 0 {
		t.Error("a denial by rule was announced as a decision made without asking")
	}

	if n := decisionsFor(t, f, msg.GetRequestId()); n != 1 {
		t.Errorf("%d decisions in the audit log, want 1", n)
	}

	if f.engine.Waiting() != 0 {
		t.Error("the request is still waiting after it was settled")
	}
}

func TestASavedAllowRuleSettlesAWaitingRequest(t *testing.T) {
	f := newEngine(t, approval.DefaultPolicy())

	rules := &switchRules{}
	f.engine.SetToolRules(rules)

	here := newDesk("desktop")
	f.engine.Register(here)

	msg := toolRequest()
	decided := submitWaiting(f, msg, false)

	here.waitUntilAsked(t)

	rules.set(approval.ToolVerdict{Effect: approval.ToolEffectAllow, Rule: "gh-pr-merge"})

	// Putting rules in force is a change of rules too.
	f.engine.SetToolRules(rules)

	resp := awaitResponse(t, decided)

	if resp.GetDecision() != ladulasv1.Decision_DECISION_APPROVE ||
		resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_POLICY ||
		resp.GetReason() != "gh-pr-merge" || !resp.GetNotifyOnly() {
		t.Fatalf("got %v from %v (%q, notify %v)", resp.GetDecision(),
			resp.GetSource(), resp.GetReason(), resp.GetNotifyOnly())
	}

	here.waitUntilWithdrawn(t)

	// The card was on the person's screen, and the rule is theirs.
	if _, notified := here.counts(); notified != 0 {
		t.Errorf("the approval by a rule written over the card was announced %d times", notified)
	}

	if n := decisionsFor(t, f, msg.GetRequestId()); n != 1 {
		t.Errorf("%d decisions in the audit log, want 1", n)
	}
}

func TestASavedReadOnlyRuleSettlesAWaitingRequest(t *testing.T) {
	f := newEngine(t, approval.DefaultPolicy())

	rules := &switchRules{}
	f.engine.SetToolRules(rules)

	here := newDesk("desktop")
	f.engine.Register(here)

	decided := submitWaiting(f, toolRequest(), false)

	here.waitUntilAsked(t)

	rules.set(approval.ToolVerdict{
		ReadOnly: true, ClassRule: "gh-read", AutoApproveReadOnly: true,
	})
	f.engine.ReconsiderToolRequests()

	resp := awaitResponse(t, decided)

	if resp.GetDecision() != ladulasv1.Decision_DECISION_APPROVE ||
		resp.GetReason() != "read-only, by rule gh-read" {
		t.Fatalf("got %v (%q)", resp.GetDecision(), resp.GetReason())
	}
}

// Away mode holds for a rule saved later exactly as it does at submit: an
// allow rule does not answer with nobody here, and the request goes on
// waiting for the person it was put in front of.
func TestASavedAllowRuleDoesNotAnswerWhileAway(t *testing.T) {
	f := newEngine(t, approval.DefaultPolicy())

	rules := &switchRules{}
	f.engine.SetToolRules(rules)

	phone := newWaitingHandler("phone")
	f.engine.Register(phone)

	decided := submitWaiting(f, toolRequest(), false)

	phone.waitUntilAsked(t)

	if !f.engine.Away() {
		t.Fatal("an engine with no local front end is not away")
	}

	rules.set(approval.ToolVerdict{Effect: approval.ToolEffectAllow, Rule: "gh-pr-merge"})
	f.engine.ReconsiderToolRequests()

	select {
	case resp := <-decided:
		t.Fatalf("answered while away: %v from %v", resp.GetDecision(), resp.GetSource())
	case <-time.After(50 * time.Millisecond):
	}

	phone.release <- denyAnswer()

	resp := awaitResponse(t, decided)
	if resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_USER {
		t.Fatalf("decided by %v, want the phone", resp.GetSource())
	}
}

// A peer's request is a person here being asked, and a rule saved here does
// not answer it any more than one in force at submit would have.
func TestASavedRuleLeavesAPeersRequestAlone(t *testing.T) {
	f := newEngine(t, approval.DefaultPolicy())

	rules := &switchRules{}
	f.engine.SetToolRules(rules)

	here := newDesk("phone-screen")
	f.engine.Register(here)

	decided := submitWaiting(f, toolRequest(), true)

	here.waitUntilAsked(t)

	rules.set(approval.ToolVerdict{
		Effect: approval.ToolEffectDeny, Rule: "no-merge",
	})
	f.engine.ReconsiderToolRequests()

	select {
	case resp := <-decided:
		t.Fatalf("a peer's request was answered by a rule: %v (%q)",
			resp.GetDecision(), resp.GetReason())
	case <-time.After(50 * time.Millisecond):
	}

	here.release <- approveAnswer()

	resp := awaitResponse(t, decided)
	if resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_USER {
		t.Fatalf("decided by %v, want the person", resp.GetSource())
	}
}

// A person answering at the moment a rule is saved is two answers to one
// question, and exactly one of them is the answer: the requester gets it, the
// log holds it once, and an approval by rule is not announced, whichever of
// the two won.
func TestARuleAndAPersonAnsweringAtOnceSettleOnce(t *testing.T) {
	for range 50 {
		f := newEngine(t, approval.DefaultPolicy())

		rules := &switchRules{}
		f.engine.SetToolRules(rules)

		here := newDesk("desktop")
		f.engine.Register(here)

		msg := toolRequest()
		decided := submitWaiting(f, msg, false)

		here.waitUntilAsked(t)

		rules.set(approval.ToolVerdict{Effect: approval.ToolEffectAllow, Rule: "gh-pr-merge"})

		var wg sync.WaitGroup

		wg.Go(func() {
			here.release <- denyAnswer()
		})
		wg.Go(func() {
			f.engine.ReconsiderToolRequests()
		})

		resp := awaitResponse(t, decided)

		wg.Wait()

		_, notified := here.counts()

		switch {
		case resp.GetDecision() == ladulasv1.Decision_DECISION_APPROVE:
			if resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_POLICY {
				t.Fatalf("an approval from %v, want the rule", resp.GetSource())
			}

			if notified != 0 {
				t.Fatalf("the rule won and was announced %d times", notified)
			}
		default:
			if resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_USER {
				t.Fatalf("a denial from %v, want the person", resp.GetSource())
			}

			if notified != 0 {
				t.Fatal("the person won and the rule's approval was announced anyway")
			}
		}

		if n := decisionsFor(t, f, msg.GetRequestId()); n != 1 {
			t.Fatalf("%d decisions in the audit log, want 1", n)
		}

		if f.engine.Waiting() != 0 {
			t.Fatal("the request is still waiting after it was settled")
		}
	}
}
