package command

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/urfave/cli/v3"
	"google.golang.org/protobuf/types/known/timestamppb"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// setRuleFrom runs `rules set` with the given arguments, with the action
// replaced by one that builds the rule and stops before the daemon.
func setRuleFrom(t *testing.T, now time.Time, args ...string) (*ladulasv1.ToolRule, error) {
	t.Helper()

	var set *cli.Command

	for _, sub := range rulesCommand().Commands {
		if sub.Name == "set" {
			set = sub
		}
	}

	if set == nil {
		t.Fatal("rules has no set verb")
	}

	var (
		rule     *ladulasv1.ToolRule
		buildErr error
	)

	set.Action = func(_ context.Context, cmd *cli.Command) error {
		rule, buildErr = ruleFromFlags(cmd, cmd.Args().First(), now)

		return nil
	}

	if err := set.Run(t.Context(), append([]string{"set"}, args...)); err != nil {
		return nil, err
	}

	return rule, buildErr
}

func TestRulesSetBuildsTheRuleTheDaemonSaves(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	rule, err := setRuleFrom(t, now, "--allow", "--for", "1h",
		"--reason", "reading PRs",
		"--match", `{"kind":"run","argv":["gh","pr","view","**"]}`, "gh-pr-view")
	if err != nil {
		t.Fatal(err)
	}

	if rule.GetId() != "gh-pr-view" || rule.GetEffect() != "allow" ||
		rule.GetClass() != "" || rule.GetReason() != "reading PRs" {
		t.Errorf("built %v", rule)
	}

	if !rule.GetExpires().AsTime().Equal(now.Add(time.Hour)) {
		t.Errorf("expires %v, want an hour from now", rule.GetExpires().AsTime())
	}

	rule, err = setRuleFrom(t, now, "--read-only", "--match", `{"kind":"mcp"}`, "mcp-reads")
	if err != nil {
		t.Fatal(err)
	}

	if rule.GetClass() != "read-only" || rule.GetEffect() != "" || rule.GetExpires() != nil {
		t.Errorf("built %v", rule)
	}
}

func TestRulesSetRefusesAnAmbiguousRule(t *testing.T) {
	now := time.Now()

	for _, args := range [][]string{
		{"--match", `{}`, "none"},
		{"--allow", "--deny", "--match", `{}`, "both"},
		{"--allow", "--match", `{not json`, "bad"},
		{"--deny", "--for", "1h", "--match", `{}`, "deny-for"},
	} {
		if _, err := setRuleFrom(t, now, args...); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}

func TestRulesListSaysWhatEachRuleDoes(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	var out bytes.Buffer

	err := printRules(&out, &ladulasv1.ToolRulesResponse{
		Path:                "/home/me/.local/share/ladulas/rules.db",
		Loaded:              true,
		ReadOnlyAutoApprove: true,
		Rules: []*ladulasv1.ToolRule{
			{Id: "no-delete", Effect: "deny", MatchJson: "{\n  \"argv\": [\"gh\", \"repo\", \"delete\", \"**\"]\n}"},
			{Id: "old", Effect: "allow", MatchJson: `{}`, Expires: timestamppb.New(now.Add(-time.Minute))},
		},
	}, now)
	if err != nil {
		t.Fatal(err)
	}

	got := out.String()

	for _, want := range []string{
		"read-only auto-approval is on",
		`no-delete  deny`,
		`{"argv":["gh","repo","delete","**"]}`,
		"(expired)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the list lacks %q:\n%s", want, got)
		}
	}
}
