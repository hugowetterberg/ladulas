package appui

import (
	"slices"
	"testing"

	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// TestPromoteItems: a rule's menu offers the moves to broader tiers only,
// and none for an approval.
func TestPromoteItems(t *testing.T) {
	cases := []struct {
		kind localv1.RuleKind
		tier localv1.RuleTier
		want []string
	}{
		{
			localv1.RuleKind_RULE_KIND_IGNORE, localv1.RuleTier_RULE_TIER_PROJECT,
			[]string{"Move to parent folder", "Make global"},
		},
		{localv1.RuleKind_RULE_KIND_DEMOTE, localv1.RuleTier_RULE_TIER_PARENT, []string{"Make global"}},
		{localv1.RuleKind_RULE_KIND_IGNORE, localv1.RuleTier_RULE_TIER_GLOBAL, nil},
		{localv1.RuleKind_RULE_KIND_APPROVE, localv1.RuleTier_RULE_TIER_PROJECT, nil},
	}

	var r rulesPanel

	for _, c := range cases {
		var got []string

		for _, it := range r.promoteItems(&localv1.Rule{Kind: c.kind, Tier: c.tier, Pattern: "x"}) {
			got = append(got, it.Label)
		}

		if !slices.Equal(got, c.want) {
			t.Errorf("%v rule in the %v tier offers %v, want %v", c.kind, c.tier, got, c.want)
		}
	}
}
