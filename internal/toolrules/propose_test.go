package toolrules

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestProposeArgv(t *testing.T) {
	cases := []struct {
		name string
		argv []string
		want []string
	}{
		{
			name: "no arguments is no condition",
			argv: nil,
			want: nil,
		},
		{
			name: "an identifier becomes a single wildcard",
			argv: []string{"pr", "view", "123"},
			want: []string{"pr", "view", "*"},
		},
		{
			name: "an identifier followed by flags takes the rest too",
			argv: []string{"pr", "merge", "42", "--squash"},
			want: []string{"pr", "merge", "*", ArgvRest},
		},
		{
			name: "a flag ends the literal prefix",
			argv: []string{"get", "pods", "-n", "elephant"},
			want: []string{"get", "pods", ArgvRest},
		},
		{
			name: "all-literal arguments still take a rest",
			argv: []string{"auth", "status"},
			want: []string{"auth", "status", ArgvRest},
		},
		{
			name: "a path names a thing and is kept",
			argv: []string{"run", "./cmd/thing"},
			want: []string{"run", "./cmd/thing", ArgvRest},
		},
		{
			name: "glob metacharacters in a kept argument are escaped",
			argv: []string{"api", "repos/*/docat"},
			want: []string{"api", `repos/\*/docat`, ArgvRest},
		},
		{
			name: "a leading identifier is generalised on its own",
			argv: []string{"v1beta1"},
			want: []string{"*"},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ProposeArgv(c.argv)

			if !slices.Equal(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// TestProposeArgvMatchesTheRequestItCameFrom is the property that makes a
// proposal usable: whatever the TUI offers has to match the request the
// operator is looking at.
func TestProposeArgvMatchesTheRequestItCameFrom(t *testing.T) {
	argvs := [][]string{
		{"pr", "view", "123"},
		{"pr", "merge", "42", "--squash"},
		{"get", "pods", "-n", "elephant"},
		{"auth", "status"},
		{"run", "./cmd/thing"},
		{"api", "repos/*/docat"},
		{"api", "repos/ttab/docat", "--jq", ".name"},
		{},
	}

	for _, argv := range argvs {
		t.Run(strings.Join(argv, " "), func(t *testing.T) {
			matched, err := MatchArgv(ProposeArgv(argv), argv)
			if err != nil {
				t.Fatalf("match: %v", err)
			}

			if !matched {
				t.Errorf("the proposal %q does not match %q",
					ProposeArgv(argv), argv)
			}
		})
	}
}

func TestProposeCommandRun(t *testing.T) {
	req := Request{
		ID:      "r1",
		Machine: "cpc-1",
		Kind:    KindRun,
		Command: "gh",
		Argv:    []string{"pr", "view", "123"},
		Cwd:     "/home/operator/Projects/docat",
	}

	rule := ProposeAllow(req)

	if rule.ID != "gh-pr-view" {
		t.Errorf("id: got %q, want gh-pr-view", rule.ID)
	}

	if rule.Effect != EffectAllow || rule.Class != "" {
		t.Errorf("got effect %q and class %q, want an allow", rule.Effect, rule.Class)
	}

	if rule.Source != SourceOperator {
		t.Errorf("source: got %q, want the operator", rule.Source)
	}

	if rule.Expires != nil {
		t.Errorf("expires: got %v, want none", rule.Expires)
	}

	if rule.Match.Command != "gh" {
		t.Errorf("command: got %q, want gh", rule.Match.Command)
	}

	if !slices.Equal(rule.Match.Argv, []string{"pr", "view", "*"}) {
		t.Errorf("argv: got %q, want pr view *", rule.Match.Argv)
	}

	if err := rule.Validate(); err != nil {
		t.Errorf("the proposal is not a usable rule: %v", err)
	}

	matched, err := rule.Match.Matches(req)
	if err != nil {
		t.Fatalf("match: %v", err)
	}

	if !matched {
		t.Error("the proposal does not match the request it came from")
	}

	// The operator approved a run, whose output stays on the HPC. A
	// resolution for the same command line hands the CPC the secret values
	// instead, and is a grant they have not been shown.
	resolution := req
	resolution.Kind = KindSecrets
	resolution.EnvFile = "evil.env"
	resolution.Refs = []string{"vault://secret/prod/db#password"}

	matched, err = rule.Match.Matches(resolution)
	if err != nil {
		t.Fatalf("match the resolution: %v", err)
	}

	if matched {
		t.Error("the proposal from a run covers resolving secrets for it")
	}
}

func TestProposeToolCallWithAnOperation(t *testing.T) {
	req := Request{
		Kind:      KindMCP,
		Server:    "grafana",
		Method:    "tools/call",
		Tool:      "alerting_manage_rules",
		Arguments: json.RawMessage(`{"operation":"list","limit":10}`),
	}

	rule := ProposeClass(req, ClassReadOnly)

	if rule.ID != "grafana-alerting_manage_rules-list" {
		t.Errorf("id: got %q", rule.ID)
	}

	if rule.Class != ClassReadOnly || rule.Effect != "" {
		t.Errorf("got class %q and effect %q, want a classification",
			rule.Class, rule.Effect)
	}

	if rule.Match.Server != "grafana" || rule.Match.Tool != "alerting_manage_rules" {
		t.Errorf("got server %q and tool %q",
			rule.Match.Server, rule.Match.Tool)
	}

	values, ok := rule.Match.Where["arguments.operation"]
	if !ok {
		t.Fatalf("no operation condition: %+v", rule.Match.Where)
	}

	if !slices.Equal(values, Values{"list"}) {
		t.Errorf("operation: got %q, want list", values)
	}

	if err := rule.Validate(); err != nil {
		t.Errorf("the proposal is not a usable rule: %v", err)
	}

	matched, err := rule.Match.Matches(req)
	if err != nil {
		t.Fatalf("match: %v", err)
	}

	if !matched {
		t.Error("the proposal does not match the request it came from")
	}

	// The other half of the combined tool is not covered by the proposal,
	// which is the whole point of naming the operation.
	other := req
	other.Arguments = json.RawMessage(`{"operation":"delete","uid":"abc"}`)

	matched, err = rule.Match.Matches(other)
	if err != nil {
		t.Fatalf("match: %v", err)
	}

	if matched {
		t.Error("the proposal covers the operation the operator did not see")
	}
}

func TestProposeToolCallWithoutAnOperation(t *testing.T) {
	req := Request{
		Kind:      KindMCP,
		Server:    "kubernetes-mcp-server",
		Method:    "tools/call",
		Tool:      "pods_list",
		Arguments: json.RawMessage(`{"namespace":"elephant"}`),
	}

	rule := ProposeClass(req, ClassReadOnly)

	if len(rule.Match.Where) != 0 {
		t.Errorf("where: got %+v, want none", rule.Match.Where)
	}

	if rule.ID != "kubernetes-mcp-server-pods_list" {
		t.Errorf("id: got %q", rule.ID)
	}

	matched, err := rule.Match.Matches(req)
	if err != nil {
		t.Fatalf("match: %v", err)
	}

	if !matched {
		t.Error("the proposal does not match the request it came from")
	}
}

func TestProposeNonToolMCPRequest(t *testing.T) {
	req := Request{
		Kind:   KindMCP,
		Server: "linear",
		Method: "resources/read",
	}

	rule := ProposeDeny(req, "not from Claude")

	if rule.Effect != EffectDeny || rule.Reason != "not from Claude" {
		t.Errorf("got %q with reason %q", rule.Effect, rule.Reason)
	}

	if rule.ID != "linear-resources-read" {
		t.Errorf("id: got %q", rule.ID)
	}

	// Match has no method field, so the proposal reaches the method
	// through a where condition on the request's own JSON.
	if !slices.Equal(rule.Match.Where["method"], Values{"resources/read"}) {
		t.Errorf("where: got %+v", rule.Match.Where)
	}

	matched, err := rule.Match.Matches(req)
	if err != nil {
		t.Fatalf("match: %v", err)
	}

	if !matched {
		t.Error("the proposal does not match the request it came from")
	}

	// It must not spread to the server's other methods.
	other := req
	other.Method = "resources/write"

	matched, err = rule.Match.Matches(other)
	if err != nil {
		t.Fatalf("match: %v", err)
	}

	if matched {
		t.Error("the proposal covers a method the operator did not see")
	}
}

func TestProposeSecretResolution(t *testing.T) {
	req := Request{
		Kind:    KindSecrets,
		Command: "go",
		Argv:    []string{"run", "./cmd/thing"},
		EnvFile: "ttrun.env",
		Refs:    []string{"vault://kv/elephant/db", "local://COOKIE_KEY_1"},
	}

	rule := ProposeAllow(req)

	if rule.ID != "secrets-go-run-cmd-thing" {
		t.Errorf("id: got %q", rule.ID)
	}

	if rule.Match.Kind != KindSecrets {
		t.Errorf("kind: got %q, want the resolution named outright",
			rule.Match.Kind)
	}

	if rule.Match.EnvFile != "ttrun.env" {
		t.Errorf("envfile: got %q", rule.Match.EnvFile)
	}

	if !slices.Equal(rule.Match.Refs, req.Refs) {
		t.Errorf("refs: got %q, want %q", rule.Match.Refs, req.Refs)
	}

	matched, err := rule.Match.Matches(req)
	if err != nil {
		t.Fatalf("match: %v", err)
	}

	if !matched {
		t.Error("the proposal does not match the request it came from")
	}

	// An env file that has grown a reference the operator never saw is not
	// covered, so the resolution prompts again.
	grown := req
	grown.Refs = append(slices.Clone(req.Refs), "vault://kv/prod/root")

	matched, err = rule.Match.Matches(grown)
	if err != nil {
		t.Fatalf("match: %v", err)
	}

	if matched {
		t.Error("the proposal covers a reference the operator did not see")
	}

	// And it does not spread to running the command it names, which is a
	// different grant with a different blast radius.
	asRun := Request{
		Kind:    KindRun,
		Command: req.Command,
		Argv:    req.Argv,
	}

	matched, err = rule.Match.Matches(asRun)
	if err != nil {
		t.Fatalf("match the run: %v", err)
	}

	if matched {
		t.Error("the proposal from a resolution covers running the command")
	}
}

func TestProposeOptions(t *testing.T) {
	req := Request{
		Kind:      KindMCP,
		Server:    "grafana",
		Tool:      "alerting_manage_silences",
		Arguments: json.RawMessage(`{"mode":"list"}`),
	}

	until := time.Date(2026, 9, 8, 17, 0, 0, 0, time.UTC)

	rule := ProposeAllow(req,
		WithProposedID("silences-for-the-window"),
		WithProposedExpiry(until),
	)

	if rule.ID != "silences-for-the-window" {
		t.Errorf("id: got %q", rule.ID)
	}

	if rule.Expires == nil || !rule.Expires.Equal(until) {
		t.Errorf("expires: got %v, want %v", rule.Expires, until)
	}

	if !rule.Expired(until.Add(time.Second)) || rule.Expired(until.Add(-time.Second)) {
		t.Error("the timed rule does not expire when it says it does")
	}

	// mode is one of the default discriminator fields.
	if !slices.Equal(rule.Match.Where["arguments.mode"], Values{"list"}) {
		t.Errorf("where: got %+v", rule.Match.Where)
	}

	narrowed := ProposeAllow(req, WithDiscriminatorFields("limit"))

	if len(narrowed.Match.Where) != 0 {
		t.Errorf("where: got %+v, want none for a field that is absent",
			narrowed.Match.Where)
	}
}

func TestProposeID(t *testing.T) {
	cases := []struct {
		name string
		req  Request
		want string
	}{
		{
			name: "a command with subcommands",
			req: Request{
				Kind: KindRun, Command: "kubectl",
				Argv: []string{"get", "pods", "-n", "elephant"},
			},
			want: "kubectl-get-pods",
		},
		{
			name: "a command whose first argument is an identifier",
			req: Request{
				Kind: KindRun, Command: "gh",
				Argv: []string{"1234"},
			},
			want: "gh",
		},
		{
			name: "a server name with a suffix",
			req: Request{
				Kind: KindMCP, Server: "grafana-old",
				Tool: "list_datasources",
			},
			want: "grafana-old-list_datasources",
		},
		{
			name: "a request that names nothing",
			req:  Request{Kind: KindMCP},
			want: "rule",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ProposeID(c.req); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// The window's argument selector walks the pinned count from LiteralArgs
// up, and a kubectl call that opens with --context has none to start from:
// four steps pin the context and the subcommands, and the proposal is the
// rule written by hand for it, byte for byte.
func TestProposeArgvPrefixKubectlContext(t *testing.T) {
	req := Request{
		Kind:    KindRun,
		Command: "kubectl",
		Argv:    []string{"--context", "gate.tt.se-stage-ele000-0", "get", "hr", "elephant-index"},
	}

	if n := LiteralArgs(req.Argv); n != 0 {
		t.Fatalf("LiteralArgs = %d, want 0: a flag first pins nothing", n)
	}

	rule := ProposeAllow(req, WithArgvPrefix(4))

	got, err := json.Marshal(rule.Match)
	if err != nil {
		t.Fatal(err)
	}

	const want = `{"command":"kubectl","argv":["--context","gate.tt.se-stage-ele000-0","get","hr","**"]}`

	if string(got) != want {
		t.Errorf("match %s\nwant  %s", got, want)
	}

	if rule.ID != "kubectl-context-gate-tt-se-stage-ele000-0-get-hr" {
		t.Errorf("id %q", rule.ID)
	}

	matches, err := rule.Match.Matches(req)
	if err != nil || !matches {
		t.Errorf("the proposal does not match its own request: %v %v", matches, err)
	}
}

func TestMatchID(t *testing.T) {
	cases := []struct {
		name  string
		match Match
		want  string
	}{
		{
			name:  "the literal tokens before the first glob",
			match: Match{Command: "gh", Argv: []string{"pr", "view", "*"}},
			want:  "gh-pr-view",
		},
		{
			name:  "a rest ends it too",
			match: Match{Command: "kubectl", Argv: []string{"get", "pods", ArgvRest}},
			want:  "kubectl-get-pods",
		},
		{
			name:  "an escaped token is a pattern, and ends it",
			match: Match{Command: "gh", Argv: []string{"api", `\*`, "repos"}},
			want:  "gh-api",
		},
		{
			name:  "a command alone",
			match: Match{Command: "gh"},
			want:  "gh",
		},
		{
			name:  "a server and a tool",
			match: Match{Server: "grafana", Tool: "search_dashboards"},
			want:  "grafana-search_dashboards",
		},
		{
			name: "a combined tool's operation",
			match: Match{
				Server: "grafana", Tool: "alerting_manage_rules",
				Where: map[string]Values{"arguments.operation": {"list"}},
			},
			want: "grafana-alerting_manage_rules-list",
		},
		{
			name:  "a secrets rule says so",
			match: Match{Kind: KindSecrets, Command: "go", Argv: []string{"run", "**"}},
			want:  "secrets-go-run",
		},
		{
			name:  "an env file alone",
			match: Match{EnvFile: "*/ttrun.env"},
			want:  "secrets",
		},
		{
			name:  "a command that is only a glob names nothing",
			match: Match{Command: "*", Argv: []string{"*"}},
			want:  "rule",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := MatchID(c.match); got != c.want {
				t.Errorf("MatchID = %q, want %q", got, c.want)
			}
		})
	}
}
