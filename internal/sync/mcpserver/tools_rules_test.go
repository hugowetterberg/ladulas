package mcpserver_test

import (
	"strings"
	"testing"

	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/mcpserver"
)

// TestPromoteRuleOverMCP: a project rule promoted over MCP moves to the
// parent folder and then to global, keeping its ID, and a move to a
// narrower tier is refused.
func TestPromoteRuleOverMCP(t *testing.T) {
	a := startPeer(t, "a")

	r := call[mcpserver.RuleInfo](a, "add_rule", map[string]any{
		"kind": "ignore", "tier": "project", "path": a.path(""), "pattern": "*.bak",
	})

	p := call[mcpserver.RuleInfo](a, "promote_rule", map[string]any{"id": r.ID[:8], "to": "parent"})
	if p.ID != r.ID || p.Tier != "parent" || p.Folder != r.Folder || p.Project != "" {
		t.Fatalf("promoted to the folder = %+v, from %+v", p, r)
	}

	_, msg := tryCall[mcpserver.RuleInfo](a, "promote_rule", map[string]any{"id": r.ID, "to": "parent"})
	if !strings.Contains(msg, "cannot move") {
		t.Errorf("promoting a folder rule to the folder tier: %q", msg)
	}

	p = call[mcpserver.RuleInfo](a, "promote_rule", map[string]any{"id": r.ID, "to": "global"})
	if p.Tier != "global" || p.Folder != "" {
		t.Fatalf("promoted to global = %+v", p)
	}

	hist := call[mcpserver.RuleHistory](a, "rule_history", map[string]any{"rule_id": r.ID})
	if len(hist.Changes) != 3 || hist.Changes[0].Action != "edit" || hist.Changes[0].Actor != "mcp" {
		t.Errorf("history = %+v", hist.Changes)
	}
}

// TestAPersonsIgnoreRuleOverMCP: an ignore rule the app set is a person's
// (decision BM). MCP lists it as one, cannot edit, move or delete it, and
// the refusal points at the app.
func TestAPersonsIgnoreRuleOverMCP(t *testing.T) {
	a := startPeer(t, "a")

	res, err := a.Client.Rules.AddRule(t.Context(), &localv1.AddRuleRequest{
		Kind:    localv1.RuleKind_RULE_KIND_IGNORE,
		Scope:   &localv1.RuleScope{Tier: localv1.RuleTier_RULE_TIER_GLOBAL},
		Pattern: "secrets/",
		Actor:   "app",
	})
	if err != nil {
		t.Fatal(err)
	}

	id := res.GetRule().GetId()

	list := call[mcpserver.RuleList](a, "list_rules", map[string]any{"kind": "ignore"})
	if len(list.Rules) != 1 || list.Rules[0].Owner != "person" {
		t.Fatalf("list = %+v", list.Rules)
	}

	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"edit_rule", map[string]any{"id": id, "pattern": "nothing/"}},
		{"promote_rule", map[string]any{"id": id, "to": "global"}},
		{"delete_rule", map[string]any{"id": id}},
	} {
		_, msg := tryCall[mcpserver.RuleInfo](a, c.tool, c.args)
		if !strings.Contains(msg, "a person's") || !strings.Contains(msg, "Ladulås app") {
			t.Errorf("%s: %q", c.tool, msg)
		}
	}

	// A negation it adds is the agent's, and is set aside.
	neg := call[mcpserver.RuleInfo](a, "add_rule", map[string]any{
		"kind": "ignore", "tier": "project", "path": a.path(""), "pattern": "!secrets/",
	})
	if neg.Owner != "agent" {
		t.Fatalf("the negation = %+v", neg)
	}

	e, err := a.Daemon.Rules().Engine(t.Context(), neg.Folder, neg.Project)
	if err != nil {
		t.Fatal(err)
	}

	if !e.Ignored("secrets/token", false) {
		t.Error("MCP's negation re-included what a person ignores")
	}
}
