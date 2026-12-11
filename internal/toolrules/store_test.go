package toolrules

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/pkg/approval"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

func ghRequest(argv ...string) *ladulasv1.ApprovalRequest {
	return &ladulasv1.ApprovalRequest{
		Kind: ladulasv1.RequestKind_REQUEST_KIND_TOOL_USE,
		Operation: &ladulasv1.ApprovalRequest_ToolUse{ToolUse: &ladulasv1.ToolUseRequest{
			Agent:   &ladulasv1.AgentContext{Machine: "guppy"},
			Command: "gh",
			Argv:    argv,
		}},
	}
}

func TestStoreRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	now := time.Now()

	s, err := Open(path)
	if err != nil {
		t.Fatalf("open an absent file: %v", err)
	}

	if err := s.Save(Rule{
		ID: "gh-pr-view", Effect: EffectAllow,
		Match: Match{Command: "gh", Argv: []string{"pr", "view", "**"}},
	}, now); err != nil {
		t.Fatalf("save: %v", err)
	}

	if err := s.Save(Rule{
		ID: "gh-read", Class: ClassReadOnly,
		Match: Match{Command: "gh", Argv: []string{"issue", "list"}},
	}, now); err != nil {
		t.Fatalf("save: %v", err)
	}

	if err := s.SetReadOnlyAutoApprove(true); err != nil {
		t.Fatalf("set read-only: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}

	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode().Perm())
	}

	again, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}

	if len(again.Rules()) != 2 || !again.ReadOnlyAutoApprove() {
		t.Fatalf("reopened with %d rules, read-only %v",
			len(again.Rules()), again.ReadOnlyAutoApprove())
	}

	v, err := again.Evaluate(ghRequest("pr", "view", "12"), now)
	if err != nil || v.Effect != approval.ToolEffectAllow || v.Rule != "gh-pr-view" {
		t.Errorf("pr view: %+v, %v", v, err)
	}

	v, err = again.Evaluate(ghRequest("issue", "list"), now)
	if err != nil || v.Effect != "" || !v.ReadOnly || !v.AutoApproveReadOnly {
		t.Errorf("issue list: %+v, %v", v, err)
	}

	v, err = again.Evaluate(ghRequest("pr", "merge", "12"), now)
	if err != nil || v.Effect != "" || v.ReadOnly {
		t.Errorf("pr merge: %+v, %v", v, err)
	}

	if err := again.Delete("gh-pr-view", now); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if err := again.Delete("gh-pr-view", now); err == nil {
		t.Error("deleting a rule twice succeeded")
	}
}

// docat's rules.json is a tools.json as it stands, so step 3 can copy it.
func TestStoreReadsADocatRuleFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)

	doc := `{"rules": [
	  {"id": "grafana-read", "match": {"server": "grafana", "tool": "alerting_manage_rules",
	    "where": {"arguments.operation": ["list", "get"]}}, "class": "read-only"},
	  {"id": "no-secrets-run", "match": {"kind": "secrets", "envfile": "*"}, "effect": "deny",
	    "reason": "not today"}
	]}`

	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	v, err := s.Evaluate(&ladulasv1.ApprovalRequest{
		Kind: ladulasv1.RequestKind_REQUEST_KIND_TOOL_USE,
		Operation: &ladulasv1.ApprovalRequest_ToolUse{ToolUse: &ladulasv1.ToolUseRequest{
			Server: "grafana", Method: "tools/call", Tool: "alerting_manage_rules",
			ArgumentsJson: `{"operation": "list"}`,
		}},
	}, time.Now())
	if err != nil || !v.ReadOnly || v.ClassRule != "grafana-read" {
		t.Errorf("grafana list: %+v, %v", v, err)
	}

	v, err = s.Evaluate(&ladulasv1.ApprovalRequest{
		Kind: ladulasv1.RequestKind_REQUEST_KIND_SECRET_RESOLUTION,
		Operation: &ladulasv1.ApprovalRequest_SecretResolution{
			SecretResolution: &ladulasv1.SecretResolutionRequest{
				EnvFile: "ttrun.env", Refs: []string{"vault://a#b"}, Command: "go",
			},
		},
	}, time.Now())
	if err != nil || v.Effect != approval.ToolEffectDeny || v.Reason != "not today" {
		t.Errorf("secrets: %+v, %v", v, err)
	}
}

// A file that does not parse is an error, and the store holds no rules.
func TestStoreRefusesABrokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)

	if err := os.WriteFile(path, []byte(`{"rules": [{"id": "x"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err == nil {
		t.Fatal("a rule with neither class nor effect loaded")
	}

	if s == nil || len(s.Rules()) != 0 {
		t.Fatal("a broken file should leave an empty store")
	}
}

// A write from a screen while the file does not parse is refused rather
// than replacing the file: the rules in force are none then, so writing them
// back with one rule added would delete every rule written by hand.
func TestAWriteLeavesABrokenFileAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	broken := []byte(`{"rules": [{"id": "no-push", "effect": "deny", "match": {"command": "git"}}, ]}`)

	if err := os.WriteFile(path, broken, 0o600); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err == nil {
		t.Fatal("a file that does not parse loaded")
	}

	rule := Rule{ID: "gh-pr-view", Effect: EffectAllow, Match: Match{Command: "gh"}}

	if err := s.Save(rule, time.Now()); err == nil {
		t.Error("a rule was saved over a file that does not parse")
	}

	if err := s.Delete("no-push", time.Now()); err == nil {
		t.Error("a rule was deleted from a file that does not parse")
	}

	if err := s.SetReadOnlyAutoApprove(true); err == nil {
		t.Error("read-only auto-approval was written over a file that does not parse")
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if string(data) != string(broken) {
		t.Fatalf("the broken file was replaced with %s", data)
	}
}

// A write starts from the file, so a hand edit that has not been reloaded is
// kept rather than reverted.
func TestAWriteAdoptsAHandEdit(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}

	edited := []byte(`{"rules": [{"id": "no-push", "effect": "deny", "match": {"command": "git"}}]}`)

	if err := os.WriteFile(path, edited, 0o600); err != nil {
		t.Fatal(err)
	}

	rule := Rule{ID: "gh-pr-view", Effect: EffectAllow, Match: Match{Command: "gh"}}

	if err := s.Save(rule, time.Now()); err != nil {
		t.Fatalf("save: %v", err)
	}

	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}

	var ids []string
	for _, r := range again.Rules() {
		ids = append(ids, r.ID)
	}

	if len(ids) != 2 {
		t.Fatalf("the file holds %v after the save, want the hand-written rule kept", ids)
	}

	if len(s.Rules()) != 2 {
		t.Errorf("the rules in force are %d after the save, want 2", len(s.Rules()))
	}
}

func TestStoreRefusesABadGlob(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), FileName))
	if err != nil {
		t.Fatal(err)
	}

	err = s.Save(Rule{ID: "bad", Effect: EffectAllow, Match: Match{Command: "gh["}}, time.Now())
	if err == nil {
		t.Fatal("a glob that does not compile was saved")
	}
}

// A secret resolution is never read-only, whatever a class rule says.
func TestSecretsAreNeverReadOnly(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), FileName))
	if err != nil {
		t.Fatal(err)
	}

	if err := s.Save(Rule{
		ID: "env-read", Class: ClassReadOnly, Match: Match{Kind: KindSecrets, EnvFile: "*"},
	}, time.Now()); err != nil {
		t.Fatalf("save: %v", err)
	}

	v, err := s.Evaluate(&ladulasv1.ApprovalRequest{
		Kind: ladulasv1.RequestKind_REQUEST_KIND_SECRET_RESOLUTION,
		Operation: &ladulasv1.ApprovalRequest_SecretResolution{
			SecretResolution: &ladulasv1.SecretResolutionRequest{EnvFile: "ttrun.env"},
		},
	}, time.Now())
	if err != nil || v.ReadOnly {
		t.Fatalf("secrets classed read-only: %+v, %v", v, err)
	}
}

// Every change to the rules in force is announced, after the store's lock is
// released, so that what is told can evaluate against the store (decision
// BC: a saved rule settles the requests waiting on it).
func TestStoreAnnouncesEveryChange(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), FileName))
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	var changes int

	store.OnChange(func() {
		// Evaluating here is what the engine does; a lock still held
		// would deadlock it.
		if _, err := store.Evaluate(ghRequest("pr", "view", "1"), time.Now()); err != nil {
			t.Errorf("evaluate in the announcement: %v", err)
		}

		changes++
	})

	now := time.Now()

	rule := Rule{
		ID: "gh-pr-view", Effect: EffectAllow,
		Match: Match{Command: "gh", Argv: []string{"pr", "view", "*"}},
	}

	if err := store.Save(rule, now); err != nil {
		t.Fatalf("save: %v", err)
	}

	if err := store.SetReadOnlyAutoApprove(true); err != nil {
		t.Fatalf("read-only: %v", err)
	}

	if err := store.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}

	if err := store.Delete("gh-pr-view", now); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if changes != 4 {
		t.Errorf("%d changes announced, want 4", changes)
	}

	if err := store.Delete("gh-pr-view", now); err == nil {
		t.Fatal("deleted a rule that is not there")
	}

	if changes != 4 {
		t.Error("a delete that changed nothing was announced")
	}
}
