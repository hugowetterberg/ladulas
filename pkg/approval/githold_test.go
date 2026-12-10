package approval_test

import (
	"strings"
	"testing"

	"github.com/hugowetterberg/ladulas/pkg/approval"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

func gitHoldRequest() *ladulasv1.ApprovalRequest {
	return &ladulasv1.ApprovalRequest{
		Kind:      ladulasv1.RequestKind_REQUEST_KIND_GIT_HOLD,
		Requester: &ladulasv1.RequesterInfo{Name: "horatio", Local: true},
		Operation: &ladulasv1.ApprovalRequest_GitHold{GitHold: &ladulasv1.GitHoldRequest{
			Machine:            "build-box",
			MachineFingerprint: "SHA256:agent",
			Project:            "ladulas",
			FolderPath:         "/home/hugo/Projects",
			Path:               ".git/config",
			Change:             "change",
			Diff:               "+\tsshCommand = evil\n",
			ConfigChanges: []*ladulasv1.GitConfigChange{
				{Key: "core.sshcommand", NewValue: "evil", RunsSomething: true},
			},
		}},
	}
}

// A git hold goes to a person even where a tool rule would allow anything:
// no rule, no grant, no "always" (decision BJ).
func TestGitHoldAlwaysAsks(t *testing.T) {
	f := newEngine(t, approval.DefaultPolicy())

	here := &localStub{stubHandler{id: "desktop", answer: denyAnswer()}}
	f.engine.Register(here)
	f.engine.SetToolRules(fixedRules{verdict: approval.ToolVerdict{
		Effect: approval.ToolEffectAllow, Rule: "everything",
	}})

	resp := submitTool(t, f, gitHoldRequest())

	if resp.GetDecision() != ladulasv1.Decision_DECISION_DENY ||
		resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_USER {
		t.Fatalf("got %v from %v", resp.GetDecision(), resp.GetSource())
	}

	if here.promptCount() != 1 {
		t.Errorf("asked %d times, want once", here.promptCount())
	}
}

func TestGitHoldWithoutAnUpdateIsRefused(t *testing.T) {
	f := newEngine(t, approval.DefaultPolicy())

	msg := gitHoldRequest()
	msg.Operation = nil

	resp := submitTool(t, f, msg)
	if resp.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_HARD_RULE {
		t.Fatalf("got %v from %v", resp.GetDecision(), resp.GetSource())
	}
}

func TestGitHoldCard(t *testing.T) {
	p := approval.RenderPrompt(gitHoldRequest())

	if p.Title != "Apply .git/config from build-box" || p.Subject != "ladulas" {
		t.Errorf("title %q, subject %q", p.Title, p.Subject)
	}

	text := p.Text()
	for _, want := range []string{"core.sshcommand", "changes what git runs", "sshCommand = evil",
		"asks again"} {
		if !strings.Contains(text, want) {
			t.Errorf("the card lacks %q:\n%s", want, text)
		}
	}
}

// A nested repository's hook, a hooks directory turning into a symlink and
// a file in a hooksPath directory carry the hook warning as the top-level
// hooks do; a config does not.
func TestGitHoldCardWarnsOfEveryHook(t *testing.T) {
	for _, path := range []string{".git/hooks/pre-commit", "sub/.git/hooks/pre-commit", ".git/hooks",
		".husky/pre-commit"} {
		msg := gitHoldRequest()
		hold := msg.GetGitHold()
		hold.Path = path
		hold.Change = "add"
		hold.ConfigChanges = nil

		if text := approval.RenderPrompt(msg).Text(); !strings.Contains(text, "a hook runs on this machine") {
			t.Errorf("%s: no hook warning:\n%s", path, text)
		}
	}
}

func TestGitHoldCardDoesNotCallAConfigAHook(t *testing.T) {
	if text := approval.RenderPrompt(gitHoldRequest()).Text(); strings.Contains(text, "a hook runs") {
		t.Errorf("a config change carries the hook warning:\n%s", text)
	}
}
