package filesync_test

import (
	"bytes"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
)

// firstSyncBase is the mtime the trees of the first-sync tests are built
// with, as Syncthing would have left them: equal on both machines.
var firstSyncBase = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

// treeFile is a file of a tree built before ladulas-sync ever ran on it.
type treeFile struct {
	content string
	exec    bool
	// mtime is relative to firstSyncBase.
	mtime time.Duration
}

// buildTree writes files below root, with their mtimes.
func buildTree(tb testing.TB, root string, files map[string]treeFile) {
	tb.Helper()

	for rel, f := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))

		err := os.MkdirAll(filepath.Dir(p), 0o755)
		if err != nil {
			tb.Fatal(err)
		}

		mode := os.FileMode(0o644)
		if f.exec {
			mode = 0o755
		}

		err = os.WriteFile(p, []byte(f.content), mode)
		if err != nil {
			tb.Fatal(err)
		}

		at := firstSyncBase.Add(f.mtime)

		err = os.Chtimes(p, at, at)
		if err != nil {
			tb.Fatal(err)
		}
	}
}

// commonTree is what both machines have: many small files, an executable,
// a file large enough to be chunked, an empty directory and a symlink.
func commonTree(tb testing.TB, root string) {
	tb.Helper()

	files := make(map[string]treeFile)

	for i := range 180 {
		files[fmt.Sprintf("p%d/src/pkg%d/file%03d.txt", i%2+1, i%6, i)] = treeFile{
			content: fmt.Sprintf("file %d\n", i),
		}
	}

	files["p1/run.sh"] = treeFile{content: "#!/bin/sh\necho hi\n", exec: true}

	large := make([]byte, 300<<10)
	rnd := rand.New(rand.NewPCG(1, 2))

	for i := range large {
		large[i] = byte(rnd.Uint32())
	}

	files["p2/data/large.bin"] = treeFile{content: string(large)}

	buildTree(tb, root, files)

	err := os.MkdirAll(filepath.Join(root, "p1", "empty"), 0o755)
	if err != nil {
		tb.Fatal(err)
	}

	err = os.Symlink("src/pkg0", filepath.Join(root, "p1", "link"))
	if err != nil {
		tb.Fatal(err)
	}
}

// syncthingLeftover reports whether a path is something Syncthing left
// behind, which ladulas-sync neither syncs nor deletes.
func syncthingLeftover(rel string) bool {
	for part := range strings.SplitSeq(rel, "/") {
		switch {
		case part == ".stfolder", part == ".stversions", part == ".stignore",
			strings.Contains(part, ".sync-conflict-"),
			strings.HasPrefix(part, ".syncthing."), strings.HasPrefix(part, "~syncthing~"):
			return true
		}
	}

	return false
}

// firstSyncOptions chunk files from 256 KiB, so that the common tree has
// a chunked file.
var firstSyncOptions = filesync.Options{
	SmallFileLimit: 256 << 10,
	Chunking:       filesync.ChunkParams{Min: 4 << 10, Avg: 16 << 10, Max: 64 << 10},
}

// Two trees that existed before they were paired merge by hash: what is
// identical is in sync without a transfer, a file that differs is an
// ordinary conflict, a file on one side only is created on the other, a
// file deleted on one side before pairing comes back, and Syncthing's
// leftovers stay where they are.
//
// b scans slowly, so that a's index reaches it long before b's first scan
// is done: b must not take a's files until its own are indexed, or it
// would fetch identical content and keep its own as caught local edits.
func TestFirstSyncMergesByHash(t *testing.T) {
	base := t.TempDir()
	rootA, rootB := filepath.Join(base, "a"), filepath.Join(base, "b")

	commonTree(t, rootA)
	commonTree(t, rootB)

	// a's edit is newer, so a's version wins.
	buildTree(t, rootA, map[string]treeFile{
		"p1/differs.txt": {content: "a's version\n", mtime: time.Hour},
		"p1/only-a.txt":  {content: "only on a\n"},
		// Deleted on b while Syncthing was stopped.
		"p2/deleted-on-b.txt": {content: "deleted on b\n"},
		"p3/new-project.txt":  {content: "a project only a has\n"},
		// Identical content, touched on a.
		"p1/touched.txt": {content: "touched\n", mtime: 2 * time.Hour},
	})
	buildTree(t, rootB, map[string]treeFile{
		"p1/differs.txt": {content: "b's version\n"},
		"p2/only-b.txt":  {content: "only on b\n"},
		"p1/touched.txt": {content: "touched\n"},
		// Syncthing's leftovers, only on b.
		"p1/notes.sync-conflict-20261101-120000-ABCDEFG.md": {content: "old conflict\n"},
		"p1/.stignore":                         {content: "*.log\n"},
		"p1/.syncthing.differs.txt.tmp":        {content: "partial\n"},
		"p2/sub/~syncthing~x.tmp":              {content: "partial\n"},
		"p2/.stversions/old~20261101-1200.txt": {content: "old\n"},
		".stversions/p1/x~20261101-1200.txt":   {content: "old\n"},
		".stfolder/marker":                     {content: ""},
	})

	a := startPeerAt(t, "a", rootA, firstSyncOptions)
	b := startPeerAt(t, "b", rootB, firstSyncOptions, scanner.WithFirstScanFileRate(150))

	ready, err := b.Daemon.Sync().FolderReady(t.Context(), folderID)
	if err != nil {
		t.Fatal(err)
	}

	if ready {
		t.Error("b's folder is ready to sync before its first scan")
	}

	pairAll(t, a, b)

	convergeExcept(t, func(rel string) bool {
		return syncthingLeftover(rel) || rel == "p1/touched.txt"
	}, a, b)

	// Only what differs was transferred.
	sa, sb := a.Daemon.Sync().Stats(), b.Daemon.Sync().Stats()

	if n := sa.FilesReceived.Load(); n != 1 {
		t.Errorf("a received %d files, want 1 (only-b.txt)", n)
	}

	if n, want := sa.BytesReceived.Load(), int64(len("only on b\n")); n != want {
		t.Errorf("a received %d bytes, want %d", n, want)
	}

	if n := sb.FilesReceived.Load(); n != 4 {
		t.Errorf("b received %d files, want 4 (differs, only-a, deleted-on-b, new-project)", n)
	}

	want := int64(len("a's version\n") + len("only on a\n") + len("deleted on b\n") +
		len("a project only a has\n"))
	if n := sb.BytesReceived.Load(); n != want {
		t.Errorf("b received %d bytes, want %d", n, want)
	}

	if b.read("p2/deleted-on-b.txt") != "deleted on b\n" {
		t.Error("a file deleted on b before pairing did not come back")
	}

	// Identical content is in sync, whatever the mtimes say.
	if a.read("p1/touched.txt") != "touched\n" || b.read("p1/touched.txt") != "touched\n" {
		t.Error("an identical file changed")
	}

	// The file that differs is an ordinary conflict, decided by mtime,
	// and b keeps its own version as the loser.
	conflicts, err := b.Daemon.Sync().Conflicts(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}

	if len(conflicts) != 1 {
		t.Fatalf("b has %d open conflicts, want 1: %+v", len(conflicts), conflicts)
	}

	c := conflicts[0]
	if c.Path != "differs.txt" || c.Reason != filesync.ConflictEdit ||
		c.LoserPeer != b.ID() || c.WinnerPeer != a.ID() {
		t.Errorf("conflict = %+v", c)
	}

	loser, err := b.Daemon.Sync().ConflictLoser(t.Context(), c.ID)
	if err != nil {
		t.Fatal(err)
	}

	data, err := io.ReadAll(loser)
	_ = loser.Close()

	if err != nil || !bytes.Equal(data, []byte("b's version\n")) {
		t.Errorf("the loser holds %q (%v), want b's version", data, err)
	}

	if b.read("p1/differs.txt") != "a's version\n" {
		t.Errorf("differs.txt on b = %q, want a's version", b.read("p1/differs.txt"))
	}

	conflicts, err = a.Daemon.Sync().Conflicts(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}

	if len(conflicts) != 0 {
		t.Errorf("a has open conflicts: %+v", conflicts)
	}

	// Syncthing's leftovers are neither sent nor removed.
	for rel := range b.tree() {
		if syncthingLeftover(rel) && a.exists(rel) {
			t.Errorf("Syncthing's leftover %s reached a", rel)
		}
	}

	if !b.exists("p1/.stignore") || !b.exists(".stversions/p1/x~20261101-1200.txt") {
		t.Error("Syncthing's leftovers were removed")
	}
}

// A machine that comes back with a new state directory and a new identity,
// as after losing everything but its tree, pairs again as at a first sync:
// nothing is transferred for what is identical.
func TestFirstSyncWithNewIdentity(t *testing.T) {
	a := startPeer(t, "a", firstSyncOptions)
	b := startPeer(t, "b", firstSyncOptions)

	commonTree(t, a.root)

	pairAll(t, a, b)
	converge(t, a, b)

	received := b.Daemon.Sync().Stats().FilesReceived.Load()

	// b starts over on a fresh state directory, with its tree in place,
	// as after losing its database.
	b.stop()

	fresh := startPeerAt(t, "b2", b.root, firstSyncOptions)

	pairAll(t, a, fresh)
	converge(t, a, fresh)

	if n := fresh.Daemon.Sync().Stats().FilesReceived.Load(); n != 0 {
		t.Errorf("b received %d files again after losing its state (%d the first time)", n, received)
	}

	if n := a.Daemon.Sync().Stats().FilesReceived.Load(); n != 0 {
		t.Errorf("a received %d files", n)
	}

	conflicts, err := fresh.Daemon.Sync().Conflicts(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}

	if len(conflicts) != 0 {
		t.Errorf("identical trees made conflicts: %+v", conflicts)
	}
}

// A parent folder registered while the streams are open is synced once
// its first scan is done: the streams are reopened with a hello that
// lists it.
func TestFolderRegisteredWhileConnected(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})

	pairAll(t, a, b)
	a.write("p/one.txt", "one")
	converge(t, a, b)

	rootA, rootB := filepath.Join(t.TempDir(), "second-a"), filepath.Join(t.TempDir(), "second-b")
	buildTree(t, rootA, map[string]treeFile{"q/same.txt": {content: "same"}, "q/a.txt": {content: "a"}})
	buildTree(t, rootB, map[string]treeFile{"q/same.txt": {content: "same"}, "q/b.txt": {content: "b"}})

	for _, r := range []struct {
		p    *peer
		root string
	}{{a, rootA}, {b, rootB}} {
		err := scanner.PrepareFolder(r.root)
		if err != nil {
			t.Fatal(err)
		}

		_, err = r.p.Daemon.Index().AddFolder(t.Context(), "second", r.root)
		if err != nil {
			t.Fatal(err)
		}

		r.p.Daemon.Sync().Wake()
	}

	read := func(root, rel string) string {
		data, _ := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))

		return string(data)
	}

	eventually(t, "the second folder to sync", func() bool {
		return read(rootB, "q/a.txt") == "a" && read(rootA, "q/b.txt") == "b"
	})

	for _, p := range []*peer{a, b} {
		ready, err := p.Daemon.Sync().FolderReady(t.Context(), "second")
		if err != nil || !ready {
			t.Errorf("%s: the second folder is not ready (%v)", p.name, err)
		}
	}

	if n := a.Daemon.Sync().Stats().FilesReceived.Load(); n != 1 {
		t.Errorf("a received %d files, want 1", n)
	}
}
