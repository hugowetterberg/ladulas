package mcpserver_test

import (
	"strings"
	"testing"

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
