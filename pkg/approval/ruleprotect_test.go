package approval_test

import (
	"strings"
	"testing"

	"github.com/hugowetterberg/ladulas/pkg/approval"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

func ruleProtectRequest() *ladulasv1.ApprovalRequest {
	return &ladulasv1.ApprovalRequest{
		Kind:      ladulasv1.RequestKind_REQUEST_KIND_RULE_PROTECT,
		Requester: &ladulasv1.RequesterInfo{Name: "horatio", Local: true},
		Operation: &ladulasv1.ApprovalRequest_RuleProtect{RuleProtect: &ladulasv1.RuleProtectRequest{
			Machine:            "build-box",
			MachineFingerprint: "SHA256:agent",
			RuleId:             "0123456789abcdef",
			Kind:               "ignore",
			Tier:               "project",
			Folder:             "folder-id",
			Project:            "ladulas",
			Pattern:            ".env",
		}},
	}
}

// Making a sync rule a person's goes to a person even where a tool rule
// would allow anything (decision BM).
func TestRuleProtectAlwaysAsks(t *testing.T) {
	f := newEngine(t, approval.DefaultPolicy())

	here := &localStub{stubHandler{id: "desktop", answer: denyAnswer()}}
	f.engine.Register(here)
	f.engine.SetToolRules(fixedRules{verdict: approval.ToolVerdict{
		Effect: approval.ToolEffectAllow, Rule: "everything",
	}})

	resp := submitTool(t, f, ruleProtectRequest())

	if resp.GetDecision() != ladulasv1.Decision_DECISION_DENY ||
		resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_USER {
		t.Fatalf("got %v from %v", resp.GetDecision(), resp.GetSource())
	}

	if here.promptCount() != 1 {
		t.Errorf("asked %d times, want once", here.promptCount())
	}
}

func TestRuleProtectWithoutARuleIsRefused(t *testing.T) {
	f := newEngine(t, approval.DefaultPolicy())

	msg := ruleProtectRequest()
	msg.Operation = nil

	resp := submitTool(t, f, msg)
	if resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_HARD_RULE {
		t.Fatalf("got %v from %v", resp.GetDecision(), resp.GetSource())
	}
}

func TestRuleProtectCard(t *testing.T) {
	p := approval.RenderPrompt(ruleProtectRequest())

	if !strings.Contains(p.Title, ".env") || !strings.Contains(p.Title, "build-box") {
		t.Errorf("title %q", p.Title)
	}

	text := p.Text()
	for _, want := range []string{"project ladulas", "no agent can edit"} {
		if !strings.Contains(text, want) {
			t.Errorf("the card lacks %q:\n%s", want, text)
		}
	}
}
