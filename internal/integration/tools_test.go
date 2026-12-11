package integration_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/pkg/approval"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

func ghMerge() *ladulasv1.RequestDecisionRequest {
	return &ladulasv1.RequestDecisionRequest{
		Operation: &ladulasv1.RequestDecisionRequest_ToolUse{ToolUse: &ladulasv1.ToolUseRequest{
			Agent:   &ladulasv1.AgentContext{Machine: "guppy", Session: "s1", Client: "docat"},
			Command: "gh",
			Argv:    []string{"pr", "merge", "604", "--squash"},
		}},
		Timeout: durationpb.New(20 * time.Second),
	}
}

// A program on the machine asks about a tool over the control socket, the
// card reaches the front end, and the front end's answer comes back (decision
// BC). Then a rule written from the front end answers the same request
// without asking, while the front end is attached.
func TestAToolRequestIsAnsweredAndThenARuleAnswersIt(t *testing.T) {
	box := startPeerInstance(t, "holder")
	control := localapi.NewClient(box.control).Control()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	status, err := control.Status(ctx, connect.NewRequest(&ladulasv1.StatusRequest{}))
	if err != nil {
		t.Fatalf("status: %v", err)
	}

	if !status.Msg.GetAway() {
		t.Error("an instance with no front end attached is not away")
	}

	host := newScreen(&approval.Answer{
		Decision: ladulasv1.Decision_DECISION_APPROVE,
		Reason:   "approved at the desktop",
	})

	attach(t, box.control, host)

	status, err = control.Status(ctx, connect.NewRequest(&ladulasv1.StatusRequest{}))
	if err != nil {
		t.Fatalf("status: %v", err)
	}

	if status.Msg.GetAway() {
		t.Error("away with a front end attached")
	}

	resp, err := control.RequestDecision(ctx, connect.NewRequest(ghMerge()))
	if err != nil {
		t.Fatalf("request a decision: %v", err)
	}

	if resp.Msg.GetDecision() != ladulasv1.Decision_DECISION_APPROVE ||
		resp.Msg.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_USER {
		t.Fatalf("got %v from %v", resp.Msg.GetDecision(), resp.Msg.GetSource())
	}

	if resp.Msg.GetSigned() == nil {
		t.Error("the answer carries no signed account")
	}

	cards := host.cards()
	if len(cards) != 1 || cards[0].Request.Prompt.Title != "Run gh" {
		t.Fatalf("cards: %d", len(cards))
	}

	if cards[0].Request.GrantMaxTTL != 0 {
		t.Error("a tool card offered a timed promise")
	}

	rules, err := control.SaveToolRule(ctx, connect.NewRequest(&ladulasv1.SaveToolRuleRequest{
		Rule: &ladulasv1.ToolRule{
			Id:        "gh-pr-merge",
			Effect:    "allow",
			MatchJson: `{"command": "gh", "argv": ["pr", "merge", "**"]}`,
		},
	}))
	if err != nil {
		t.Fatalf("save a rule: %v", err)
	}

	if len(rules.Msg.GetRules()) != 1 {
		t.Fatalf("%d rules after saving one", len(rules.Msg.GetRules()))
	}

	resp, err = control.RequestDecision(ctx, connect.NewRequest(ghMerge()))
	if err != nil {
		t.Fatalf("request a decision: %v", err)
	}

	if resp.Msg.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_POLICY ||
		resp.Msg.GetReason() != "gh-pr-merge" {
		t.Fatalf("got %v (%q), want the rule", resp.Msg.GetSource(), resp.Msg.GetReason())
	}

	if len(host.cards()) != 1 {
		t.Error("a request a rule answered was put on the screen")
	}
}

// A rule saved while a request waits answers it (decision BC): the front end
// answers nothing, a rule is written for the request on its card — with no
// id, as the window sends one — and the request comes back approved by the
// rule, with the card taken down as an answer from another approver would
// have taken it, and not announced: the person wrote the rule over the card.
func TestASavedRuleAnswersTheRequestWaitingOnIt(t *testing.T) {
	box := startPeerInstance(t, "holder")
	control := localapi.NewClient(box.control).Control()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	host := newScreen(nil)

	attach(t, box.control, host)

	type result struct {
		resp *ladulasv1.RequestDecisionResponse
		err  error
	}

	decided := make(chan result, 1)

	go func() {
		resp, err := control.RequestDecision(ctx, connect.NewRequest(ghMerge()))
		if err != nil {
			decided <- result{err: err}

			return
		}

		decided <- result{resp: resp.Msg}
	}()

	waitFor(t, "the card to reach the front end", func() bool {
		return len(host.cards()) == 1
	})

	requestID := host.cards()[0].ID

	rules, err := control.SaveToolRule(ctx, connect.NewRequest(&ladulasv1.SaveToolRuleRequest{
		Rule: &ladulasv1.ToolRule{
			Effect:    "allow",
			MatchJson: `{"command": "gh", "argv": ["pr", "merge", "**"]}`,
		},
	}))
	if err != nil {
		t.Fatalf("save a rule: %v", err)
	}

	if got := rules.Msg.GetSavedId(); got != "gh-pr-merge" {
		t.Errorf("the rule was saved as %q, want gh-pr-merge", got)
	}

	var got result

	select {
	case got = <-decided:
	case <-ctx.Done():
		t.Fatal("the waiting request was never answered")
	}

	if got.err != nil {
		t.Fatalf("request a decision: %v", got.err)
	}

	if got.resp.GetDecision() != ladulasv1.Decision_DECISION_APPROVE ||
		got.resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_POLICY ||
		got.resp.GetReason() != "gh-pr-merge" {
		t.Fatalf("got %v from %v (%q), want the rule", got.resp.GetDecision(),
			got.resp.GetSource(), got.resp.GetReason())
	}

	if got.resp.GetSigned() == nil {
		t.Error("the answer carries no signed account")
	}

	waitFor(t, "the card to be taken down", func() bool {
		return slices.Contains(host.gone(), requestID)
	})

	host.mu.Lock()
	announced := len(host.announced)
	host.mu.Unlock()

	if announced != 0 {
		t.Errorf("the approval by a rule written over the card was announced %d times", announced)
	}
}

// A request a daemon has no front end for, and no phone, is denied as having
// nobody to ask — the allow rule does not answer while away.
func TestAnAllowRuleDoesNotAnswerWhileAway(t *testing.T) {
	box := startPeerInstance(t, "holder")
	control := localapi.NewClient(box.control).Control()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if _, err := control.SaveToolRule(ctx, connect.NewRequest(&ladulasv1.SaveToolRuleRequest{
		Rule: &ladulasv1.ToolRule{
			Id:        "gh-pr-merge",
			Effect:    "allow",
			MatchJson: `{"command": "gh", "argv": ["pr", "merge", "**"]}`,
		},
	})); err != nil {
		t.Fatalf("save a rule: %v", err)
	}

	resp, err := control.RequestDecision(ctx, connect.NewRequest(ghMerge()))
	if err != nil {
		t.Fatalf("request a decision: %v", err)
	}

	if resp.Msg.GetDecision() != ladulasv1.Decision_DECISION_DENY ||
		resp.Msg.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_NO_APPROVER {
		t.Fatalf("got %v from %v (%q)", resp.Msg.GetDecision(),
			resp.Msg.GetSource(), resp.Msg.GetReason())
	}
}

// A tool request on a holder nobody is sitting at is answered on the paired
// machine — the phone's path, with a desktop standing in for it — and the
// approver's own tool rules play no part in it.
func TestAToolRequestIsAnsweredOnAPairedMachine(t *testing.T) {
	cli := buildCLI(t)

	approver := startPeerInstance(t, "pocket")
	holder := startPeerInstance(t, "holder")

	human := &handHandler{
		name: "pocket",
		answer: &approval.Answer{
			Decision: ladulasv1.Decision_DECISION_APPROVE,
			Reason:   "approved at the phone",
		},
	}
	defer approver.app.RegisterApprover(human)()

	pairOverTheCommandLine(t, cli, approver, holder)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// The approver's rule would deny; it is not asked.
	if _, err := localapi.NewClient(approver.control).Control().SaveToolRule(ctx,
		connect.NewRequest(&ladulasv1.SaveToolRuleRequest{Rule: &ladulasv1.ToolRule{
			Id: "no-gh", Effect: "deny", MatchJson: `{"command": "gh"}`,
		}})); err != nil {
		t.Fatalf("save a rule: %v", err)
	}

	resp, err := localapi.NewClient(holder.control).Control().RequestDecision(ctx,
		connect.NewRequest(ghMerge()))
	if err != nil {
		t.Fatalf("request a decision: %v", err)
	}

	if resp.Msg.GetDecision() != ladulasv1.Decision_DECISION_APPROVE {
		t.Fatalf("got %v from %v (%q)", resp.Msg.GetDecision(),
			resp.Msg.GetSource(), resp.Msg.GetReason())
	}

	if resp.Msg.GetApprover().GetInstanceId() != approver.fingerprint() {
		t.Errorf("answered by %v", resp.Msg.GetApprover())
	}
}

// A program on the control socket names an agent machine and says it was
// proven: the card gets the name as that program's word, since only the
// peer channel can prove a machine.
func TestTheControlSocketCannotProveAMachine(t *testing.T) {
	box := startPeerInstance(t, "holder")
	control := localapi.NewClient(box.control).Control()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	host := newScreen(&approval.Answer{
		Decision: ladulasv1.Decision_DECISION_DENY,
		Reason:   "denied at the desktop",
	})

	attach(t, box.control, host)

	req := ghMerge()
	req.GetToolUse().Agent.MachineProven = true

	if _, err := control.RequestDecision(ctx, connect.NewRequest(req)); err != nil {
		t.Fatalf("request a decision: %v", err)
	}

	cards := host.cards()
	if len(cards) != 1 {
		t.Fatalf("cards: %d", len(cards))
	}

	agent := cards[0].Request.Msg.GetToolUse().GetAgent()
	if agent.GetMachine() != "guppy" || agent.GetMachineProven() {
		t.Errorf("the card has %q, proven %v", agent.GetMachine(), agent.GetMachineProven())
	}

	for _, d := range cards[0].Request.Prompt.Details {
		if d.Label == "Agent machine" && !d.Asserted {
			t.Error("the agent machine is not marked as the caller's word")
		}
	}
}
