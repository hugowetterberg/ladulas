package desktop_test

import (
	"slices"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/frontend"
)

func TestRuleGroups(t *testing.T) {
	rules := []frontend.ToolRule{
		{ID: "kubectl-get", Effect: "allow", Match: `{"command":"kubectl","argv":["get","**"]}`},
		{ID: "grafana-read", Class: "read-only", Match: `{"server":"grafana","tool":"list_*"}`},
		{ID: "gh-view", Effect: "allow", Match: `{"command":"gh","argv":["pr","view","*"]}`},
		{ID: "kubectl-delete", Effect: "deny", Match: `{"command":"kubectl","argv":["delete","**"]}`},
		{ID: "by-kind", Effect: "deny", Match: `{"where":{"method":"x"}}`},
		{ID: "broken", Effect: "deny", Match: `{"command":`},
	}

	groups := desktop.RuleGroups(rules)

	var keys []string
	for _, g := range groups {
		keys = append(keys, g.Key)
	}

	want := []string{"command:gh", "command:kubectl", "server:grafana", "other"}
	if !slices.Equal(keys, want) {
		t.Fatalf("groups %v, want %v", keys, want)
	}

	kubectl := desktop.RuleGroupOf("command:kubectl", rules)
	if len(kubectl.Rules) != 2 || kubectl.Denies != 1 {
		t.Errorf("kubectl group %+v", kubectl)
	}

	if got := kubectl.Summary(); got != "Command · 2 rules · 1 denies" {
		t.Errorf("summary %q", got)
	}

	if other := desktop.RuleGroupOf("other", rules); len(other.Rules) != 2 {
		t.Errorf("other holds %d rules, want the where rule and the broken one", len(other.Rules))
	}

	if gone := desktop.RuleGroupOf("command:ssh", rules); gone.Title() != "ssh" || len(gone.Rules) != 0 {
		t.Errorf("a group with no rules left: %+v", gone)
	}
}

func TestMatchChips(t *testing.T) {
	m, err := desktop.ParseRuleMatch(`{"command":"kubectl","argv":["--context","gate\\.x","get","h?","**"],` +
		`"argv_excludes":["-o*"],"where":{"cwd":"/src"},"envfile":"ttrun.env"}`)
	if err != nil {
		t.Fatal(err)
	}

	line, conditions := desktop.MatchChips(m)

	wantLine := []desktop.Chip{
		{Text: "kubectl", Style: desktop.ChipCommand},
		{Text: "--context", Style: desktop.ChipLiteral},
		{Text: "gate.x", Style: desktop.ChipLiteral},
		{Text: "get", Style: desktop.ChipLiteral},
		{Text: "h?", Style: desktop.ChipGlob},
		{Text: desktop.RestChipText, Style: desktop.ChipRest},
	}
	if !slices.Equal(line, wantLine) {
		t.Errorf("line %v\nwant %v", line, wantLine)
	}

	wantConditions := []desktop.Chip{
		{Text: "not -o*", Style: desktop.ChipExclude},
		{Text: "cwd = /src", Style: desktop.ChipCondition},
		{Text: "envfile ttrun.env", Style: desktop.ChipCondition},
	}
	if !slices.Equal(conditions, wantConditions) {
		t.Errorf("conditions %v\nwant %v", conditions, wantConditions)
	}
}

func TestArgvSelectorChips(t *testing.T) {
	argv := []string{"--context", "stage", "get"}

	got := desktop.ArgvSelectorChips("kubectl", argv, 2)
	want := []desktop.Chip{
		{Text: "kubectl", Style: desktop.ChipCommand},
		{Text: "--context", Style: desktop.ChipLiteral},
		{Text: "stage", Style: desktop.ChipLiteral},
		{Text: desktop.RestChipText, Style: desktop.ChipRest},
		{Text: "get", Style: desktop.ChipUnpinned},
	}

	if !slices.Equal(got, want) {
		t.Errorf("chips %v\nwant %v", got, want)
	}

	if n := desktop.ClampPinned(9, argv); n != 3 {
		t.Errorf("ClampPinned(9) = %d", n)
	}
}

func TestSlideOf(t *testing.T) {
	list := desktop.Route{Name: desktop.RouteRules}
	group := desktop.RuleGroupRoute("command:kubectl")

	cases := []struct {
		from, to desktop.Route
		want     int
	}{
		{list, group, desktop.SlideIn},
		{group, list, desktop.SlideBack},
		{group, group, desktop.SlideNone},
		{desktop.Home, group, desktop.SlideNone},
		{list, desktop.Home, desktop.SlideNone},
	}

	for _, c := range cases {
		if got := desktop.SlideOf(c.from, c.to); got != c.want {
			t.Errorf("SlideOf(%v, %v) = %d, want %d", c.from, c.to, got, c.want)
		}
	}
}
