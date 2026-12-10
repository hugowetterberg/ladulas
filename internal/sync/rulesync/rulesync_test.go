package rulesync_test

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/config"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/rulesync"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
)

const (
	folderID = "shared"
	project  = "proj"
	// largeLimit stands in for the 100 MB limit, so that the tests need
	// not write large files.
	largeLimit = 1024
)

// peer is a daemon with one parent folder, shared with the other peers of
// a test by its folder ID.
type peer struct {
	*daemontest.Instance

	t        *testing.T
	name     string
	root     string
	folder   index.Folder
	ruleOpts rulesync.Options
}

func startPeer(t *testing.T, name string) *peer {
	t.Helper()

	return startPeerWith(t, name, rulesync.Options{})
}

func startPeerWith(t *testing.T, name string, opts rulesync.Options) *peer {
	t.Helper()

	p := peer{t: t, name: name, root: filepath.Join(t.TempDir(), "tree-"+name), ruleOpts: opts}

	err := os.MkdirAll(filepath.Join(p.root, project), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	p.start(daemontest.NewConfig(t))

	return &p
}

func logLevel() slog.Level {
	if os.Getenv("PSYNC_TEST_DEBUG") != "" {
		return slog.LevelDebug
	}

	return slog.LevelWarn
}

func (p *peer) start(cfg config.Config) {
	p.t.Helper()

	p.Instance = daemontest.Start(p.t, p.name,
		daemontest.WithConfig(cfg),
		daemontest.WithLargeFileLimit(largeLimit),
		daemontest.WithRuleSync(p.ruleOpts),
		daemontest.WithLogLevel(logLevel()))

	// A restart must come back on the same port: the other peers know
	// this one by its address.
	p.Config.PeerAddr = p.PeerAddr()

	err := scanner.PrepareFolder(p.root)
	if err != nil {
		p.t.Fatal(err)
	}

	ctx := p.t.Context()

	folders, err := p.Daemon.Index().Folders(ctx)
	if err != nil {
		p.t.Fatal(err)
	}

	if len(folders) == 1 {
		p.folder = folders[0]
	} else {
		p.folder, err = p.Daemon.Index().AddFolder(ctx, folderID, p.root)
		if err != nil {
			p.t.Fatal(err)
		}
	}

	// The activity manager is what rescans a project when its rules
	// change.
	err = p.Daemon.Activity().SyncFolders(ctx)
	if err != nil {
		p.t.Fatal(err)
	}
}

func (p *peer) stop() {
	p.t.Helper()

	err := p.Stop()
	if err != nil {
		p.t.Fatal(err)
	}
}

func (p *peer) resume() {
	p.t.Helper()

	p.start(p.Config)
}

func (p *peer) path(rel string) string {
	return filepath.Join(p.root, project, filepath.FromSlash(rel))
}

func (p *peer) write(rel, content string) {
	p.t.Helper()

	err := os.MkdirAll(filepath.Dir(p.path(rel)), 0o755)
	if err != nil {
		p.t.Fatal(err)
	}

	err = os.WriteFile(p.path(rel), []byte(content), 0o644)
	if err != nil {
		p.t.Fatal(err)
	}
}

func (p *peer) read(rel string) (string, bool) {
	data, err := os.ReadFile(p.path(rel))
	if err != nil {
		return "", false
	}

	return string(data), true
}

func (p *peer) scan() {
	p.t.Helper()

	_, err := p.Daemon.Scanner().ScanFolder(p.t.Context(), p.folder)
	if err != nil {
		p.t.Fatalf("%s: scan: %v", p.name, err)
	}

	p.Daemon.Sync().Notify()
}

// tracked reports whether the index has a live entry for a path.
func (p *peer) tracked(rel string) bool {
	p.t.Helper()

	pr, err := p.Daemon.Index().Project(p.t.Context(), p.folder.ID, project)
	if err != nil {
		p.t.Fatal(err)
	}

	e, err := p.Daemon.Index().Entry(p.t.Context(), pr.ID, rel)

	return err == nil && !e.Deleted
}

// rules lists a peer's rules as id → "kind pattern".
func (p *peer) rules() map[string]string {
	p.t.Helper()

	res, err := p.Client.Rules.ListRules(p.t.Context(), &localv1.ListRulesRequest{})
	if err != nil {
		p.t.Fatal(err)
	}

	out := make(map[string]string)

	for _, r := range res.GetRules() {
		out[r.GetId()] = fmt.Sprintf("%v %s", r.GetKind(), r.GetPattern())
	}

	return out
}

// storedRows counts the rows of the rule table, tombstones included.
func (p *peer) storedRows() int {
	p.t.Helper()

	var n int

	err := p.Daemon.DB().QueryRowContext(p.t.Context(), `SELECT count(*) FROM rule`).Scan(&n)
	if err != nil {
		p.t.Fatal(err)
	}

	return n
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(20 * time.Second)

	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}

		time.Sleep(50 * time.Millisecond)
	}
}

func hasContent(p *peer, rel, want string) func() bool {
	return func() bool {
		got, ok := p.read(rel)

		return ok && got == want
	}
}

func hasRule(p *peer, id, want string) func() bool {
	return func() bool { return p.rules()[id] == want }
}

func addRule(t *testing.T, p *peer, kind localv1.RuleKind, scope *localv1.RuleScope, pattern string) string {
	t.Helper()

	res, err := p.Client.Rules.AddRule(t.Context(), &localv1.AddRuleRequest{
		Kind: kind, Scope: scope, Pattern: pattern, Actor: "test",
	})
	if err != nil {
		t.Fatal(err)
	}

	return res.GetRule().GetId()
}

var (
	global       = &localv1.RuleScope{Tier: localv1.RuleTier_RULE_TIER_GLOBAL}
	projectScope = &localv1.RuleScope{
		Tier: localv1.RuleTier_RULE_TIER_PROJECT, Folder: folderID, Project: project,
	}
)

func pair(t *testing.T) (*peer, *peer) {
	t.Helper()

	a := startPeer(t, "a")
	b := startPeer(t, "b")

	daemontest.Pair(t, a.Instance, b.Instance)

	return a, b
}

// TestRuleEditAppliesOnEveryPeer: a rule edited on one peer applies on all
// of them, and the files a new rule matches stay on every peer and stop
// being tracked.
func TestRuleEditAppliesOnEveryPeer(t *testing.T) {
	ctx := t.Context()
	a, b := pair(t)

	a.write("keep.txt", "keep 1")
	a.write("app.log", "log 1")
	a.scan()

	eventually(t, "b has the files", func() bool {
		return hasContent(b, "keep.txt", "keep 1")() && hasContent(b, "app.log", "log 1")()
	})
	eventually(t, "b tracks app.log", func() bool { return b.tracked("app.log") })

	id := addRule(t, a, localv1.RuleKind_RULE_KIND_IGNORE, global, "*.log")
	ignoreLog := "RULE_KIND_IGNORE *.log"

	eventually(t, "b has the rule", hasRule(b, id, ignoreLog))

	// Both stop tracking app.log by themselves, and keep the file.
	eventually(t, "neither tracks app.log", func() bool {
		return !a.tracked("app.log") && !b.tracked("app.log")
	})

	if !hasContent(a, "app.log", "log 1")() || !hasContent(b, "app.log", "log 1")() {
		t.Fatal("a newly ignored file was not kept on every peer")
	}

	// An ignored file's changes no longer travel.
	a.write("app.log", "log 2")
	a.write("keep.txt", "keep 2")
	a.scan()

	eventually(t, "b has keep.txt 2", hasContent(b, "keep.txt", "keep 2"))

	if got, _ := b.read("app.log"); got != "log 1" {
		t.Fatalf("an ignored file synced: %q", got)
	}

	// Edited on b, the rule changes on a: app.log is tracked again and
	// syncs.
	_, err := b.Client.Rules.UpdateRule(ctx, &localv1.UpdateRuleRequest{
		Id: id, Pattern: "*.tmp", Actor: "test",
	})
	if err != nil {
		t.Fatal(err)
	}

	eventually(t, "a has the edited rule", hasRule(a, id, "RULE_KIND_IGNORE *.tmp"))
	eventually(t, "app.log syncs again", hasContent(b, "app.log", "log 2"))

	// Deleted on a, the rule goes from b, and once b has acknowledged
	// the deletion both drop the tombstone.
	_, err = a.Client.Rules.DeleteRule(ctx, &localv1.DeleteRuleRequest{Id: id, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}

	eventually(t, "b drops the rule", func() bool { return len(b.rules()) == 0 })
	eventually(t, "tombstones are released", func() bool {
		return a.storedRows() == 0 && b.storedRows() == 0
	})
}

// TestConcurrentRuleEditsConverge: edits made on two peers that could not
// see each other converge: the newer edit wins, and an edit beats a
// delete.
func TestConcurrentRuleEditsConverge(t *testing.T) {
	ctx := t.Context()
	a, b := pair(t)

	edited := addRule(t, a, localv1.RuleKind_RULE_KIND_IGNORE, global, "*.log")
	deleted := addRule(t, a, localv1.RuleKind_RULE_KIND_DEMOTE, global, "gen/")

	eventually(t, "b has both rules", func() bool { return len(b.rules()) == 2 })

	update := func(p *peer, id, pattern string) {
		t.Helper()

		_, err := p.Client.Rules.UpdateRule(ctx, &localv1.UpdateRuleRequest{
			Id: id, Pattern: pattern, Actor: "test",
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// Each side changes the rules while the other is down.
	b.stop()
	update(a, edited, "*.old")
	update(a, deleted, "generated/")
	a.stop()

	b.resume()

	time.Sleep(10 * time.Millisecond) // b's edit is the newer one

	update(b, edited, "*.new")

	_, err := b.Client.Rules.DeleteRule(ctx, &localv1.DeleteRuleRequest{Id: deleted, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}

	a.resume()

	want := map[string]string{
		edited:  "RULE_KIND_IGNORE *.new",
		deleted: "RULE_KIND_DEMOTE generated/",
	}

	for _, p := range []*peer{a, b} {
		eventually(t, p.name+" converges", func() bool {
			got := p.rules()

			return len(got) == len(want) && got[edited] == want[edited] &&
				got[deleted] == want[deleted]
		})
	}

	// The delete that lost is in b's history, and so is the edit that
	// beat it.
	res, err := b.Client.Rules.ListRuleHistory(ctx, &localv1.ListRuleHistoryRequest{RuleId: deleted})
	if err != nil {
		t.Fatal(err)
	}

	last := res.GetChanges()[0]
	if !last.GetFromPeer() || last.GetAction() != localv1.RuleAction_RULE_ACTION_ADD ||
		last.GetAfter().GetPattern() != "generated/" {
		t.Errorf("b's latest change to the deleted rule: %v", last)
	}
}

// TestLargeFileWaitsForApproval: a file over the limit is not synced until
// a matching approval arrives, from whichever peer.
func TestLargeFileWaitsForApproval(t *testing.T) {
	ctx := t.Context()
	a, b := pair(t)

	big := string(bytes.Repeat([]byte("x"), 4*largeLimit))

	a.write("small.txt", "small")
	a.write("data/big.bin", big)
	a.scan()

	eventually(t, "b has small.txt", hasContent(b, "small.txt", "small"))

	res, err := a.Client.Rules.ListPendingLargeFiles(ctx, &localv1.ListPendingLargeFilesRequest{})
	if err != nil {
		t.Fatal(err)
	}

	if len(res.GetFiles()) != 1 || res.GetFiles()[0].GetPath() != "data/big.bin" ||
		res.GetLimitBytes() != largeLimit {
		t.Fatalf("pending on a: %v", res)
	}

	// Give a's announcement time to have been dropped, not merely late.
	time.Sleep(500 * time.Millisecond)

	if _, ok := b.read("data/big.bin"); ok {
		t.Fatal("a large file synced without an approval")
	}

	// Approved on b, the approval reaches a, which sends the file.
	addRule(t, b, localv1.RuleKind_RULE_KIND_APPROVE, projectScope, "data/*.bin")

	eventually(t, "b has the large file", hasContent(b, "data/big.bin", big))

	res, err = a.Client.Rules.ListPendingLargeFiles(ctx, &localv1.ListPendingLargeFilesRequest{
		Folder: folderID, Project: project,
	})
	if err != nil {
		t.Fatal(err)
	}

	if len(res.GetFiles()) != 0 {
		t.Errorf("still pending after the approval: %v", res.GetFiles())
	}

	// The approval covers later versions too.
	big2 := string(bytes.Repeat([]byte("y"), 4*largeLimit))
	a.write("data/big.bin", big2)
	a.scan()

	eventually(t, "b has the new version", hasContent(b, "data/big.bin", big2))
}

// TestUndoFromHistory: a change made on one peer can be undone on another,
// from its history, and the undo replicates like any change.
func TestUndoFromHistory(t *testing.T) {
	ctx := t.Context()
	a, b := pair(t)

	id := addRule(t, a, localv1.RuleKind_RULE_KIND_IGNORE, projectScope, "build/")
	eventually(t, "b has the rule", hasRule(b, id, "RULE_KIND_IGNORE build/"))

	_, err := a.Client.Rules.DeleteRule(ctx, &localv1.DeleteRuleRequest{Id: id, Actor: "mcp"})
	if err != nil {
		t.Fatal(err)
	}

	eventually(t, "b drops the rule", func() bool { return len(b.rules()) == 0 })

	hist, err := b.Client.Rules.ListRuleHistory(ctx, &localv1.ListRuleHistoryRequest{})
	if err != nil {
		t.Fatal(err)
	}

	del := hist.GetChanges()[0]
	if del.GetAction() != localv1.RuleAction_RULE_ACTION_DELETE || !del.GetFromPeer() ||
		del.GetActor() != a.ID() {
		t.Fatalf("b's latest change: %v", del)
	}

	undo, err := b.Client.Rules.UndoRuleChange(ctx, &localv1.UndoRuleChangeRequest{
		Id: del.GetId(), Actor: "app",
	})
	if err != nil {
		t.Fatal(err)
	}

	if undo.GetChange().GetUndoes() != del.GetId() {
		t.Errorf("undo: %v", undo.GetChange())
	}

	eventually(t, "a has the rule back", hasRule(a, id, "RULE_KIND_IGNORE build/"))

	hist, err = a.Client.Rules.ListRuleHistory(ctx, &localv1.ListRuleHistoryRequest{RuleId: id})
	if err != nil {
		t.Fatal(err)
	}

	if got := hist.GetChanges()[0]; !got.GetFromPeer() || got.GetActor() != b.ID() {
		t.Errorf("a's latest change: %v", got)
	}
}

// TestDeletedRuleDoesNotComeBack: a peer sends back the rules it merges.
// A tombstone is kept until those have arrived, or a version of the rule
// from before it was deleted, still on its way back, would be taken for a
// rule this machine never had, and the rule would come back.
func TestDeletedRuleDoesNotComeBack(t *testing.T) {
	ctx := t.Context()

	var (
		hold    atomic.Bool
		release = make(chan struct{})
		once    sync.Once
	)

	unhold := func() {
		once.Do(func() {
			hold.Store(false)
			close(release)
		})
	}

	a := startPeerWith(t, "a", rulesync.Options{
		BeforeMerge: func(string) {
			if hold.Load() {
				<-release
			}
		},
	})
	b := startPeer(t, "b")

	daemontest.Pair(t, a.Instance, b.Instance)

	// Cleanups run last first: a's merging is released before the
	// daemons are stopped, or stopping a would wait for it.
	t.Cleanup(unhold)

	// From here a merges nothing of b's: what b sends back stays on its
	// way.
	hold.Store(true)

	id := addRule(t, a, localv1.RuleKind_RULE_KIND_IGNORE, global, "*.tmp")
	eventually(t, "b has the rule", hasRule(b, id, "RULE_KIND_IGNORE *.tmp"))

	_, err := a.Client.Rules.UpdateRule(ctx, &localv1.UpdateRuleRequest{
		Id: id, Pattern: "*.temp", Actor: "test",
	})
	if err != nil {
		t.Fatal(err)
	}

	eventually(t, "b has the edit", hasRule(b, id, "RULE_KIND_IGNORE *.temp"))

	_, err = a.Client.Rules.DeleteRule(ctx, &localv1.DeleteRuleRequest{Id: id, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}

	eventually(t, "b drops the rule", func() bool { return len(b.rules()) == 0 })
	eventually(t, "b acknowledges the deletion", func() bool {
		var acked bool

		err := a.Daemon.DB().QueryRowContext(ctx, `
SELECT coalesce(max(ack_seq), 0) >= coalesce((SELECT max(seq) FROM rule), 0) FROM rule_peer`).Scan(&acked)
		if err != nil {
			t.Fatal(err)
		}

		return acked
	})

	if a.storedRows() == 0 {
		t.Fatal("a released the tombstone before b's rows arrived")
	}

	unhold()

	eventually(t, "tombstones are released", func() bool {
		return a.storedRows() == 0 && b.storedRows() == 0
	})

	if rules := a.rules(); len(rules) != 0 {
		t.Errorf("the deleted rule came back on a: %v", rules)
	}

	hist, err := a.Client.Rules.ListRuleHistory(ctx, &localv1.ListRuleHistoryRequest{RuleId: id})
	if err != nil {
		t.Fatal(err)
	}

	for _, c := range hist.GetChanges() {
		if c.GetFromPeer() {
			t.Errorf("a recorded a change from b: %v", c)
		}
	}
}

// TestPromotionReplicates: a project rule promoted to global on one peer
// is promoted on the other, under the same ID, and the history there
// records it as an edit from the peer.
func TestPromotionReplicates(t *testing.T) {
	ctx := t.Context()
	a, b := pair(t)

	id := addRule(t, a, localv1.RuleKind_RULE_KIND_IGNORE, projectScope, "*.bak")

	ruleOn := func(p *peer) *localv1.Rule {
		res, err := p.Client.Rules.ListRules(ctx, &localv1.ListRulesRequest{})
		if err != nil {
			t.Fatal(err)
		}

		for _, r := range res.GetRules() {
			if r.GetId() == id {
				return r
			}
		}

		return nil
	}

	eventually(t, "b has the project rule", func() bool { return ruleOn(b) != nil })

	_, err := a.Client.Rules.PromoteRule(ctx, &localv1.PromoteRuleRequest{
		Id: id[:8], Tier: localv1.RuleTier_RULE_TIER_GLOBAL, Actor: "test",
	})
	if err != nil {
		t.Fatal(err)
	}

	eventually(t, "b has the rule in the global tier", func() bool {
		r := ruleOn(b)

		return r != nil && r.GetTier() == localv1.RuleTier_RULE_TIER_GLOBAL &&
			r.GetFolderId() == "" && r.GetProject() == "" && r.GetPattern() == "*.bak"
	})

	hist, err := b.Client.Rules.ListRuleHistory(ctx, &localv1.ListRuleHistoryRequest{RuleId: id})
	if err != nil {
		t.Fatal(err)
	}

	c := hist.GetChanges()[0]
	if !c.GetFromPeer() || c.GetAction() != localv1.RuleAction_RULE_ACTION_EDIT ||
		c.GetBefore().GetTier() != localv1.RuleTier_RULE_TIER_PROJECT ||
		c.GetAfter().GetTier() != localv1.RuleTier_RULE_TIER_GLOBAL {
		t.Errorf("b's newest change to the rule = %v", c)
	}
}
