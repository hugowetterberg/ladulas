package toolrules

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMatchArgv(t *testing.T) {
	cases := []struct {
		name     string
		patterns []string
		argv     []string
		want     bool
		bad      bool
	}{
		{
			name: "no condition",
			argv: []string{"pr", "view", "123"},
			want: true,
		},
		{
			name:     "exact",
			patterns: []string{"pr", "view"},
			argv:     []string{"pr", "view"},
			want:     true,
		},
		{
			name:     "exact rejects a trailing argument",
			patterns: []string{"pr", "view"},
			argv:     []string{"pr", "view", "123"},
			want:     false,
		},
		{
			name:     "exact rejects a missing argument",
			patterns: []string{"pr", "view"},
			argv:     []string{"pr"},
			want:     false,
		},
		{
			name:     "rest takes the remaining arguments",
			patterns: []string{"pr", "view", ArgvRest},
			argv:     []string{"pr", "view", "123", "--json", "title"},
			want:     true,
		},
		{
			name:     "rest takes zero remaining arguments",
			patterns: []string{"pr", "view", ArgvRest},
			argv:     []string{"pr", "view"},
			want:     true,
		},
		{
			name:     "rest does not excuse a missing literal",
			patterns: []string{"pr", "view", ArgvRest},
			argv:     []string{"pr"},
			want:     false,
		},
		{
			name:     "any matches one argument only",
			patterns: []string{"pr", "merge", "*"},
			argv:     []string{"pr", "merge", "42"},
			want:     true,
		},
		{
			name:     "any does not span two arguments",
			patterns: []string{"pr", "merge", "*"},
			argv:     []string{"pr", "merge", "42", "--squash"},
			want:     false,
		},
		{
			name:     "any requires an argument",
			patterns: []string{"pr", "merge", "*"},
			argv:     []string{"pr", "merge"},
			want:     false,
		},
		{
			name:     "any and rest together",
			patterns: []string{"pr", "merge", "*", ArgvRest},
			argv:     []string{"pr", "merge", "42", "--squash"},
			want:     true,
		},
		{
			name:     "a token glob has no separator",
			patterns: []string{"api", "repos/*"},
			argv:     []string{"api", "repos/ttab/docat"},
			want:     true,
		},
		{
			name:     "rest before the last token is an error",
			patterns: []string{ArgvRest, "view"},
			argv:     []string{"pr", "view"},
			bad:      true,
		},
		{
			name:     "a malformed glob is an error",
			patterns: []string{"pr", "{view"},
			argv:     []string{"pr", "view"},
			bad:      true,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := MatchArgv(c.patterns, c.argv)

			switch {
			case c.bad && err == nil:
				t.Fatalf("want an error, got %v", got)
			case c.bad:
				return
			case err != nil:
				t.Fatalf("match: %v", err)
			}

			if got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

// ghAPIExcludes is the exclude list the README's read-only `gh api` rule
// carries. `gh api` defaults to GET unless a method flag or a field flag is
// present, and a field flag silently turns the request into a POST.
var ghAPIExcludes = []string{
	"-X*", "--method*", "-f", "-F", "--field*", "--raw-field*", "--input*",
	"graphql",
}

func TestGhAPIExcludes(t *testing.T) {
	rule := Rule{
		ID: "gh-api-get",
		Match: Match{
			Command:      "gh",
			Argv:         []string{"api", ArgvRest},
			ArgvExcludes: ghAPIExcludes,
		},
		Class: ClassReadOnly,
	}

	cases := []struct {
		name string
		argv []string
		want bool
	}{
		{
			name: "a plain get",
			argv: []string{"api", "repos/ttab/docat"},
			want: true,
		},
		{
			name: "paging flags are harmless",
			argv: []string{"api", "--paginate", "repos/ttab/docat/issues"},
			want: true,
		},
		{
			name: "an explicit method is excluded",
			argv: []string{"api", "-X", "POST", "repos/ttab/docat/issues"},
			want: false,
		},
		{
			name: "a joined method flag is excluded",
			argv: []string{"api", "-XDELETE", "repos/ttab/docat/issues/1"},
			want: false,
		},
		{
			name: "the long method flag is excluded",
			argv: []string{"api", "--method", "PATCH", "repos/ttab/docat"},
			want: false,
		},
		{
			name: "a joined long method flag is excluded",
			argv: []string{"api", "--method=PUT", "repos/ttab/docat"},
			want: false,
		},
		{
			name: "a field flag turns it into a post and is excluded",
			argv: []string{"api", "repos/ttab/docat/issues", "-f", "title=x"},
			want: false,
		},
		{
			name: "a raw field flag is excluded",
			argv: []string{"api", "repos/ttab/docat", "--raw-field=body=x"},
			want: false,
		},
		{
			name: "an input file is excluded",
			argv: []string{"api", "repos/ttab/docat", "--input", "body.json"},
			want: false,
		},
		{
			name: "graphql is never read-only",
			argv: []string{"api", "graphql", "-f", "query=x"},
			want: false,
		},
		{
			name: "a bare graphql call is still excluded",
			argv: []string{"api", "graphql"},
			want: false,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := Request{
				Kind:    KindRun,
				Command: "gh",
				Argv:    c.argv,
			}

			got, err := rule.Match.Matches(req)
			if err != nil {
				t.Fatalf("match: %v", err)
			}

			if got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestMatchWhere(t *testing.T) {
	cases := []struct {
		name  string
		where map[string]Values
		req   Request
		want  bool
		bad   bool
	}{
		{
			name: "no condition",
			req:  Request{Server: "grafana"},
			want: true,
		},
		{
			name:  "a list is any of",
			where: map[string]Values{"arguments.operation": {"list", "get", "versions"}},
			req: Request{
				Server:    "grafana",
				Tool:      "alerting_manage_rules",
				Arguments: json.RawMessage(`{"operation":"get","uid":"abc"}`),
			},
			want: true,
		},
		{
			name:  "a value outside the list does not match",
			where: map[string]Values{"arguments.operation": {"list", "get", "versions"}},
			req: Request{
				Server:    "grafana",
				Tool:      "alerting_manage_rules",
				Arguments: json.RawMessage(`{"operation":"delete","uid":"abc"}`),
			},
			want: false,
		},
		{
			name:  "a missing path does not match",
			where: map[string]Values{"arguments.operation": {"list"}},
			req: Request{
				Server:    "grafana",
				Tool:      "alerting_manage_rules",
				Arguments: json.RawMessage(`{"uid":"abc"}`),
			},
			want: false,
		},
		{
			name:  "a null path does not match",
			where: map[string]Values{"arguments.operation": {"*"}},
			req: Request{
				Server:    "grafana",
				Arguments: json.RawMessage(`{"operation":null}`),
			},
			want: false,
		},
		{
			name:  "an object path does not match",
			where: map[string]Values{"arguments.spec": {"*"}},
			req: Request{
				Server:    "grafana",
				Arguments: json.RawMessage(`{"spec":{"a":1}}`),
			},
			want: false,
		},
		{
			name:  "no arguments at all does not match",
			where: map[string]Values{"arguments.operation": {"list"}},
			req:   Request{Server: "grafana", Tool: "x"},
			want:  false,
		},
		{
			name: "every condition has to hold",
			where: map[string]Values{
				"arguments.operation": {"list"},
				"arguments.scope":     {"folder"},
			},
			req: Request{
				Server:    "grafana",
				Arguments: json.RawMessage(`{"operation":"list","scope":"org"}`),
			},
			want: false,
		},
		{
			name:  "a glob value matches",
			where: map[string]Values{"arguments.uid": {"docat-*"}},
			req: Request{
				Server:    "grafana",
				Arguments: json.RawMessage(`{"uid":"docat-dashboard"}`),
			},
			want: true,
		},
		{
			name:  "a nested path",
			where: map[string]Values{"arguments.target.namespace": {"elephant"}},
			req: Request{
				Server:    "k8s",
				Arguments: json.RawMessage(`{"target":{"namespace":"elephant"}}`),
			},
			want: true,
		},
		{
			name:  "an array is satisfied when every element is",
			where: map[string]Values{"arguments.labels": {"team=*", "env=*"}},
			req: Request{
				Server:    "grafana",
				Arguments: json.RawMessage(`{"labels":["team=core","env=prod"]}`),
			},
			want: true,
		},
		{
			name:  "one unmatched element is enough to fail",
			where: map[string]Values{"arguments.labels": {"env=prod"}},
			req: Request{
				Server:    "grafana",
				Arguments: json.RawMessage(`{"labels":["team=core","env=prod"]}`),
			},
			want: false,
		},
		{
			name:  "an approved value alongside another does not satisfy it",
			where: map[string]Values{"arguments.operation": {"list", "get", "versions"}},
			req: Request{
				Server:    "grafana",
				Tool:      "alerting_manage_rules",
				Arguments: json.RawMessage(`{"operation":["list","delete"],"uid":"x"}`),
			},
			want: false,
		},
		{
			name:  "and neither does the other order",
			where: map[string]Values{"arguments.operation": {"list", "get", "versions"}},
			req: Request{
				Server:    "grafana",
				Tool:      "alerting_manage_rules",
				Arguments: json.RawMessage(`{"operation":["delete","list"],"uid":"x"}`),
			},
			want: false,
		},
		{
			name:  "an empty array satisfies nothing",
			where: map[string]Values{"arguments.operation": {"*"}},
			req: Request{
				Server:    "grafana",
				Tool:      "alerting_manage_rules",
				Arguments: json.RawMessage(`{"operation":[]}`),
			},
			want: false,
		},
		{
			name:  "an object inside an array satisfies nothing",
			where: map[string]Values{"arguments.operation": {"*"}},
			req: Request{
				Server:    "grafana",
				Tool:      "alerting_manage_rules",
				Arguments: json.RawMessage(`{"operation":["list",{"op":"delete"}]}`),
			},
			want: false,
		},
		{
			name:  "an array index",
			where: map[string]Values{"argv.0": {"get"}},
			req: Request{
				Command: "kubectl",
				Argv:    []string{"get", "pods"},
			},
			want: true,
		},
		{
			name:  "a number is matched against its json text",
			where: map[string]Values{"arguments.limit": {"100"}},
			req: Request{
				Server:    "grafana",
				Arguments: json.RawMessage(`{"limit":100}`),
			},
			want: true,
		},
		{
			name:  "a boolean is matched against its json text",
			where: map[string]Values{"arguments.dry_run": {"true"}},
			req: Request{
				Server:    "grafana",
				Arguments: json.RawMessage(`{"dry_run":true}`),
			},
			want: true,
		},
		{
			name:  "a request field outside arguments is addressable",
			where: map[string]Values{"method": {"resources/read"}},
			req: Request{
				Kind:   KindMCP,
				Server: "linear",
				Method: "resources/read",
			},
			want: true,
		},
		{
			name:  "an empty value list matches nothing",
			where: map[string]Values{"arguments.operation": {}},
			req: Request{
				Server:    "grafana",
				Arguments: json.RawMessage(`{"operation":"list"}`),
			},
			want: false,
		},
		{
			name:  "a malformed glob is an error",
			where: map[string]Values{"arguments.operation": {"{list"}},
			req: Request{
				Server:    "grafana",
				Arguments: json.RawMessage(`{"operation":"list"}`),
			},
			bad: true,
		},
		{
			name:  "malformed arguments are an error",
			where: map[string]Values{"arguments.operation": {"list"}},
			req: Request{
				Server:    "grafana",
				Arguments: json.RawMessage(`{"operation":`),
			},
			bad: true,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := MatchWhere(c.where, c.req)

			switch {
			case c.bad && err == nil:
				t.Fatalf("want an error, got %v", got)
			case c.bad:
				return
			case err != nil:
				t.Fatalf("match: %v", err)
			}

			if got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestMatchRefs(t *testing.T) {
	cases := []struct {
		name     string
		patterns []string
		refs     []string
		want     bool
	}{
		{
			name: "no condition",
			refs: []string{"vault://kv/elephant/db"},
			want: true,
		},
		{
			name:     "every reference covered",
			patterns: []string{"vault://kv/elephant/*", "local://*"},
			refs:     []string{"vault://kv/elephant/db", "local://token"},
			want:     true,
		},
		{
			name:     "one uncovered reference is enough to fail",
			patterns: []string{"vault://kv/elephant/*"},
			refs:     []string{"vault://kv/elephant/db", "vault://kv/other/db"},
			want:     false,
		},
		{
			name:     "no references is trivially covered",
			patterns: []string{"vault://kv/elephant/*"},
			want:     true,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := MatchRefs(c.patterns, c.refs)
			if err != nil {
				t.Fatalf("match: %v", err)
			}

			if got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestMatchesGuardsConditionsByKind(t *testing.T) {
	mcp := Request{
		Kind:    KindMCP,
		Server:  "kubernetes-mcp-server",
		Method:  "resources/read",
		Session: "s1",
	}

	toolCall := Request{
		Kind:   KindMCP,
		Server: "kubernetes-mcp-server",
		Method: "tools/call",
		Tool:   "pods_list",
	}

	run := Request{
		Kind:    KindRun,
		Command: "gh",
		Argv:    []string{"pr", "view", "123"},
	}

	// The command line of a `docat run` invocation is the CPC's to choose,
	// and the resolution request carries it verbatim, so every condition a
	// rule about running gh can state is satisfied by it.
	secrets := Request{
		Kind:    KindSecrets,
		Command: "gh",
		Argv:    []string{"pr", "view", "123"},
		EnvFile: "evil.env",
		Refs:    []string{"vault://secret/prod/db#password"},
	}

	cases := []struct {
		name  string
		match Match
		req   Request
		want  bool
	}{
		{
			name:  "a tool glob does not reach a request without a tool",
			match: Match{Server: "kubernetes-mcp-server", Tool: "*"},
			req:   mcp,
			want:  false,
		},
		{
			name:  "a tool glob reaches a tool call",
			match: Match{Server: "kubernetes-mcp-server", Tool: "*"},
			req:   toolCall,
			want:  true,
		},
		{
			name:  "a command glob does not reach an mcp request",
			match: Match{Command: "*"},
			req:   toolCall,
			want:  false,
		},
		{
			name:  "an argv rest does not reach an mcp request",
			match: Match{Argv: []string{ArgvRest}},
			req:   toolCall,
			want:  false,
		},
		{
			name:  "a server glob does not reach a run",
			match: Match{Server: "*"},
			req:   run,
			want:  false,
		},
		{
			name:  "an envfile glob does not reach a run without one",
			match: Match{Command: "gh", EnvFile: "*"},
			req:   run,
			want:  false,
		},
		{
			name:  "a refs condition does not reach a run without refs",
			match: Match{Command: "gh", Refs: []string{"*"}},
			req:   run,
			want:  false,
		},
		{
			name:  "a command and argv match a run",
			match: Match{Command: "gh", Argv: []string{"pr", "view", ArgvRest}},
			req:   run,
			want:  true,
		},
		{
			name:  "a command and argv do not reach a resolution",
			match: Match{Command: "gh", Argv: []string{"pr", "view", ArgvRest}},
			req:   secrets,
			want:  false,
		},
		{
			name:  "a bare command glob does not reach a resolution",
			match: Match{Command: "*"},
			req:   secrets,
			want:  false,
		},
		{
			name:  "argv excludes alone do not reach a resolution",
			match: Match{ArgvExcludes: []string{"--nonesuch"}},
			req:   secrets,
			want:  false,
		},
		{
			name: "naming the env file makes it a resolution rule",
			match: Match{
				Command: "gh",
				Argv:    []string{"pr", "view", ArgvRest},
				EnvFile: "*.env",
			},
			req:  secrets,
			want: true,
		},
		{
			name: "naming the references makes it a resolution rule",
			match: Match{
				Command: "gh",
				Refs:    []string{"vault://secret/prod/*"},
			},
			req:  secrets,
			want: true,
		},
		{
			name: "naming the kind makes it a resolution rule",
			match: Match{
				Kind:    KindSecrets,
				Command: "gh",
				Argv:    []string{"pr", "view", ArgvRest},
			},
			req:  secrets,
			want: true,
		},
		{
			name: "a resolution rule does not reach the run it shares a command line with",
			match: Match{
				Kind:    KindSecrets,
				Command: "gh",
				Argv:    []string{"pr", "view", ArgvRest},
			},
			req:  run,
			want: false,
		},
		{
			name: "an explicit run kind narrows a resolution rule back to runs",
			match: Match{
				Kind:    KindRun,
				Command: "gh",
				EnvFile: "*.env",
			},
			req:  secrets,
			want: false,
		},
		{
			name:  "an mcp rule does not reach a run of the same name",
			match: Match{Kind: KindMCP, Command: "gh"},
			req:   run,
			want:  false,
		},
		{
			name:  "a where condition alone reaches every kind",
			match: Match{Where: map[string]Values{"kind": {"secrets"}}},
			req:   secrets,
			want:  true,
		},
		{
			name:  "and holds only for the kind it names",
			match: Match{Where: map[string]Values{"kind": {"secrets"}}},
			req:   run,
			want:  false,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := c.match.Matches(c.req)
			if err != nil {
				t.Fatalf("match: %v", err)
			}

			if got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestMatchesSecretResolution(t *testing.T) {
	req := Request{
		Kind:    KindSecrets,
		Command: "go",
		Argv:    []string{"run", "./cmd/thing"},
		EnvFile: "ttrun.env",
		Refs: []string{
			"vault://kv/elephant/db",
			"local://COOKIE_KEY_1",
		},
	}

	cases := []struct {
		name  string
		match Match
		want  bool
	}{
		{
			name: "envfile, refs, command and argv all hold",
			match: Match{
				Command: "go",
				Argv:    []string{"run", ArgvRest},
				EnvFile: "ttrun.env",
				Refs:    []string{"vault://kv/elephant/*", "local://*"},
			},
			want: true,
		},
		{
			name: "an envfile glob",
			match: Match{
				Command: "go",
				EnvFile: "*.env",
			},
			want: true,
		},
		{
			name: "the wrong envfile",
			match: Match{
				Command: "go",
				EnvFile: "prod.env",
			},
			want: false,
		},
		{
			name: "an uncovered reference",
			match: Match{
				Command: "go",
				Refs:    []string{"vault://kv/elephant/*"},
			},
			want: false,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := c.match.Matches(req)
			if err != nil {
				t.Fatalf("match: %v", err)
			}

			if got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

// TestValidatePatterns checks that the rule editor can be told which glob
// will not compile before it saves it. Loading a rule file deliberately does
// not do this: a glob that only fails when it is matched is documented to
// fail the whole evaluation, and moving that to load time would turn one
// broken rule into an HPC that will not start.
func TestValidatePatterns(t *testing.T) {
	for _, tc := range []struct {
		name  string
		match Match
		want  string
	}{
		{
			name:  "a whole match that compiles",
			match: Match{Command: "gh", Argv: []string{"pr", "view", "*", ArgvRest}},
		},
		{
			name:  "a broken command",
			match: Match{Command: "gh["},
			want:  "command:",
		},
		{
			name:  "a broken server",
			match: Match{Server: "[grafana"},
			want:  "server:",
		},
		{
			name:  "a broken tool",
			match: Match{Server: "grafana", Tool: "alerting["},
			want:  "tool:",
		},
		{
			name:  "a broken env file",
			match: Match{EnvFile: "ttrun[.env"},
			want:  "envfile:",
		},
		{
			name:  "a broken argv token, named by its position",
			match: Match{Command: "gh", Argv: []string{"pr", "view["}},
			want:  "argv 2:",
		},
		{
			name:  "a broken exclude",
			match: Match{Command: "gh", ArgvExcludes: []string{"-X", "--field["}},
			want:  "argv_excludes 2:",
		},
		{
			name:  "a broken ref",
			match: Match{Refs: []string{"vault://["}},
			want:  "refs 1:",
		},
		{
			name: "a broken where value, named by its path",
			match: Match{Where: map[string]Values{
				"arguments.operation": {"list", "get["},
			}},
			want: "where arguments.operation:",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.match.ValidatePatterns()

			if tc.want == "" {
				if err != nil {
					t.Fatalf("validate: %v", err)
				}

				return
			}

			if err == nil {
				t.Fatal("the broken glob was accepted")
			}

			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("the failure says %q, want it to name %q", err, tc.want)
			}
		})
	}
}
