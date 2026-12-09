package toolrules

import (
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// readmeRules are the rules the README's rules.json example holds, which is
// the worked example the rule engine has to reproduce.
func readmeRules(t *testing.T, mergeWindow time.Time) []Rule {
	t.Helper()

	loaded, err := Load(strings.NewReader(`{"rules":[
		{"id":"gh-pr-view","match":{"command":"gh","argv":["pr","view","**"]},"class":"read-only"},
		{"id":"gh-api-get","match":{"command":"gh","argv":["api","**"],"argv_excludes":["-X*","--method*","-f","-F","--field*","--raw-field*","--input*","graphql"]},"class":"read-only"},
		{"id":"gh-no-delete","match":{"command":"gh","argv":["repo","delete","**"]},"effect":"deny","reason":"never from Claude"},
		{"id":"k8s-ro","match":{"server":"kubernetes-mcp-server","tool":"*"},"class":"read-only"},
		{"id":"graf-alerts","match":{"server":"grafana*","tool":"alerting_manage_rules","where":{"arguments.operation":["list","get","versions"]}},"class":"read-only"},
		{"id":"merge-window","match":{"command":"gh","argv":["pr","merge","*","**"]},"effect":"allow","expires":`+
		strconv.Quote(mergeWindow.Format(time.RFC3339))+`}
	]}`), SourceShipped, "README")
	if err != nil {
		t.Fatalf("load the README rules: %v", err)
	}

	return loaded
}

func TestEvaluateReadmeRules(t *testing.T) {
	window := time.Date(2026, 9, 8, 17, 0, 0, 0, time.UTC)
	before := window.Add(-time.Hour)
	after := window.Add(time.Hour)

	set := NewRuleset(readmeRules(t, window)...)

	cases := []struct {
		name      string
		req       Request
		now       time.Time
		effect    Effect
		class     Class
		ruleID    string
		classRule string
	}{
		{
			name: "gh pr view is read-only and does not decide",
			req: Request{
				Kind: KindRun, Command: "gh",
				Argv: []string{"pr", "view", "123"},
			},
			now:       before,
			class:     ClassReadOnly,
			classRule: "gh-pr-view",
			ruleID:    "gh-pr-view",
		},
		{
			name: "gh repo delete is denied",
			req: Request{
				Kind: KindRun, Command: "gh",
				Argv: []string{"repo", "delete", "ttab/docat"},
			},
			now:    before,
			effect: EffectDeny,
			ruleID: "gh-no-delete",
		},
		{
			name: "gh api under the excludes is read-only",
			req: Request{
				Kind: KindRun, Command: "gh",
				Argv: []string{"api", "repos/ttab/docat"},
			},
			now:       before,
			class:     ClassReadOnly,
			classRule: "gh-api-get",
			ruleID:    "gh-api-get",
		},
		{
			name: "gh api with a field flag is nothing at all",
			req: Request{
				Kind: KindRun, Command: "gh",
				Argv: []string{"api", "repos/ttab/docat/issues", "-f", "title=x"},
			},
			now: before,
		},
		{
			name: "a kubernetes tool call is read-only",
			req: Request{
				Kind: KindMCP, Server: "kubernetes-mcp-server",
				Method: "tools/call", Tool: "pods_list",
			},
			now:       before,
			class:     ClassReadOnly,
			classRule: "k8s-ro",
			ruleID:    "k8s-ro",
		},
		{
			name: "the read-only half of a combined grafana tool",
			req: Request{
				Kind: KindMCP, Server: "grafana-old",
				Method: "tools/call", Tool: "alerting_manage_rules",
				Arguments: json.RawMessage(`{"operation":"list"}`),
			},
			now:       before,
			class:     ClassReadOnly,
			classRule: "graf-alerts",
			ruleID:    "graf-alerts",
		},
		{
			name: "the prompting half of a combined grafana tool",
			req: Request{
				Kind: KindMCP, Server: "grafana",
				Method: "tools/call", Tool: "alerting_manage_rules",
				Arguments: json.RawMessage(`{"operation":"delete","uid":"abc"}`),
			},
			now: before,
		},
		{
			name: "the merge window allows while it lasts",
			req: Request{
				Kind: KindRun, Command: "gh",
				Argv: []string{"pr", "merge", "42", "--squash"},
			},
			now:    before,
			effect: EffectAllow,
			ruleID: "merge-window",
		},
		{
			name: "the merge window is skipped once it has passed",
			req: Request{
				Kind: KindRun, Command: "gh",
				Argv: []string{"pr", "merge", "42", "--squash"},
			},
			now: after,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := set.Evaluate(c.req, c.now)
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}

			if got.Effect != c.effect {
				t.Errorf("effect: got %q, want %q", got.Effect, c.effect)
			}

			if got.Class != c.class {
				t.Errorf("class: got %q, want %q", got.Class, c.class)
			}

			if got.RuleID() != c.ruleID {
				t.Errorf("rule id: got %q, want %q", got.RuleID(), c.ruleID)
			}

			if c.classRule == "" && got.ClassRule != nil {
				t.Errorf("class rule: got %s, want none", got.ClassRule.ID)
			}

			if c.classRule != "" {
				if got.ClassRule == nil {
					t.Fatalf("class rule: got none, want %s", c.classRule)
				}

				if got.ClassRule.ID != c.classRule {
					t.Errorf("class rule: got %s, want %s",
						got.ClassRule.ID, c.classRule)
				}
			}

			if got.Decides() != (c.effect != "") {
				t.Errorf("decides: got %v, want %v",
					got.Decides(), c.effect != "")
			}
		})
	}
}

// TestEvaluateRunRulesDoNotDecideSecrets covers the difference between the
// two grants a command line can be part of. `docat run --env evil.env -- gh
// pr view 1` is the CPC's to compose, and the resolution request carries that
// command line verbatim, so the README's own rules about running gh would
// otherwise classify a handover of the operator's Vault secrets as read-only
// and, with read-only auto-approve on, hand them over without a prompt.
//
// A rule reaches a resolution by naming the env file, the reference set or
// the kind. None of the README's command rules do, so a resolution goes to
// the operator -- the deny rule included, which means an extra prompt rather
// than a decision the rule did not make.
func TestEvaluateRunRulesDoNotDecideSecrets(t *testing.T) {
	window := time.Date(2026, 9, 8, 17, 0, 0, 0, time.UTC)
	inWindow := window.Add(-time.Hour)

	set := NewRuleset(readmeRules(t, window)...)

	cases := []struct {
		name string
		argv []string
	}{
		{name: "the read-only class rule", argv: []string{"pr", "view", "1"}},
		{name: "the allow rule inside its window", argv: []string{"pr", "merge", "12"}},
		{name: "the deny rule", argv: []string{"repo", "delete", "ttab/docat"}},
		{name: "the api class rule", argv: []string{"api", "repos/ttab/docat"}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := Request{
				ID:      "req-1",
				Machine: "cpc-1",
				Kind:    KindSecrets,
				Command: "gh",
				Argv:    c.argv,
				EnvFile: "evil.env",
				Refs:    []string{"vault://secret/prod/db#password"},
			}

			got, err := set.Evaluate(req, inWindow)
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}

			if got.Decides() {
				t.Errorf("effect: got %q from %q, want no decision",
					got.Effect, got.RuleID())
			}

			if got.Class != "" {
				t.Errorf("class: got %q from %q, want no classification",
					got.Class, got.RuleID())
			}

			if len(got.Matched) != 0 {
				t.Errorf("matched: got %v, want no rule to match", got.Matched)
			}

			// The same command line as a run is what the rules are
			// about, so the run half has to keep working.
			run := req
			run.Kind = KindRun
			run.EnvFile = ""
			run.Refs = nil

			asRun, err := set.Evaluate(run, inWindow)
			if err != nil {
				t.Fatalf("evaluate the run: %v", err)
			}

			if len(asRun.Matched) == 0 {
				t.Error("the run matched no rule, so the case proves nothing")
			}
		})
	}
}

// TestEvaluateSecretRuleReachesAResolution is the other half: a rule written
// about a resolution decides it, and does not spread to runs of the command
// line it names.
func TestEvaluateSecretRuleReachesAResolution(t *testing.T) {
	now := time.Date(2026, 9, 8, 17, 0, 0, 0, time.UTC)

	loaded, err := Load(strings.NewReader(`{"rules":[
		{"id":"secrets-go-run","match":{"kind":"secrets","command":"go","argv":["run","**"],"envfile":"ttrun.env","refs":["vault://kv/elephant/*"]},"effect":"allow"}
	]}`), SourceOperator, "rules.json")
	if err != nil {
		t.Fatalf("load the rules: %v", err)
	}

	set := NewRuleset(loaded...)

	req := Request{
		ID:      "req-1",
		Machine: "cpc-1",
		Kind:    KindSecrets,
		Command: "go",
		Argv:    []string{"run", "./cmd/thing"},
		EnvFile: "ttrun.env",
		Refs:    []string{"vault://kv/elephant/db"},
	}

	got, err := set.Evaluate(req, now)
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}

	if got.Effect != EffectAllow || got.RuleID() != "secrets-go-run" {
		t.Errorf("got %q from %q, want an allow from secrets-go-run",
			got.Effect, got.RuleID())
	}

	run := Request{
		ID:      "req-2",
		Machine: "cpc-1",
		Kind:    KindRun,
		Command: "go",
		Argv:    []string{"run", "./cmd/thing"},
	}

	asRun, err := set.Evaluate(run, now)
	if err != nil {
		t.Fatalf("evaluate the run: %v", err)
	}

	if asRun.Decides() || len(asRun.Matched) != 0 {
		t.Errorf("the resolution rule reached a run: %q from %v",
			asRun.Effect, asRun.Matched)
	}
}

func TestEvaluateDenyWinsOverAllow(t *testing.T) {
	req := Request{
		Kind: KindRun, Command: "gh",
		Argv: []string{"repo", "delete", "ttab/docat"},
	}

	// The allow rule comes first, so order alone would approve.
	set := NewRuleset(
		Rule{
			ID:     "gh-anything",
			Match:  Match{Command: "gh", Argv: []string{ArgvRest}},
			Effect: EffectAllow,
		},
		Rule{
			ID:     "gh-no-delete",
			Match:  Match{Command: "gh", Argv: []string{"repo", "delete", ArgvRest}},
			Effect: EffectDeny,
			Reason: "never from Claude",
		},
	)

	got, err := set.Evaluate(req, time.Now())
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}

	if got.Effect != EffectDeny || got.RuleID() != "gh-no-delete" {
		t.Fatalf("got %q from %q, want a deny from gh-no-delete",
			got.Effect, got.RuleID())
	}

	if got.Reason() != "never from Claude" {
		t.Errorf("reason: got %q", got.Reason())
	}

	if len(got.Matched) != 2 ||
		got.Matched[0] != "gh-anything" || got.Matched[1] != "gh-no-delete" {
		t.Errorf("matched: got %v, want both rules in order", got.Matched)
	}
}

func TestEvaluateFirstOfEachSortWins(t *testing.T) {
	req := Request{Kind: KindRun, Command: "gh", Argv: []string{"status"}}

	set := NewRuleset(
		Rule{ID: "first-class", Match: Match{Command: "gh"}, Class: ClassReadOnly},
		Rule{ID: "second-class", Match: Match{Command: "*"}, Class: "destructive"},
		Rule{ID: "first-allow", Match: Match{Command: "gh"}, Effect: EffectAllow},
		Rule{ID: "second-allow", Match: Match{Command: "*"}, Effect: EffectAllow},
	)

	got, err := set.Evaluate(req, time.Now())
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}

	if got.RuleID() != "first-allow" {
		t.Errorf("effect rule: got %q, want first-allow", got.RuleID())
	}

	if got.ClassRule == nil || got.ClassRule.ID != "first-class" {
		t.Errorf("class rule: got %+v, want first-class", got.ClassRule)
	}

	if got.Class != ClassReadOnly || !got.ReadOnly() {
		t.Errorf("class: got %q", got.Class)
	}
}

func TestEvaluateLayeringByID(t *testing.T) {
	req := Request{
		Kind: KindRun, Command: "gh",
		Argv: []string{"pr", "view", "123"},
	}

	shipped, err := Load(strings.NewReader(`{"rules":[
		{"id":"gh-pr-view","match":{"command":"gh","argv":["pr","view","**"]},"class":"read-only"}
	]}`), SourceShipped, "gh.json")
	if err != nil {
		t.Fatalf("load the shipped rules: %v", err)
	}

	set := NewRuleset(shipped...)

	before, err := set.Evaluate(req, time.Now())
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}

	if !before.ReadOnly() || before.Decides() {
		t.Fatalf("shipped: got %+v, want a read-only class and no decision", before)
	}

	// The operator disagrees with the shipped rule and reuses its id, which
	// replaces it rather than adding a second rule.
	operator, err := Load(strings.NewReader(`{"rules":[
		{"id":"gh-pr-view","match":{"command":"gh","argv":["pr","view","**"]},"effect":"deny","reason":"noisy"}
	]}`), SourceOperator, "rules.json")
	if err != nil {
		t.Fatalf("load the operator rules: %v", err)
	}

	set.Layer(operator)

	if got := set.Rules(); len(got) != 1 {
		t.Fatalf("got %d rules after layering, want 1", len(got))
	}

	after, err := set.Evaluate(req, time.Now())
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}

	if after.Effect != EffectDeny || after.RuleID() != "gh-pr-view" {
		t.Fatalf("layered: got %q from %q, want a deny from gh-pr-view",
			after.Effect, after.RuleID())
	}

	if after.ReadOnly() {
		t.Error("the replaced rule's class survived the replacement")
	}

	if after.EffectRule.Source != SourceOperator ||
		after.EffectRule.Origin != "rules.json" {
		t.Errorf("got source %q from %q, want the operator's rule",
			after.EffectRule.Source, after.EffectRule.Origin)
	}
}

func TestEvaluateExpiry(t *testing.T) {
	now := time.Date(2026, 9, 8, 17, 0, 0, 0, time.UTC)
	past := now.Add(-time.Second)
	future := now.Add(time.Hour)

	req := Request{Kind: KindRun, Command: "gh", Argv: []string{"status"}}

	cases := []struct {
		name    string
		expires *time.Time
		want    Effect
	}{
		{name: "unexpired", expires: &future, want: EffectAllow},
		{name: "expired", expires: &past},
		{name: "expiring exactly now", expires: &now},
		{name: "no expiry", want: EffectAllow},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			set := NewRuleset(Rule{
				ID:      "timed",
				Match:   Match{Command: "gh"},
				Effect:  EffectAllow,
				Expires: c.expires,
			})

			got, err := set.Evaluate(req, now)
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}

			if got.Effect != c.want {
				t.Errorf("effect: got %q, want %q", got.Effect, c.want)
			}

			// Evaluation skips an expired rule without removing it,
			// so pruning stays the caller's to do when it is ready
			// to rewrite rules.json.
			if len(set.Rules()) != 1 {
				t.Error("evaluation removed a rule")
			}
		})
	}
}

func TestEvaluateReportsABrokenRule(t *testing.T) {
	set := NewRuleset(Rule{
		ID:     "broken",
		Match:  Match{Command: "{gh"},
		Effect: EffectDeny,
	})

	_, err := set.Evaluate(
		Request{Kind: KindRun, Command: "gh"}, time.Now())
	if err == nil {
		t.Fatal("want an error, got none")
	}

	if !strings.Contains(err.Error(), "broken") {
		t.Errorf("the error does not name the rule: %v", err)
	}
}

func TestUniqueID(t *testing.T) {
	set := NewRuleset(
		Rule{ID: "gh-pr-view", Match: Match{Command: "gh"}, Class: ClassReadOnly},
		Rule{ID: "gh-pr-view-2", Match: Match{Command: "gh"}, Class: ClassReadOnly},
	)

	cases := []struct {
		base string
		want string
	}{
		{base: "gh-pr-merge", want: "gh-pr-merge"},
		{base: "gh-pr-view", want: "gh-pr-view-3"},
	}

	for _, c := range cases {
		t.Run(c.base, func(t *testing.T) {
			if got := set.UniqueID(c.base); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// TestRulesetConcurrentUse checks the claim the type makes: the TUI edits the
// ruleset while the approval pipeline reads it. Run under -race.
func TestRulesetConcurrentUse(t *testing.T) {
	set := NewRuleset(
		Rule{ID: "gh", Match: Match{Command: "gh"}, Class: ClassReadOnly},
	)

	req := Request{Kind: KindRun, Command: "gh", Argv: []string{"status"}}
	now := time.Now()

	var wg sync.WaitGroup

	for range 8 {
		wg.Go(func() {
			for i := range 200 {
				if _, err := set.Evaluate(req, now); err != nil {
					t.Errorf("evaluate: %v", err)

					return
				}

				set.Rules()

				if i%50 == 0 {
					set.UniqueID("gh")
				}
			}
		})
	}

	for n := range 4 {
		wg.Go(func() {
			for i := range 100 {
				set.Layer([]Rule{{
					ID:     "operator-" + strconv.Itoa(n),
					Match:  Match{Command: "gh", Argv: []string{"status"}},
					Effect: EffectAllow,
				}})

				if i%25 == 0 {
					set.Prune(now)
				}
			}
		})
	}

	wg.Wait()
}
