package approval_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/pkg/approval"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// fixedRules is a ToolRules that says the same thing about every request.
type fixedRules struct {
	verdict approval.ToolVerdict
	err     error
}

func (r fixedRules) Evaluate(
	*ladulasv1.ApprovalRequest, time.Time,
) (approval.ToolVerdict, error) {
	return r.verdict, r.err
}

func toolRequest() *ladulasv1.ApprovalRequest {
	return &ladulasv1.ApprovalRequest{
		Kind: ladulasv1.RequestKind_REQUEST_KIND_TOOL_USE,
		Requester: &ladulasv1.RequesterInfo{
			Name: "horatio", Local: true,
		},
		Operation: &ladulasv1.ApprovalRequest_ToolUse{ToolUse: &ladulasv1.ToolUseRequest{
			Agent:   &ladulasv1.AgentContext{Machine: "guppy", Session: "s1", Client: "docat"},
			Command: "gh",
			Argv:    []string{"pr", "merge", "604", "--squash"},
			Cwd:     "/home/hugo/Projects/ladulas",
		}},
	}
}

func submitTool(
	t *testing.T, f *engineFixture, msg *ladulasv1.ApprovalRequest,
) *ladulasv1.ApprovalResponse {
	t.Helper()

	resp, err := f.engine.Submit(context.Background(), msg)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}

	return resp
}

func TestToolAllowRuleAnswersWhileSomebodyIsHere(t *testing.T) {
	f := newEngine(t, approval.DefaultPolicy())

	here := &localStub{stubHandler{id: "desktop", answer: denyAnswer()}}
	f.engine.Register(here)
	f.engine.SetToolRules(fixedRules{verdict: approval.ToolVerdict{
		Effect: approval.ToolEffectAllow, Rule: "gh-pr-merge",
	}})

	resp := submitTool(t, f, toolRequest())

	if resp.GetDecision() != ladulasv1.Decision_DECISION_APPROVE ||
		resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_POLICY ||
		resp.GetReason() != "gh-pr-merge" {
		t.Fatalf("got %v from %v (%q)", resp.GetDecision(), resp.GetSource(), resp.GetReason())
	}

	if here.promptCount() != 0 {
		t.Error("a rule that allows asked somebody anyway")
	}

	if here.notifyCount() != 1 {
		t.Error("an approval by rule was not announced")
	}
}

// Away mode: with no local front end, an allow rule stops answering and the
// request goes to whoever can be asked — here a phone, which approves.
func TestToolAllowRuleIsSuspendedWhileAway(t *testing.T) {
	f := newEngine(t, approval.DefaultPolicy())

	phone := &stubHandler{id: "phone", answer: approveAnswer()}
	f.engine.Register(phone)
	f.engine.SetToolRules(fixedRules{verdict: approval.ToolVerdict{
		Effect: approval.ToolEffectAllow, Rule: "gh-pr-merge",
	}})

	if !f.engine.Away() {
		t.Fatal("an engine with no local front end is not away")
	}

	resp := submitTool(t, f, toolRequest())

	if resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_USER {
		t.Fatalf("decided by %v while away, want a person", resp.GetSource())
	}

	req := phone.lastRequest()
	if req == nil {
		t.Fatal("the phone was not asked")
	}

	if !strings.Contains(strings.Join(req.Prompt.Warnings, "\n"), "nobody is at this machine") {
		t.Errorf("the card does not say the rule was held back: %q", req.Prompt.Warnings)
	}
}

// A soft-locked desk is away too: the claim a soft lock makes is that nobody
// is here.
func TestToolSoftLockIsAway(t *testing.T) {
	f := newEngine(t, approval.DefaultPolicy())

	f.engine.Register(&localStub{stubHandler{id: "desktop", answer: approveAnswer()}})

	if f.engine.Away() {
		t.Fatal("away with a front end attached")
	}

	f.engine.SuspendLocalPrompts(true)

	if !f.engine.Away() {
		t.Fatal("not away while soft-locked")
	}
}

func TestToolDenyRuleAnswersEvenWhileAway(t *testing.T) {
	f := newEngine(t, approval.DefaultPolicy())

	phone := &stubHandler{id: "phone", answer: approveAnswer()}
	f.engine.Register(phone)
	f.engine.SetToolRules(fixedRules{verdict: approval.ToolVerdict{
		Effect: approval.ToolEffectDeny, Rule: "no-merge", Reason: "merges are mine",
	}})

	resp := submitTool(t, f, toolRequest())

	if resp.GetDecision() != ladulasv1.Decision_DECISION_DENY ||
		resp.GetReason() != "no-merge: merges are mine" {
		t.Fatalf("got %v (%q)", resp.GetDecision(), resp.GetReason())
	}

	if phone.promptCount() != 0 {
		t.Error("a denied request was put in front of somebody")
	}
}

func TestToolReadOnlyAutoApprove(t *testing.T) {
	for _, auto := range []bool{false, true} {
		f := newEngine(t, approval.DefaultPolicy())

		here := &localStub{stubHandler{id: "desktop", answer: denyAnswer()}}
		f.engine.Register(here)
		f.engine.SetToolRules(fixedRules{verdict: approval.ToolVerdict{
			ReadOnly: true, ClassRule: "gh-read", AutoApproveReadOnly: auto,
		}})

		resp := submitTool(t, f, toolRequest())

		approved := resp.GetDecision() == ladulasv1.Decision_DECISION_APPROVE
		if approved != auto {
			t.Errorf("auto-approve %v: approved %v", auto, approved)
		}
	}
}

// Read-only auto-approval is held back while away, as an allow rule is: it
// approves without asking just the same.
func TestToolReadOnlyAutoApproveIsSuspendedWhileAway(t *testing.T) {
	f := newEngine(t, approval.DefaultPolicy())

	phone := &stubHandler{id: "phone", answer: denyAnswer()}
	f.engine.Register(phone)
	f.engine.SetToolRules(fixedRules{verdict: approval.ToolVerdict{
		ReadOnly: true, ClassRule: "gh-read", AutoApproveReadOnly: true,
	}})

	resp := submitTool(t, f, toolRequest())

	if resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_USER ||
		resp.GetDecision() != ladulasv1.Decision_DECISION_DENY {
		t.Fatalf("got %v from %v while away, want the phone's denial",
			resp.GetDecision(), resp.GetSource())
	}

	req := phone.lastRequest()
	if req == nil {
		t.Fatal("the phone was not asked")
	}

	if !strings.Contains(strings.Join(req.Prompt.Warnings, "\n"), "nobody is at this machine") {
		t.Errorf("the card does not say auto-approval was held back: %q", req.Prompt.Warnings)
	}
}

// A rule that cannot be evaluated denies rather than being skipped.
func TestToolBrokenRuleDenies(t *testing.T) {
	f := newEngine(t, approval.DefaultPolicy())

	f.engine.Register(&localStub{stubHandler{id: "desktop", answer: approveAnswer()}})
	f.engine.SetToolRules(fixedRules{err: errors.New("rule x: bad glob")})

	resp := submitTool(t, f, toolRequest())

	if resp.GetDecision() != ladulasv1.Decision_DECISION_DENY ||
		!strings.Contains(resp.GetReason(), "bad glob") {
		t.Fatalf("got %v (%q)", resp.GetDecision(), resp.GetReason())
	}
}

// The signing policy never reaches the tool kinds: an approve-everything
// policy does not approve a tool, and a prompt offers no timed promise.
func TestToolKindsIgnoreTheSigningPolicyAndOfferNoGrant(t *testing.T) {
	f := newEngine(t, approval.NewPolicy(&ladulasv1.PolicyDocument{
		Rules: []*ladulasv1.Rule{
			{Name: "approve everything", Action: ladulasv1.Action_ACTION_APPROVE},
		},
	}))

	here := &localStub{stubHandler{id: "desktop", answer: approveAnswer()}}
	f.engine.Register(here)

	resp := submitTool(t, f, toolRequest())

	if resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_USER {
		t.Fatalf("decided by %v, want the person", resp.GetSource())
	}

	req := here.lastRequest()
	if req.GrantMaxTTL != 0 || len(req.GrantTTLs) != 0 {
		t.Error("a tool request offered a timed promise")
	}

	if req.Prompt.Title != "Run gh" || req.Prompt.Subject != "pr merge 604 --squash" {
		t.Errorf("prompt %q / %q", req.Prompt.Title, req.Prompt.Subject)
	}
}

// A peer's tool request is a person being asked here — how a phone answers
// for the holder — and the rules here never answer it.
func TestToolFromAPeerGoesToAPersonNotARule(t *testing.T) {
	f := newEngine(t, approval.DefaultPolicy())

	here := &localStub{stubHandler{id: "phone", answer: denyAnswer()}}
	f.engine.Register(here)
	f.engine.SetToolRules(fixedRules{verdict: approval.ToolVerdict{
		Effect: approval.ToolEffectAllow, Rule: "gh-pr-merge",
	}})

	resp, _, err := f.engine.SubmitPeer(context.Background(), toolRequest(), nil)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}

	if resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_USER {
		t.Fatalf("a peer's tool request was decided by %v", resp.GetSource())
	}

	if here.promptCount() != 1 {
		t.Error("nobody here was asked")
	}
}

func TestToolWithoutAnOperationIsRefused(t *testing.T) {
	f := newEngine(t, approval.DefaultPolicy())

	f.engine.Register(&localStub{stubHandler{id: "desktop", answer: approveAnswer()}})

	resp := submitTool(t, f, &ladulasv1.ApprovalRequest{
		Kind: ladulasv1.RequestKind_REQUEST_KIND_SECRET_RESOLUTION,
	})

	if resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_HARD_RULE {
		t.Fatalf("an empty secrets request was decided by %v", resp.GetSource())
	}
}

// `ladulas secrets get` resolves one reference with no env file to name: the
// command is what it says it is for, and it goes to a person rather than
// being refused by the hard rule.
func TestASecretsGetIsDecidedNotRefused(t *testing.T) {
	f := newEngine(t, approval.DefaultPolicy())

	here := &localStub{stubHandler{id: "desktop", answer: approveAnswer()}}
	f.engine.Register(here)

	resp := submitTool(t, f, &ladulasv1.ApprovalRequest{
		Kind: ladulasv1.RequestKind_REQUEST_KIND_SECRET_RESOLUTION,
		Operation: &ladulasv1.ApprovalRequest_SecretResolution{
			SecretResolution: &ladulasv1.SecretResolutionRequest{
				Refs: []string{"local://grafana-ops/token"},
				Variables: []*ladulasv1.SecretVariable{
					{Name: "SECRET", Refs: []string{"local://grafana-ops/token"}},
				},
				Command: "ladulas secrets get",
				Argv:    []string{"grafana-ops/token"},
				Reveal:  true,
			},
		},
	})

	if resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_USER ||
		resp.GetDecision() != ladulasv1.Decision_DECISION_APPROVE {
		t.Fatalf("decided %v by %v: %s", resp.GetDecision(), resp.GetSource(), resp.GetReason())
	}

	p := here.lastRequest().Prompt
	if p.Subject != "grafana-ops/token" {
		t.Errorf("the card's subject is %q", p.Subject)
	}

	for _, d := range p.Details {
		if d.Label == "Env file" {
			t.Errorf("the card names an env file: %q", d.Value)
		}
	}
}

func TestSecretResolutionPrompt(t *testing.T) {
	p := approval.RenderPrompt(&ladulasv1.ApprovalRequest{
		Kind: ladulasv1.RequestKind_REQUEST_KIND_SECRET_RESOLUTION,
		Operation: &ladulasv1.ApprovalRequest_SecretResolution{
			SecretResolution: &ladulasv1.SecretResolutionRequest{
				Agent:   &ladulasv1.AgentContext{Machine: "guppy"},
				EnvFile: "ttrun.env",
				Refs:    []string{"vault://kv/elephant#client_secret"},
				Variables: []*ladulasv1.SecretVariable{
					{Name: "CLIENT_SECRET", Refs: []string{"vault://kv/elephant#client_secret"}},
					{Name: "LOG_LEVEL"},
				},
				Command: "go",
				Argv:    []string{"run", "./cmd/elephant-index"},
			},
		},
	})

	if p.Title != "Hand secrets to guppy for go" || p.Subject != "ttrun.env" {
		t.Errorf("prompt %q / %q", p.Title, p.Subject)
	}

	if len(p.Warnings) == 0 {
		t.Error("the card does not say values are handed over")
	}

	for _, d := range p.Details {
		// A variable's references are what this machine resolves and
		// hands over, so they are not marked as anybody's word.
		if d.Label == "CLIENT_SECRET" && d.Asserted {
			t.Error("a variable is marked as the requester's word")
		}

		// A literal value is the asker's already, and not on the card.
		if d.Label == "LOG_LEVEL" {
			t.Errorf("a literal variable is on the card: %q", d.Value)
		}
	}
}

// A verdict that is withheld answers nothing yes, even with somebody here,
// and the card says why and which rule would have (decision BP). A deny
// rule is not withheld.
func TestAWithheldVerdictGoesToAPerson(t *testing.T) {
	f := newEngine(t, approval.DefaultPolicy())

	here := &localStub{stubHandler{id: "desktop", answer: denyAnswer()}}
	f.engine.Register(here)
	f.engine.SetToolRules(fixedRules{verdict: approval.ToolVerdict{
		Effect: approval.ToolEffectAllow, Rule: "gh-pr-merge",
		Withheld: "Strict: a rule cannot answer this",
	}})

	resp := submitTool(t, f, toolRequest())

	if resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_USER {
		t.Fatalf("decided by %v, want a person", resp.GetSource())
	}

	req := here.lastRequest()
	if req == nil {
		t.Fatal("nobody was asked")
	}

	warnings := strings.Join(req.Prompt.Warnings, "\n")
	if !strings.Contains(warnings, "Strict: a rule cannot answer this") ||
		!strings.Contains(warnings, "rule gh-pr-merge would allow this") {
		t.Errorf("the card says %q", req.Prompt.Warnings)
	}

	f.engine.SetToolRules(fixedRules{verdict: approval.ToolVerdict{
		Effect: approval.ToolEffectDeny, Rule: "no-merge", Withheld: "withheld",
	}})

	if resp := submitTool(t, f, toolRequest()); resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_POLICY ||
		resp.GetDecision() != ladulasv1.Decision_DECISION_DENY {
		t.Errorf("a withheld deny rule: %v from %v", resp.GetDecision(), resp.GetSource())
	}
}
