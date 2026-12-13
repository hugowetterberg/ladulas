package filesync_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	"github.com/hugowetterberg/ladulas/internal/sync/rules"
)

// startSeeder starts a daemon on a tree that already exists, with extra
// daemon options.
func startSeeder(tb testing.TB, name, root string, extra ...daemontest.Option) *peer {
	tb.Helper()

	err := os.MkdirAll(root, 0o755)
	if err != nil {
		tb.Fatal(err)
	}

	p := peer{t: tb, name: name, root: root, sync: firstSyncOptions, extra: extra}
	p.start(daemontest.NewConfig(tb))

	return &p
}

// seedEnded waits until b's folder is no longer seeding.
func seedEnded(tb testing.TB, b *peer) {
	tb.Helper()

	eventually(tb, "the seed to end", func() bool {
		_, seeding, err := b.Daemon.Sync().Seed(tb.Context(), folderID)

		return err == nil && !seeding
	})
}

// A machine that joins a folder with "our copy wins" takes the peer's
// version of every file the two have with different content, however much
// newer its own copy is, and keeps its own as a conflict loser. Files only
// it has are kept and, once the seed has ended, sent to the peer.
func TestSeedOurCopyWins(t *testing.T) {
	base := t.TempDir()
	rootA, rootB := filepath.Join(base, "a"), filepath.Join(base, "b")

	buildTree(t, rootA, map[string]treeFile{
		"p1/same.txt":    {content: "same\n"},
		"p1/differs.txt": {content: "a's version\n"},
		"p1/only-a.txt":  {content: "only on a\n"},
	})
	buildTree(t, rootB, map[string]treeFile{
		"p1/same.txt": {content: "same\n"},
		// Much newer: it would win an ordinary conflict.
		"p1/differs.txt": {content: "b's stale version\n", mtime: 24 * time.Hour},
		"p1/only-b.txt":  {content: "only on b\n"},
		"p9/b-project/x": {content: "a project only b has\n"},
	})

	a := startSeeder(t, "a", rootA)
	b := startSeeder(t, "b", rootB)

	err := b.Daemon.Sync().StartSeed(t.Context(), folderID, a.ID(), false)
	if err != nil {
		t.Fatal(err)
	}

	pairAll(t, a, b)
	seedEnded(t, b)

	converge(t, a, b)

	if got := b.read("p1/differs.txt"); got != "a's version\n" {
		t.Errorf("differs.txt is %q on both, want a's version", got)
	}

	if !a.exists("p1/only-b.txt") || !a.exists("p9/b-project/x") {
		t.Error("what only b had did not reach a after the seed")
	}

	conflicts, err := b.Daemon.Sync().Conflicts(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}

	if len(conflicts) != 1 || conflicts[0].Reason != filesync.ConflictSeed ||
		conflicts[0].Path != "differs.txt" || !conflicts[0].Stored || conflicts[0].Resolved {
		t.Fatalf("b's conflicts: %+v, want one open seed conflict for differs.txt with its loser kept", conflicts)
	}

	// A seed conflict is an ordinary one: its loser can be picked back.
	_, err = b.Daemon.Sync().ResolveConflict(t.Context(), conflicts[0].ID, filesync.RestoreLoser)
	if err != nil {
		t.Fatal(err)
	}

	eventually(t, "the restored loser to reach a", func() bool {
		return a.exists("p1/differs.txt") && a.read("p1/differs.txt") == "b's stale version\n"
	})

	a.mustHaveNoConflicts(t)
}

// With mirror, the files no peer has go to the joining machine's trash when
// the seed ends, but nothing the peer may have without announcing it: an
// ignored path, a large file held back, git's own files, or a project the
// peer does not have.
func TestSeedMirror(t *testing.T) {
	const limit = 64 << 10

	base := t.TempDir()
	rootA, rootB := filepath.Join(base, "a"), filepath.Join(base, "b")

	big := strings.Repeat("large file on a\n", 2*limit/16)

	buildTree(t, rootA, map[string]treeFile{
		"p1/kept.txt": {content: "on both\n"},
		"p1/big.bin":  {content: big},
	})
	buildTree(t, rootB, map[string]treeFile{
		"p1/kept.txt":          {content: "on both\n"},
		"p1/stale.txt":         {content: "deleted on a long ago\n"},
		"p1/stale-dir/old.txt": {content: "so was this\n"},
		// a holds its big.bin back, and says so; b's is small.
		"p1/big.bin": {content: "b's small copy\n"},
		// Ignored by a rule b has only from a.
		"p1/build/out.log": {content: "a build log\n"},
		// git's own files are git sync's.
		"p1/.git/objects/ab/cdef": {content: "object\n"},
		// a has no such project.
		"p2/x.txt": {content: "a project only b has\n"},
	})

	a := startSeeder(t, "a", rootA, daemontest.WithLargeFileLimit(limit))
	b := startSeeder(t, "b", rootB, daemontest.WithLargeFileLimit(limit))

	_, err := a.Daemon.Rules().Add(t.Context(), rules.Ignore, rules.Global(), "*.log")
	if err != nil {
		t.Fatal(err)
	}

	err = b.Daemon.Sync().StartSeed(t.Context(), folderID, a.ID(), true)
	if err != nil {
		t.Fatal(err)
	}

	pairAll(t, a, b)
	seedEnded(t, b)

	for _, rel := range []string{"p1/stale.txt", "p1/stale-dir/old.txt", "p1/stale-dir"} {
		if b.exists(rel) {
			t.Errorf("b still has %s, which no peer had", rel)
		}
	}

	for _, rel := range []string{"p1/kept.txt", "p1/big.bin", "p1/build/out.log", "p1/.git/objects/ab/cdef", "p2/x.txt"} {
		if !b.exists(rel) {
			t.Errorf("the mirror pass removed b's %s", rel)
		}
	}

	if got := b.read("p1/big.bin"); got != "b's small copy\n" {
		t.Errorf("b's big.bin is %q, want its own copy", got)
	}

	trash, err := b.Daemon.Sync().Trash(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	trashed := map[string]bool{}

	for _, item := range trash {
		trashed[item.Path] = true
	}

	if !trashed["stale.txt"] || !trashed["stale-dir/old.txt"] {
		t.Errorf("b's trash holds %v, want stale.txt and stale-dir/old.txt", trashed)
	}

	// The project a did not have is synced as any other once the seed is
	// over, and nothing b trashed reaches a.
	eventually(t, "b's own project to reach a", func() bool {
		return a.exists("p2/x.txt")
	})

	if a.exists("p1/stale.txt") {
		t.Error("a received a file b's mirror pass removed")
	}
}

// A seed ended by hand ends at once, without the mirror pass, and the
// folder syncs as any other from then on.
func TestSeedEndedByHand(t *testing.T) {
	base := t.TempDir()
	rootB := filepath.Join(base, "b")

	buildTree(t, rootB, map[string]treeFile{"p1/only-b.txt": {content: "only on b\n"}})

	a := startPeer(t, "a", firstSyncOptions)
	b := startSeeder(t, "b", rootB)

	// a is never paired: the seed waits for it until it is ended.
	err := b.Daemon.Sync().StartSeed(t.Context(), folderID, a.ID(), true)
	if err != nil {
		t.Fatal(err)
	}

	info, seeding, err := b.Daemon.Sync().Seed(t.Context(), folderID)
	if err != nil || !seeding || info.From != a.ID() || !info.Mirror {
		t.Fatalf("seed: %+v %v %v", info, seeding, err)
	}

	err = b.Daemon.Sync().EndSeed(t.Context(), folderID)
	if err != nil {
		t.Fatal(err)
	}

	seedEnded(t, b)

	pairAll(t, a, b)
	converge(t, a, b)

	if !b.exists("p1/only-b.txt") || !a.exists("p1/only-b.txt") {
		t.Error("only-b.txt should be on both machines after a seed ended by hand")
	}
}

func (p *peer) mustHaveNoConflicts(tb testing.TB) {
	tb.Helper()

	conflicts, err := p.Daemon.Sync().Conflicts(tb.Context(), false)
	if err != nil {
		tb.Fatal(err)
	}

	if len(conflicts) != 0 {
		tb.Errorf("%s has open conflicts: %+v", p.name, conflicts)
	}
}
