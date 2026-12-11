package app

import (
	"testing"

	"github.com/hugowetterberg/ladulas/internal/toolrules"
)

// A rule saved with no id is named from its match and made unique; one that
// comes with an id keeps it, which is what editing a rule is (decision BC).
func TestAssignRuleID(t *testing.T) {
	set := toolrules.NewRuleset(toolrules.Rule{
		ID: "gh-pr-view", Effect: toolrules.EffectAllow,
		Match: toolrules.Match{Command: "gh", Argv: []string{"pr", "view", "*"}},
	})

	newRule := toolrules.Rule{
		Effect: toolrules.EffectAllow,
		Match:  toolrules.Match{Command: "gh", Argv: []string{"pr", "view", toolrules.ArgvRest}},
	}

	if got := assignRuleID(newRule, set); got != "gh-pr-view-2" {
		t.Errorf("a new rule was called %q, want gh-pr-view-2", got)
	}

	edited := newRule
	edited.ID = "gh-pr-view"

	if got := assignRuleID(edited, set); got != "gh-pr-view" {
		t.Errorf("an edited rule was renamed to %q", got)
	}

	blank := newRule
	blank.ID = "  "

	if got := assignRuleID(blank, set); got != "gh-pr-view-2" {
		t.Errorf("a rule with a blank id was called %q", got)
	}

	nameless := toolrules.Rule{
		Effect: toolrules.EffectDeny,
		Match:  toolrules.Match{Command: "*"},
	}

	if got := assignRuleID(nameless, set); got != "rule" {
		t.Errorf("a rule whose match names nothing was called %q, want rule", got)
	}
}
