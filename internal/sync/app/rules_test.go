package app_test

import (
	"testing"

	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// TestPromoteRule: a project rule is moved to its parent folder and then
// to global, a move to a narrower tier is refused, and undoing the last
// promotion puts it back in the folder.
func TestPromoteRule(t *testing.T) {
	targets(t, func(t *testing.T, _ *desk, m machine) { //nolint:thelper // A subtest body that targets runs in t.Run.
		ctx := t.Context()

		r, err := m.session.AddRule(ctx, localv1.RuleKind_RULE_KIND_IGNORE, &localv1.RuleScope{
			Tier: localv1.RuleTier_RULE_TIER_PROJECT, Folder: "f", Project: "p",
		}, "*.bak")
		must(t, err)

		p, err := m.session.PromoteRule(ctx, r.GetId(), localv1.RuleTier_RULE_TIER_PARENT)
		must(t, err)

		if p.GetId() != r.GetId() || p.GetTier() != localv1.RuleTier_RULE_TIER_PARENT ||
			p.GetFolderId() != "f" || p.GetProject() != "" {
			t.Fatalf("promoted to the folder = %v", p)
		}

		_, err = m.session.PromoteRule(ctx, r.GetId(), localv1.RuleTier_RULE_TIER_PROJECT)
		if err == nil {
			t.Error("a promotion to the project tier was accepted")
		}

		p, err = m.session.PromoteRule(ctx, r.GetId(), localv1.RuleTier_RULE_TIER_GLOBAL)
		must(t, err)

		if p.GetTier() != localv1.RuleTier_RULE_TIER_GLOBAL || p.GetFolderId() != "" {
			t.Fatalf("promoted to global = %v", p)
		}

		hist, err := m.session.RuleHistory(ctx, 10)
		must(t, err)

		if hist[0].GetAction() != localv1.RuleAction_RULE_ACTION_EDIT ||
			hist[0].GetBefore().GetTier() != localv1.RuleTier_RULE_TIER_PARENT ||
			hist[0].GetAfter().GetTier() != localv1.RuleTier_RULE_TIER_GLOBAL {
			t.Fatalf("newest change = %v", hist[0])
		}

		_, err = m.session.UndoRuleChange(ctx, hist[0].GetId())
		must(t, err)

		res, err := m.Client.Rules.ListRules(ctx, &localv1.ListRulesRequest{})
		must(t, err)

		for _, x := range res.GetRules() {
			if x.GetId() == r.GetId() && x.GetTier() != localv1.RuleTier_RULE_TIER_PARENT {
				t.Errorf("after undo the rule is in the %v tier", x.GetTier())
			}
		}
	})
}
