package toolrules

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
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

var testKey = []byte("0123456789abcdef0123456789abcdef")

// openStore opens the rules in dir and loads them with key, as an unlock
// does.
func openStore(t *testing.T, dir string, key []byte) *Store {
	t.Helper()

	s, err := Open(filepath.Join(dir, FileName), filepath.Join(dir, LegacyFileName))
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	t.Cleanup(func() {
		_ = s.Close()
	})

	if err := s.Load(key); err != nil {
		t.Fatalf("load: %v", err)
	}

	return s
}

func rawDB(t *testing.T, dir string) *sql.DB {
	t.Helper()

	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = db.Close()
	})

	return db
}

func TestStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()

	s := openStore(t, dir, testKey)

	if err := s.Save(Rule{
		ID: "gh-pr-view", Effect: EffectAllow,
		Match: Match{Command: "gh", Argv: []string{"pr", "view", "**"}},
	}, now); err != nil {
		t.Fatalf("save: %v", err)
	}

	expires := now.Add(time.Hour)

	if err := s.Save(Rule{
		ID: "gh-read", Class: ClassReadOnly, Expires: &expires,
		Match: Match{Command: "gh", Argv: []string{"issue", "list"},
			Where: map[string]Values{"cwd": {"/src/*"}}},
	}, now); err != nil {
		t.Fatalf("save: %v", err)
	}

	if err := s.SetReadOnlyAutoApprove(true); err != nil {
		t.Fatalf("set read-only: %v", err)
	}

	info, err := os.Stat(s.Path())
	if err != nil {
		t.Fatalf("stat: %v", err)
	}

	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode().Perm())
	}

	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	again := openStore(t, dir, testKey)

	if len(again.Rules()) != 2 || !again.ReadOnlyAutoApprove() || len(again.Problems()) != 0 {
		t.Fatalf("reopened with %d rules, read-only %v, problems %v",
			len(again.Rules()), again.ReadOnlyAutoApprove(), again.Problems())
	}

	v, err := again.Evaluate(ghRequest("pr", "view", "12"), now)
	if err != nil || v.Effect != approval.ToolEffectAllow || v.Rule != "gh-pr-view" || v.Withheld != "" {
		t.Errorf("pr view: %+v, %v", v, err)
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

// A sealed instance has no rules, and nothing can be written: there is no key
// to sign a row with.
func TestNothingIsLoadedWithoutTheKey(t *testing.T) {
	dir := t.TempDir()

	s := openStore(t, dir, testKey)

	if err := s.Save(Rule{ID: "gh", Effect: EffectAllow, Match: Match{Command: "gh"}}, time.Now()); err != nil {
		t.Fatal(err)
	}

	s.Unload()

	if s.Loaded() || len(s.Rules()) != 0 {
		t.Fatalf("an unloaded store holds %d rules", len(s.Rules()))
	}

	err := s.Save(Rule{ID: "x", Effect: EffectAllow, Match: Match{Command: "x"}}, time.Now())
	if !errors.Is(err, ErrNotLoaded) {
		t.Errorf("a save while sealed: %v", err)
	}

	if err := s.Load(testKey); err != nil || len(s.Rules()) != 1 {
		t.Errorf("loaded again: %d rules, %v", len(s.Rules()), err)
	}
}

// docat's rules.json is a tools.json as it stands, and tools.json is imported
// at the first unlock that finds it and renamed.
func TestToolsJSONIsImportedOnce(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, LegacyFileName)

	doc := `{"read_only_auto_approve": true, "rules": [
	  {"id": "grafana-read", "match": {"server": "grafana", "tool": "alerting_manage_rules",
	    "where": {"arguments.operation": ["list", "get"]}}, "class": "read-only"},
	  {"id": "no-secrets-run", "match": {"kind": "secrets", "envfile": "*"}, "effect": "deny",
	    "reason": "not today"}
	]}`

	if err := os.WriteFile(legacy, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}

	s := openStore(t, dir, testKey)

	if len(s.Rules()) != 2 || !s.ReadOnlyAutoApprove() || len(s.Problems()) != 0 {
		t.Fatalf("imported %d rules, read-only %v, problems %v",
			len(s.Rules()), s.ReadOnlyAutoApprove(), s.Problems())
	}

	if _, err := os.Stat(legacy + ImportedSuffix); err != nil {
		t.Errorf("tools.json was not renamed: %v", err)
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

// A tools.json that does not parse is left where it is, and the rules in the
// database load anyway.
func TestABrokenToolsJSONIsLeftAlone(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, LegacyFileName)

	s := openStore(t, dir, testKey)
	if err := s.Save(Rule{ID: "gh", Effect: EffectAllow, Match: Match{Command: "gh"}}, time.Now()); err != nil {
		t.Fatal(err)
	}

	s.Unload()

	if err := os.WriteFile(legacy, []byte(`{"rules": [{"id": "x"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := s.Load(testKey); err == nil {
		t.Fatal("a rule with neither class nor effect was imported")
	}

	if len(s.Rules()) != 1 {
		t.Errorf("the database's rules did not load beside a broken tools.json: %d", len(s.Rules()))
	}

	if _, err := os.Stat(legacy); err != nil {
		t.Errorf("the broken file was moved: %v", err)
	}
}

// A row changed outside ladulasd does not verify, is not in force, and stops
// every allow rule answering until it is deleted. A changed deny row denies
// everything.
func TestAChangedRowIsNotBelieved(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()

	s := openStore(t, dir, testKey)

	for _, r := range []Rule{
		{ID: "gh-pr", Effect: EffectAllow, Match: Match{Command: "gh", Argv: []string{"pr", "**"}}},
		{ID: "kubectl", Effect: EffectAllow, Match: Match{Command: "kubectl"}},
		{ID: "no-push", Effect: EffectDeny, Match: Match{Command: "git", Argv: []string{"push", "**"}}},
	} {
		if err := s.Save(r, now); err != nil {
			t.Fatal(err)
		}
	}

	db := rawDB(t, dir)

	// Widen an allow rule by hand.
	if _, err := db.Exec(`UPDATE rules SET match = '{"command":"*"}' WHERE id = 'kubectl'`); err != nil {
		t.Fatal(err)
	}

	if err := s.Reload(); err != nil {
		t.Fatal(err)
	}

	if len(s.Rules()) != 2 || !strings.Contains(strings.Join(s.Problems(), "\n"), "rule kubectl does not verify") {
		t.Fatalf("rules %d, problems %v", len(s.Rules()), s.Problems())
	}

	v, err := s.Evaluate(ghRequest("pr", "view"), now)
	if err != nil || v.Effect != approval.ToolEffectAllow || v.Withheld == "" {
		t.Errorf("an allow rule answered beside a changed row: %+v, %v", v, err)
	}

	// Deleting the changed row is how it is cleared.
	if err := s.Delete("kubectl", now); err != nil {
		t.Fatal(err)
	}

	if len(s.Problems()) != 0 {
		t.Errorf("problems after the delete: %v", s.Problems())
	}

	// Now turn the deny rule into an allow rule.
	if _, err := db.Exec(`UPDATE rules SET effect = 'allow' WHERE id = 'no-push'`); err != nil {
		t.Fatal(err)
	}

	if err := s.Reload(); err != nil {
		t.Fatal(err)
	}

	// Its effect column now says allow, but it is in the signed list, so
	// what it was is not known; it is not in force, and allows are withheld.
	v, err = s.Evaluate(ghRequest("pr", "view"), now)
	if err != nil || v.Withheld == "" {
		t.Errorf("after a deny rule was turned: %+v, %v", v, err)
	}

	// And a row that says deny and does not verify fails closed.
	if _, err := db.Exec(`UPDATE rules SET effect = 'deny', reason = 'changed' WHERE id = 'no-push'`); err != nil {
		t.Fatal(err)
	}

	if err := s.Reload(); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Evaluate(ghRequest("pr", "view"), now); err == nil {
		t.Error("an unverifiable deny rule did not fail the evaluation")
	}
}

// A deny row removed outside ladulasd, or an allow row a person deleted put
// back, verifies on its own; the signed list of rules is what catches it.
func TestTheSignedListCatchesRemovalsAndReplays(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()

	s := openStore(t, dir, testKey)

	for _, r := range []Rule{
		{ID: "gh", Effect: EffectAllow, Match: Match{Command: "gh"}},
		{ID: "old", Effect: EffectAllow, Match: Match{Command: "rm"}},
		{ID: "no-push", Effect: EffectDeny, Match: Match{Command: "git", Argv: []string{"push", "**"}}},
	} {
		if err := s.Save(r, now); err != nil {
			t.Fatal(err)
		}
	}

	db := rawDB(t, dir)

	// Keep a copy of the allow row a person is about to delete.
	if _, err := db.Exec(`CREATE TABLE kept AS SELECT * FROM rules WHERE id = 'old'`); err != nil {
		t.Fatal(err)
	}

	if err := s.Delete("old", now); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`INSERT INTO rules SELECT * FROM kept`); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`DELETE FROM rules WHERE id = 'no-push'`); err != nil {
		t.Fatal(err)
	}

	if err := s.Reload(); err != nil {
		t.Fatal(err)
	}

	problems := strings.Join(s.Problems(), "\n")
	if !strings.Contains(problems, "rule old is not one of the rules in force") ||
		!strings.Contains(problems, "rule no-push was removed outside ladulasd") {
		t.Fatalf("problems: %v", s.Problems())
	}

	for _, r := range s.Rules() {
		if r.ID == "old" {
			t.Error("a deleted rule put back is in force")
		}
	}

	v, err := s.Evaluate(ghRequest("pr", "view"), now)
	if err != nil || v.Withheld == "" {
		t.Errorf("an allow rule answered beside a removed deny rule: %+v, %v", v, err)
	}
}

// Rows signed under another store's key are not believed at all.
func TestAnotherKeyVerifiesNothing(t *testing.T) {
	dir := t.TempDir()

	s := openStore(t, dir, testKey)
	if err := s.Save(Rule{ID: "gh", Effect: EffectAllow, Match: Match{Command: "gh"}}, time.Now()); err != nil {
		t.Fatal(err)
	}

	s.Unload()

	if err := s.Load([]byte("another store's key, 32 bytes...")); err != nil {
		t.Fatal(err)
	}

	if len(s.Rules()) != 0 || len(s.Problems()) == 0 {
		t.Errorf("another key loaded %d rules, problems %v", len(s.Rules()), s.Problems())
	}
}

// An import replaces every rule and the setting, or adds to them, in one
// write.
func TestImportReplacesOrMerges(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()

	s := openStore(t, dir, testKey)
	if err := s.Save(Rule{ID: "gh", Effect: EffectAllow, Match: Match{Command: "gh"}}, now); err != nil {
		t.Fatal(err)
	}

	doc, err := ParseDocument([]byte(`{"rules": [
	  {"id": "kubectl", "effect": "allow", "match": {"command": "kubectl"}}]}`), "test")
	if err != nil {
		t.Fatal(err)
	}

	if err := s.Import(doc, false, now); err != nil || len(s.Rules()) != 2 {
		t.Fatalf("merged: %d rules, %v", len(s.Rules()), err)
	}

	if err := s.Import(doc, true, now); err != nil || len(s.Rules()) != 1 {
		t.Fatalf("replaced: %d rules, %v", len(s.Rules()), err)
	}

	bad := Document{Rules: []Rule{
		{ID: "ok", Effect: EffectAllow, Match: Match{Command: "ok"}},
		{ID: "bad", Effect: EffectAllow, Match: Match{Command: "gh["}},
	}}

	if err := s.Import(bad, true, now); err == nil {
		t.Fatal("a document with a broken glob was imported")
	}

	if len(s.Rules()) != 1 || s.Rules()[0].ID != "kubectl" {
		t.Errorf("a refused import changed the rules: %v", s.Rules())
	}
}

func TestStoreRefusesABadGlob(t *testing.T) {
	s := openStore(t, t.TempDir(), testKey)

	err := s.Save(Rule{ID: "bad", Effect: EffectAllow, Match: Match{Command: "gh["}}, time.Now())
	if err == nil {
		t.Fatal("a glob that does not compile was saved")
	}
}

// A secret resolution is never read-only, whatever a class rule says.
func TestSecretsAreNeverReadOnly(t *testing.T) {
	s := openStore(t, t.TempDir(), testKey)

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
	store := openStore(t, t.TempDir(), testKey)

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

// A secret resolution that names a strict secret is withheld from every allow
// rule; a deny rule still denies it (decision BP).
func TestAStrictSecretIsWithheld(t *testing.T) {
	s := openStore(t, t.TempDir(), testKey)
	now := time.Now()

	if err := s.Save(Rule{
		ID: "env", Effect: EffectAllow, Match: Match{Kind: KindSecrets, EnvFile: "*"},
	}, now); err != nil {
		t.Fatal(err)
	}

	s.SetStrictness(func(_ string, refs []string) []string {
		var strict []string

		for _, r := range refs {
			if strings.HasPrefix(r, "local://prod/") {
				strict = append(strict, r)
			}
		}

		return strict
	})

	resolve := func(refs ...string) *ladulasv1.ApprovalRequest {
		return &ladulasv1.ApprovalRequest{
			Kind: ladulasv1.RequestKind_REQUEST_KIND_SECRET_RESOLUTION,
			Operation: &ladulasv1.ApprovalRequest_SecretResolution{
				SecretResolution: &ladulasv1.SecretResolutionRequest{EnvFile: "ttrun.env", Refs: refs},
			},
		}
	}

	v, err := s.Evaluate(resolve("local://dev/db"), now)
	if err != nil || v.Effect != approval.ToolEffectAllow || v.Withheld != "" {
		t.Errorf("a resolution of nothing strict: %+v, %v", v, err)
	}

	v, err = s.Evaluate(resolve("local://dev/db", "local://prod/db"), now)
	if err != nil || !strings.HasPrefix(v.Withheld, "Strict: a rule cannot answer this") || !strings.Contains(v.Withheld, "local://prod/db") {
		t.Errorf("a resolution of a strict secret: %+v, %v", v, err)
	}
}

// A run or a session opening hands over the secrets its configuration
// references (decision BQ), so a strict one among them withholds the rule
// just as it does for a resolution.
func TestAStrictSecretInAToolUseIsWithheld(t *testing.T) {
	s := openStore(t, t.TempDir(), testKey)
	now := time.Now()

	if err := s.Save(Rule{
		ID: "gh", Effect: EffectAllow, Match: Match{Command: "gh"},
	}, now); err != nil {
		t.Fatal(err)
	}

	if err := s.Save(Rule{
		ID: "grafana", Effect: EffectAllow, Match: Match{Server: "grafana"},
	}, now); err != nil {
		t.Fatal(err)
	}

	s.SetStrictness(func(_ string, refs []string) []string {
		var strict []string

		for _, r := range refs {
			if strings.HasPrefix(r, "local://prod/") {
				strict = append(strict, r)
			}
		}

		return strict
	})

	run := func(refs ...string) *ladulasv1.ApprovalRequest {
		return &ladulasv1.ApprovalRequest{
			Kind: ladulasv1.RequestKind_REQUEST_KIND_TOOL_USE,
			Operation: &ladulasv1.ApprovalRequest_ToolUse{ToolUse: &ladulasv1.ToolUseRequest{
				Command: "gh",
				Argv:    []string{"pr", "list"},
				Secrets: []*ladulasv1.SecretVariable{{Name: "GH_TOKEN", Refs: refs}},
			}},
		}
	}

	v, err := s.Evaluate(run("local://dev/gh"), now)
	if err != nil || v.Effect != approval.ToolEffectAllow || v.Withheld != "" {
		t.Errorf("a run handing over nothing strict: %+v, %v", v, err)
	}

	v, err = s.Evaluate(run("local://prod/gh"), now)
	if err != nil || !strings.Contains(v.Withheld, "local://prod/gh") {
		t.Errorf("a run handing over a strict secret: %+v, %v", v, err)
	}

	open := &ladulasv1.ApprovalRequest{
		Kind: ladulasv1.RequestKind_REQUEST_KIND_TOOL_USE,
		Operation: &ladulasv1.ApprovalRequest_ToolUse{ToolUse: &ladulasv1.ToolUseRequest{
			Server:        "grafana",
			Method:        "ladulas/open",
			SessionOpen:   true,
			SecretHeaders: []*ladulasv1.SecretVariable{{Name: "Authorization", Refs: []string{"local://prod/grafana"}}},
		}},
	}

	v, err = s.Evaluate(open, now)
	if err != nil || !strings.Contains(v.Withheld, "local://prod/grafana") {
		t.Errorf("a session opening handing over a strict secret: %+v, %v", v, err)
	}
}

// A reported row names the rule that clears it, and a problem no row stands
// for — a rule removed outside ladulasd — is cleared by signing the rules in
// force again.
func TestAProblemSaysHowItIsCleared(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()

	s := openStore(t, dir, testKey)

	for _, r := range []Rule{
		{ID: "gh", Effect: EffectAllow, Match: Match{Command: "gh"}},
		{ID: "no-push", Effect: EffectDeny, Match: Match{Command: "git", Argv: []string{"push", "**"}}},
	} {
		if err := s.Save(r, now); err != nil {
			t.Fatal(err)
		}
	}

	db := rawDB(t, dir)

	if _, err := db.Exec(`UPDATE rules SET reason = 'changed' WHERE id = 'gh'`); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`DELETE FROM rules WHERE id = 'no-push'`); err != nil {
		t.Fatal(err)
	}

	if err := s.Reload(); err != nil {
		t.Fatal(err)
	}

	rows := map[string]bool{}
	for _, p := range s.ProblemList() {
		rows[p.Rule] = true
	}

	if !rows["gh"] || !rows[""] || len(rows) != 2 {
		t.Fatalf("problems: %+v", s.ProblemList())
	}

	if err := s.Delete("gh", now); err != nil {
		t.Fatal(err)
	}

	if err := s.Resign(now); err != nil {
		t.Fatal(err)
	}

	if p := s.Problems(); len(p) != 0 {
		t.Errorf("problems after the delete and the re-signing: %v", p)
	}
}
