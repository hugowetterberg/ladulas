package approval_test

import (
	"strings"
	"testing"

	"github.com/hugowetterberg/ladulas/pkg/approval"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// A lift is put to a person whatever the rules, grants or away mode say, and
// its card names the mark and what it covers (decision BP).
func TestAStrictLiftGoesToAPerson(t *testing.T) {
	f := newEngine(t, approval.DefaultPolicy())

	here := &localStub{stubHandler{id: "desktop", answer: approveAnswer()}}
	f.engine.Register(here)
	f.engine.SetToolRules(fixedRules{verdict: approval.ToolVerdict{
		Effect: approval.ToolEffectAllow, Rule: "everything",
	}})

	msg := &ladulasv1.ApprovalRequest{
		Kind:      ladulasv1.RequestKind_REQUEST_KIND_STRICT_LIFT,
		Requester: &ladulasv1.RequesterInfo{Name: "horatio", Local: true},
		Operation: &ladulasv1.ApprovalRequest_StrictLift{StrictLift: &ladulasv1.StrictLiftRequest{
			Target: "prod/", Folder: true, Covered: []string{"prod/db", "prod/eu/key"},
			StillCoveredBy: []string{"prod/db"},
		}},
	}

	resp := submitTool(t, f, msg)
	if resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_USER {
		t.Fatalf("a lift was decided by %v", resp.GetSource())
	}

	text := approval.RenderPrompt(msg).Text()
	for _, want := range []string{"Lift strict from the folder prod/", "prod/eu/key", "Still strict under", "without asking anybody"} {
		if !strings.Contains(text, want) {
			t.Errorf("the card does not say %q:\n%s", want, text)
		}
	}

	empty := &ladulasv1.ApprovalRequest{
		Kind:      ladulasv1.RequestKind_REQUEST_KIND_STRICT_LIFT,
		Requester: &ladulasv1.RequesterInfo{Local: true},
		Operation: &ladulasv1.ApprovalRequest_StrictLift{StrictLift: &ladulasv1.StrictLiftRequest{}},
	}

	if resp := submitTool(t, f, empty); resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_HARD_RULE {
		t.Errorf("a lift naming nothing was decided by %v", resp.GetSource())
	}
}

// A resolution whose request carries strict references says so on the card,
// on every surface, since every surface renders from the request.
func TestAStrictResolutionSaysSo(t *testing.T) {
	msg := &ladulasv1.ApprovalRequest{
		Kind: ladulasv1.RequestKind_REQUEST_KIND_SECRET_RESOLUTION,
		Operation: &ladulasv1.ApprovalRequest_SecretResolution{SecretResolution: &ladulasv1.SecretResolutionRequest{
			EnvFile: "ttrun.env", Refs: []string{"local://prod/db"}, StrictRefs: []string{"local://prod/db"},
		}},
	}

	if text := approval.RenderPrompt(msg).Text(); !strings.Contains(text, "Strict: a rule cannot answer this (local://prod/db)") {
		t.Errorf("the card:\n%s", text)
	}
}

// A run or a session opening whose request carries strict references says so,
// as a resolution does, and both name the Vault the references are read from.
func TestAStrictToolUseSaysSo(t *testing.T) {
	msg := &ladulasv1.ApprovalRequest{
		Kind: ladulasv1.RequestKind_REQUEST_KIND_TOOL_USE,
		Operation: &ladulasv1.ApprovalRequest_ToolUse{ToolUse: &ladulasv1.ToolUseRequest{
			Command: "gh", Argv: []string{"pr", "list"},
			Secrets: []*ladulasv1.SecretVariable{
				{Name: "GH_TOKEN", Refs: []string{"vault://secret/prod/gh.token"}},
			},
			StrictRefs: []string{"vault://secret/prod/gh.token"},
			VaultAddr:  "https://vault.example",
		}},
	}

	text := approval.RenderPrompt(msg).Text()
	for _, want := range []string{"Strict: a rule cannot answer this (vault://secret/prod/gh.token)", "https://vault.example"} {
		if !strings.Contains(text, want) {
			t.Errorf("the card does not say %q:\n%s", want, text)
		}
	}
}

// Lifting a Vault mark names the path, the address and the paths seen under
// it.
func TestAVaultLiftCard(t *testing.T) {
	msg := &ladulasv1.ApprovalRequest{
		Kind: ladulasv1.RequestKind_REQUEST_KIND_STRICT_LIFT,
		Operation: &ladulasv1.ApprovalRequest_StrictLift{StrictLift: &ladulasv1.StrictLiftRequest{
			Target: "secret/prod/", Folder: true, VaultAddr: "https://vault.example",
			Covered: []string{"vault://secret/prod/db"},
		}},
	}

	text := approval.RenderPrompt(msg).Text()
	for _, want := range []string{"Lift strict from the Vault folder vault://secret/prod/", "https://vault.example", "vault://secret/prod/db"} {
		if !strings.Contains(text, want) {
			t.Errorf("the card does not say %q:\n%s", want, text)
		}
	}
}
