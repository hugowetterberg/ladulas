package filesync_test

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
)

func setMtime(tb testing.TB, path string, at time.Time) {
	tb.Helper()

	must(tb, os.Chtimes(path, at, at))
}

// workingTreeIsClean fails if a conflict left anything in the tree
// besides the files the test put there.
func workingTreeIsClean(tb testing.TB, tree map[string]string, want ...string) {
	tb.Helper()

	if len(tree) != len(want) {
		tb.Errorf("tree = %v, want exactly %v", tree, want)
	}

	for _, w := range want {
		if _, ok := tree[w]; !ok {
			tb.Errorf("%s is missing from the tree", w)
		}
	}
}

// Two machines edit the same file concurrently: the newer mtime stays in
// place on both, and the loser is kept in .ladulas-sync/conflicts on the machine
// that had it, not next to the file.
func TestConflictNewerMtimeWins(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})

	a.write("proj/doc.txt", "base")

	pairAll(t, a, b)
	converge(t, a, b)

	base := time.Now().Add(-time.Hour).Truncate(time.Second)

	diverge(a, b, func() {
		a.write("proj/doc.txt", "edit on a, the older one")
		setMtime(t, a.path("proj/doc.txt"), base)
	}, func() {
		b.write("proj/doc.txt", "edit on b, the newer one")
		setMtime(t, b.path("proj/doc.txt"), base.Add(time.Nanosecond))
	})

	tree := converge(t, a, b)

	workingTreeIsClean(t, tree, "proj", "proj/doc.txt")

	for _, p := range []*peer{a, b} {
		if got := p.read("proj/doc.txt"); got != "edit on b, the newer one" {
			t.Errorf("%s has %q", p.Name, got)
		}
	}

	// One nanosecond decided it: mtime is replicated with full precision.
	conflicts, err := a.Daemon.Sync().Conflicts(t.Context(), false)
	must(t, err)

	if len(conflicts) != 1 {
		t.Fatalf("conflicts on a = %+v", conflicts)
	}

	c := conflicts[0]
	if c.Path != "doc.txt" || c.Project != "proj" || c.Reason != filesync.ConflictEdit ||
		!c.Stored || c.LoserPeer != a.ID() || c.WinnerPeer != b.ID() {
		t.Errorf("conflict on a = %+v", c)
	}

	if files := a.stateFiles("conflicts"); len(files) != 1 || files[0] != c.ID {
		t.Errorf("conflicts directory on a = %v", files)
	}

	loser, err := a.Daemon.Sync().ConflictLoser(t.Context(), c.ID)
	must(t, err)

	data, err := io.ReadAll(loser)
	must(t, err)
	must(t, loser.Close())

	if string(data) != "edit on a, the older one" {
		t.Errorf("kept loser = %q", data)
	}

	// The winner's machine has nothing to keep.
	if c, _ := b.Daemon.Sync().Conflicts(t.Context(), true); len(c) != 0 {
		t.Errorf("conflicts on b = %+v", c)
	}

	// Writing the loser next to the file, for a manual merge, syncs like
	// any other new file.
	written, err := a.Daemon.Sync().ResolveConflict(t.Context(), c.ID, filesync.KeepBoth)
	must(t, err)

	if !strings.HasPrefix(written, "doc.conflict-") || !strings.HasSuffix(written, ".txt") {
		t.Errorf("loser written to %q", written)
	}

	converge(t, a, b)

	if got := b.read("proj/" + written); got != "edit on a, the older one" {
		t.Errorf("loser on b = %q", got)
	}

	if c, _ := a.Daemon.Sync().Conflicts(t.Context(), false); len(c) != 0 {
		t.Errorf("unresolved conflicts after resolving = %+v", c)
	}
}

// Equal mtimes are broken by peer ID, the same way on both machines.
func TestConflictTieBrokenByPeerID(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})

	a.write("proj/doc.txt", "base")

	pairAll(t, a, b)
	converge(t, a, b)

	at := time.Now().Add(-time.Hour).Truncate(time.Second)

	diverge(a, b, func() {
		a.write("proj/doc.txt", "from a")
		setMtime(t, a.path("proj/doc.txt"), at)
	}, func() {
		b.write("proj/doc.txt", "from b")
		setMtime(t, b.path("proj/doc.txt"), at)
	})

	converge(t, a, b)

	winner, loser := a, b
	if b.ID() > a.ID() {
		winner, loser = b, a
	}

	want := "from " + winner.Name

	if got := a.read("proj/doc.txt"); got != want {
		t.Errorf("a has %q, want %q", got, want)
	}

	if got := b.read("proj/doc.txt"); got != want {
		t.Errorf("b has %q, want %q", got, want)
	}

	conflicts, err := loser.Daemon.Sync().Conflicts(t.Context(), false)
	must(t, err)

	if len(conflicts) != 1 || conflicts[0].WinnerPeer != winner.ID() {
		t.Fatalf("conflicts on the loser = %+v", conflicts)
	}

	// Restoring the loser swaps it into place; the previous winner goes
	// to the trash, and the restored version wins everywhere.
	_, err = loser.Daemon.Sync().ResolveConflict(t.Context(), conflicts[0].ID, filesync.RestoreLoser)
	must(t, err)

	converge(t, a, b)

	want = "from " + loser.Name

	if got := winner.read("proj/doc.txt"); got != want {
		t.Errorf("after restoring the loser, %s has %q", winner.Name, got)
	}
}

// A concurrent edit beats a delete: the file survives on both machines,
// and the delete is listed as a resolved conflict.
func TestConflictEditBeatsDelete(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})

	a.write("proj/doc.txt", "base")
	a.write("proj/other.txt", "other")

	pairAll(t, a, b)
	converge(t, a, b)

	diverge(a, b, func() {
		a.remove("proj/doc.txt")
	}, func() {
		b.write("proj/doc.txt", "edited on b")
	})

	tree := converge(t, a, b)

	workingTreeIsClean(t, tree, "proj", "proj/doc.txt", "proj/other.txt")

	if got := a.read("proj/doc.txt"); got != "edited on b" {
		t.Errorf("a has %q", got)
	}

	// The delete is listed as a resolved conflict: there is nothing to
	// keep of it. Which machine lists it depends on which of them sees
	// the other's version first; at least one does.
	var all []filesync.Conflict

	for _, p := range []*peer{a, b} {
		list, err := p.Daemon.Sync().Conflicts(t.Context(), true)
		must(t, err)

		all = append(all, list...)

		open, err := p.Daemon.Sync().Conflicts(t.Context(), false)
		must(t, err)

		if len(open) != 0 {
			t.Errorf("unresolved conflicts on %s = %+v", p.Name, open)
		}
	}

	if len(all) == 0 {
		t.Fatal("the delete that lost is not listed on either machine")
	}

	for _, c := range all {
		if !c.Resolved || c.Reason != filesync.ConflictEditDelete || c.Stored ||
			c.LoserPeer != a.ID() || c.WinnerPeer != b.ID() || c.Path != "doc.txt" {
			t.Errorf("conflict = %+v", c)
		}
	}
}

// A directory on one machine meets a file on another at the same path:
// the directory wins, and the file becomes a conflict loser.
func TestConflictDirectoryBeatsFile(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})

	a.write("proj/readme", "hi")

	pairAll(t, a, b)
	converge(t, a, b)

	diverge(a, b, func() {
		a.write("proj/thing/inside.txt", "a made a directory")
	}, func() {
		b.write("proj/thing", "b made a file")
	})

	tree := converge(t, a, b)

	workingTreeIsClean(t, tree, "proj", "proj/readme", "proj/thing", "proj/thing/inside.txt")

	if tree["proj/thing"] != "dir" {
		t.Errorf("proj/thing = %q, want a directory", tree["proj/thing"])
	}

	conflicts, err := b.Daemon.Sync().Conflicts(t.Context(), false)
	must(t, err)

	if len(conflicts) != 1 || conflicts[0].Reason != filesync.ConflictDirFile ||
		!conflicts[0].Stored || conflicts[0].Path != "thing" {
		t.Fatalf("conflicts on b = %+v", conflicts)
	}

	// Keeping the current version moves the loser to the trash.
	_, err = b.Daemon.Sync().ResolveConflict(t.Context(), conflicts[0].ID, filesync.KeepCurrent)
	must(t, err)

	if files := b.stateFiles("conflicts"); len(files) != 0 {
		t.Errorf("conflicts directory after resolving = %v", files)
	}

	items, err := b.Daemon.Sync().Trash(t.Context())
	must(t, err)

	if len(items) != 1 || items[0].Reason != "conflict-resolved" {
		t.Errorf("trash on b = %+v", items)
	}
}

// A peer's version arrives for a file that was edited locally since the
// last scan. The swap catches the edit intact, and keeps it as a conflict
// loser instead of sending it to the trash as an old version.
func TestUnscannedLocalEditIsKept(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})

	a.write("proj/doc.txt", "base")

	pairAll(t, a, b)
	converge(t, a, b)

	// b's scanner never sees this edit before a's version arrives.
	b.write("proj/doc.txt", "edited on b, not scanned")
	a.write("proj/doc.txt", "edited on a")
	a.scan()

	eventually(t, "a's version on b", func() bool {
		return b.read("proj/doc.txt") == "edited on a"
	})

	var conflicts []filesync.Conflict

	eventually(t, "the conflict record", func() bool {
		conflicts, _ = b.Daemon.Sync().Conflicts(t.Context(), false)

		return len(conflicts) == 1
	})

	if conflicts[0].Reason != filesync.ConflictLocalEdit || !conflicts[0].Stored {
		t.Fatalf("conflict on b = %+v", conflicts[0])
	}

	data, err := os.ReadFile(b.path(".ladulas-sync/conflicts/" + conflicts[0].ID))
	must(t, err)

	if string(data) != "edited on b, not scanned" {
		t.Errorf("kept edit = %q", data)
	}

	if items, _ := b.Daemon.Sync().Trash(t.Context()); len(items) != 0 {
		t.Errorf("the local edit went to the trash: %+v", items)
	}
}

// A peer deletes a file that was edited locally since the last scan: the
// edit beats the delete, and comes back to the peer.
func TestUnscannedLocalEditBeatsDelete(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})

	a.write("proj/doc.txt", "base")

	pairAll(t, a, b)
	converge(t, a, b)

	b.write("proj/doc.txt", "edited on b, not scanned")
	a.remove("proj/doc.txt")

	converge(t, a, b)

	if got := a.read("proj/doc.txt"); got != "edited on b, not scanned" {
		t.Errorf("a has %q", got)
	}
}
