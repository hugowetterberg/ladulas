package mcpserver_test

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/mcpserver"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func peerState(st mcpserver.SyncStatus, id string) string {
	for _, p := range st.Peers {
		if p.ID == id {
			return p.State
		}
	}

	return "missing"
}

// TestInSyncCheck: the in-sync check picks up a change without waiting
// for a scan, waits until the peer has it, and reports an offline peer as
// unknown.
func TestInSyncCheck(t *testing.T) {
	a, b := pair(t)

	a.write("hello.txt", "hello from a")

	st := call[mcpserver.SyncStatus](a, "sync_status", map[string]any{
		"path": a.path(""), "wait_seconds": 20,
	})

	if !st.InSync || st.TimedOut || !st.AllPeersOnline {
		t.Fatalf("sync status = %+v", st)
	}

	if st.Scan == nil || st.Scan.Changes == 0 {
		t.Errorf("the check did not pick up the change: %+v", st.Scan)
	}

	if got := peerState(st, b.ID()); got != mcpserver.PeerInSync {
		t.Errorf("b is %s, want %s", got, mcpserver.PeerInSync)
	}

	if got, _ := b.read("hello.txt"); got != "hello from a" {
		t.Errorf("in sync, but b has %q", got)
	}

	// The project can also be named by folder and project, and from a
	// path inside it.
	st = call[mcpserver.SyncStatus](b, "sync_status", map[string]any{
		"folder": folderID, "project": project, "wait_seconds": 20,
	})
	if !st.InSync || st.Project != project || st.Folder != folderID {
		t.Errorf("sync status on b = %+v", st)
	}

	st = call[mcpserver.SyncStatus](a, "sync_status", map[string]any{"path": a.path("hello.txt")})
	if st.Project != project {
		t.Errorf("sync status from a file = %+v", st)
	}

	b.stop()

	a.write("hello.txt", "changed while b is away")

	st = call[mcpserver.SyncStatus](a, "sync_status", map[string]any{
		"path": a.path(""), "wait_seconds": 0.5,
	})

	if got := peerState(st, b.ID()); got != mcpserver.PeerUnknown {
		t.Errorf("offline b is %s, want %s", got, mcpserver.PeerUnknown)
	}

	if st.AllPeersOnline || !st.InSync || st.TimedOut {
		t.Errorf("with b offline: %+v", st)
	}

	b.resume()
	connected(t, a, b)

	st = call[mcpserver.SyncStatus](a, "sync_status", map[string]any{
		"path": a.path(""), "wait_seconds": 20,
	})

	if !st.InSync || peerState(st, b.ID()) != mcpserver.PeerInSync {
		t.Fatalf("after b came back: %+v", st)
	}

	if got, _ := b.read("hello.txt"); got != "changed while b is away" {
		t.Errorf("b has %q", got)
	}

	// Paths outside every parent folder are refused.
	if _, msg := tryCall[mcpserver.SyncStatus](a, "sync_status", map[string]any{
		"path": t.TempDir(),
	}); msg == "" {
		t.Error("a path outside the parent folders was accepted")
	}
}

// TestActivateAndSyncDirectory: an agent wakes a resting project, and
// syncs a demoted directory without waiting for its poll.
func TestActivateAndSyncDirectory(t *testing.T) {
	a, b := pair(t)

	act := call[mcpserver.ActivateResult](a, "activate_project", map[string]any{
		"path": a.path(""),
	})
	if act.State != "active" || act.Scan == nil {
		t.Fatalf("activate = %+v", act)
	}

	rule := call[mcpserver.RuleInfo](a, "add_rule", map[string]any{
		"kind": "demote", "tier": "project", "path": a.path(""), "pattern": "gen/",
	})
	if rule.Tier != "project" || rule.Project != project || rule.Folder != folderID {
		t.Fatalf("demotion rule = %+v", rule)
	}

	a.write("gen/data.json", `{"v": 1}`)

	// Rescanning picks up the demotion.
	call[mcpserver.ActivateResult](a, "activate_project", map[string]any{"path": a.path("")})

	eventually(t, "gen is demoted on a", func() bool {
		act = call[mcpserver.ActivateResult](a, "activate_project", map[string]any{
			"path": a.path(""), "rescan": false,
		})

		return slices.ContainsFunc(act.Demoted, func(d mcpserver.Demotion) bool {
			return d.Path == "gen" && d.Reason == "rule"
		})
	})

	// Let b fetch the first version before changing it: a fetch that
	// finds the file changed under it makes a rescan gen itself, and that
	// rescan would take the change from the sync_directory call below.
	eventually(t, "b has the first version", func() bool {
		got, _ := b.read("gen/data.json")

		return got == `{"v": 1}`
	})

	a.write("gen/data.json", `{"v": 2}`)

	st := call[mcpserver.SyncStatus](a, "sync_directory", map[string]any{
		"path": a.path("gen"), "wait_seconds": 20,
	})

	if st.Scan == nil || st.Scan.Dir != "gen" || st.Scan.Changes == 0 {
		t.Errorf("sync_directory scan = %+v", st.Scan)
	}

	if len(st.Demoted) != 1 || st.Demoted[0].Path != "gen" {
		t.Errorf("sync_directory demotions = %+v", st.Demoted)
	}

	if !st.InSync {
		t.Fatalf("sync_directory status = %+v", st)
	}

	if got, _ := b.read("gen/data.json"); got != `{"v": 2}` {
		t.Errorf("b has %q", got)
	}

	if _, msg := tryCall[mcpserver.SyncStatus](a, "sync_directory", map[string]any{
		"path": a.path("gen/data.json"),
	}); msg == "" {
		t.Error("sync_directory accepted a file")
	}

	rep := call[mcpserver.StatusReport](a, "status", nil)

	if len(rep.Folders) != 1 || len(rep.Folders[0].Projects) != 1 {
		t.Fatalf("status = %+v", rep)
	}

	if p := rep.Folders[0].Projects[0]; p.State != "active" || len(p.Demoted) != 1 {
		t.Errorf("project status = %+v", p)
	}

	if len(rep.Peers) != 1 || rep.Peers[0].ID != b.ID() || !rep.Peers[0].Connected {
		t.Errorf("peers in status = %+v", rep.Peers)
	}
}

// TestRulesOverMCP: rules read and edited over MCP replicate, and every
// change is recorded in the history as made by mcp.
func TestRulesOverMCP(t *testing.T) {
	a, b := pair(t)

	r := call[mcpserver.RuleInfo](a, "add_rule", map[string]any{
		"kind": "ignore", "tier": "global", "pattern": "*.log",
	})

	r = call[mcpserver.RuleInfo](a, "edit_rule", map[string]any{"id": r.ID[:8], "pattern": "*.tmp"})
	if r.Pattern != "*.tmp" {
		t.Fatalf("edited rule = %+v", r)
	}

	eventually(t, "the rule reaches b", func() bool {
		list := call[mcpserver.RuleList](b, "list_rules", map[string]any{"path": b.path("")})

		return slices.ContainsFunc(list.Rules, func(x mcpserver.RuleInfo) bool {
			return x.ID == r.ID && x.Pattern == "*.tmp"
		})
	})

	list := call[mcpserver.RuleList](a, "list_rules", map[string]any{
		"kind": "ignore", "include_defaults": true,
	})

	if !slices.ContainsFunc(list.Defaults, func(d mcpserver.DefaultRule) bool {
		return d.Pattern == "node_modules/" || d.Pattern == "node_modules"
	}) {
		t.Errorf("defaults = %+v", list.Defaults)
	}

	if list.LargeFileLimit != largeLimit {
		t.Errorf("large-file limit = %d", list.LargeFileLimit)
	}

	call[mcpserver.DeleteResult](a, "delete_rule", map[string]any{"id": r.ID})

	hist := call[mcpserver.RuleHistory](a, "rule_history", map[string]any{"rule_id": r.ID})

	var actions []string

	for _, h := range hist.Changes {
		if h.Actor != "mcp" || h.FromPeer {
			t.Errorf("change not recorded as mcp: %+v", h)
		}

		actions = append(actions, h.Action)
	}

	if strings.Join(actions, ",") != "delete,edit,add" {
		t.Errorf("history actions = %v", actions)
	}

	if _, msg := tryCall[mcpserver.RuleInfo](a, "add_rule", map[string]any{
		"kind": "approve", "tier": "global", "pattern": "*.bin",
	}); msg == "" {
		t.Error("a global approval was accepted")
	}
}

// TestConflictsOverMCP: a concurrent edit is listed, shown with a diff
// and resolved over MCP, and the resolution syncs.
func TestConflictsOverMCP(t *testing.T) {
	a, b := pair(t)

	a.write("doc.txt", "line 1\nline 2\nline 3\n")

	call[mcpserver.SyncStatus](a, "sync_status", map[string]any{"path": a.path(""), "wait_seconds": 20})
	eventually(t, "b has doc.txt", hasContent(b, "doc.txt", "line 1\nline 2\nline 3\n"))

	base := time.Now().Add(-time.Hour).Truncate(time.Second)

	// Both edit while the other is away; b's edit is newer and wins.
	a.stop()
	b.write("doc.txt", "line 1\nline 2 on b\nline 3\n")
	must(t, os.Chtimes(b.path("doc.txt"), base.Add(time.Second), base.Add(time.Second)))
	call[mcpserver.SyncStatus](b, "sync_status", map[string]any{"path": b.path("")})
	b.stop()

	a.resume()
	a.write("doc.txt", "line 1\nline 2 on a\nline 3\n")
	must(t, os.Chtimes(a.path("doc.txt"), base, base))
	call[mcpserver.SyncStatus](a, "sync_status", map[string]any{"path": a.path("")})
	b.resume()
	connected(t, a, b)

	var list mcpserver.ConflictList

	eventually(t, "a lists the conflict", func() bool {
		list = call[mcpserver.ConflictList](a, "list_conflicts", map[string]any{"path": a.path("")})

		return len(list.Conflicts) == 1
	})

	c := list.Conflicts[0]
	if c.Path != "doc.txt" || !c.LoserKept || c.Loser.ID != a.ID() || c.Winner.ID != b.ID() ||
		c.Winner.Name != "b" || c.Reason != "concurrent-edit" {
		t.Errorf("conflict = %+v", c)
	}

	detail := call[mcpserver.ConflictDetail](a, "show_conflict", map[string]any{"id": c.ID[:6]})

	if !strings.Contains(detail.Diff, "-line 2 on b\n") || !strings.Contains(detail.Diff, "+line 2 on a\n") ||
		!strings.Contains(detail.Diff, " line 1\n") {
		t.Errorf("diff:\n%s", detail.Diff)
	}

	if !detail.Current.Exists || detail.Current.Kind != "file" || !detail.Loser.Exists {
		t.Errorf("versions = %+v / %+v", detail.Current, detail.Loser)
	}

	if _, msg := tryCall[mcpserver.ResolveResult](a, "resolve_conflict", map[string]any{
		"id": c.ID, "resolution": "merge-somehow",
	}); msg == "" {
		t.Error("an unknown resolution was accepted")
	}

	res := call[mcpserver.ResolveResult](a, "resolve_conflict", map[string]any{
		"id": c.ID, "resolution": mcpserver.ResolveKeepBoth,
	})

	if !strings.HasPrefix(res.Written, "doc.conflict-") {
		t.Fatalf("resolve = %+v", res)
	}

	call[mcpserver.SyncStatus](a, "sync_status", map[string]any{"path": a.path(""), "wait_seconds": 20})
	eventually(t, "b has the loser next to the file",
		hasContent(b, res.Written, "line 1\nline 2 on a\nline 3\n"))

	list = call[mcpserver.ConflictList](a, "list_conflicts", nil)
	if len(list.Conflicts) != 0 {
		t.Errorf("unresolved after resolving: %+v", list.Conflicts)
	}

	list = call[mcpserver.ConflictList](a, "list_conflicts", map[string]any{"include_resolved": true})
	if len(list.Conflicts) != 1 || !list.Conflicts[0].Resolved {
		t.Errorf("resolved conflicts: %+v", list.Conflicts)
	}
}

// TestTrashAndLargeFilesOverMCP: a file a peer deleted is listed in the
// trash and restored over MCP; a large file waits for an approval given
// over MCP.
func TestTrashAndLargeFilesOverMCP(t *testing.T) {
	a, b := pair(t)

	a.write("notes.txt", "keep me")
	call[mcpserver.SyncStatus](a, "sync_status", map[string]any{"path": a.path(""), "wait_seconds": 20})
	eventually(t, "b has notes.txt", hasContent(b, "notes.txt", "keep me"))

	must(t, os.Remove(b.path("notes.txt")))
	call[mcpserver.SyncStatus](b, "sync_status", map[string]any{"path": b.path(""), "wait_seconds": 20})

	// The trash record is committed after the file has moved there.
	var trash mcpserver.TrashList

	eventually(t, "a deletes notes.txt", func() bool {
		_, ok := a.read("notes.txt")
		trash = call[mcpserver.TrashList](a, "list_trash", map[string]any{"path": a.path("notes.txt")})

		return !ok && len(trash.Items) > 0
	})

	if len(trash.Items) != 1 || trash.Items[0].Reason != "deleted" || trash.Items[0].Peer == nil ||
		trash.Items[0].Peer.ID != b.ID() {
		t.Fatalf("trash = %+v", trash.Items)
	}

	res := call[mcpserver.RestoreResult](a, "restore_trash", map[string]any{"id": trash.Items[0].ID})
	if res.Restored != a.path("notes.txt") {
		t.Errorf("restored to %s", res.Restored)
	}

	if got, _ := a.read("notes.txt"); got != "keep me" {
		t.Errorf("a has %q after restoring", got)
	}

	call[mcpserver.SyncStatus](a, "sync_status", map[string]any{"path": a.path(""), "wait_seconds": 20})
	eventually(t, "b gets the restored file back", hasContent(b, "notes.txt", "keep me"))

	big := strings.Repeat("x", 4*largeLimit)
	a.write("data/big.bin", big)
	call[mcpserver.SyncStatus](a, "sync_status", map[string]any{"path": a.path("")})

	pending := call[mcpserver.PendingList](a, "list_large_files", map[string]any{"path": a.path("")})
	if len(pending.Files) != 1 || pending.Files[0].Path != "data/big.bin" ||
		pending.Files[0].AbsPath != a.path("data/big.bin") {
		t.Fatalf("pending = %+v", pending)
	}

	if _, ok := b.read("data/big.bin"); ok {
		t.Fatal("an unapproved large file reached b")
	}

	approval := call[mcpserver.RuleInfo](a, "approve_large_file", map[string]any{"path": a.path("data/big.bin")})
	if approval.Kind != "approve" || approval.Pattern != "/data/big.bin" {
		t.Errorf("approval = %+v", approval)
	}

	eventually(t, "b gets the approved file", hasContent(b, "data/big.bin", big))

	hist := call[mcpserver.RuleHistory](a, "rule_history", map[string]any{"rule_id": approval.ID})
	if len(hist.Changes) != 1 || hist.Changes[0].Actor != "mcp" {
		t.Errorf("approval history = %+v", hist.Changes)
	}
}

// TestNoPeerOrAdminTools: MCP offers no way to approve, forget or
// administer peers.
func TestNoPeerOrAdminTools(t *testing.T) {
	a := startPeer(t, "a")

	res, err := a.session.ListTools(t.Context(), &mcp.ListToolsParams{})
	must(t, err)

	want := []string{
		"activate_project", "add_rule", "approve_large_file", "delete_rule", "edit_rule",
		"list_conflicts", "list_large_files", "list_rules", "list_trash", "promote_rule", "resolve_conflict",
		"restore_trash", "rule_history", "show_conflict", "status", "sync_directory", "sync_status",
	}

	var names []string

	for _, tool := range res.Tools {
		names = append(names, tool.Name)

		if strings.Contains(tool.Name, "peer") || strings.Contains(tool.Name, "admin") {
			t.Errorf("tool %s touches peers or admin", tool.Name)
		}
	}

	slices.Sort(names)

	if !slices.Equal(names, want) {
		t.Errorf("tools = %v, want %v", names, want)
	}
}
