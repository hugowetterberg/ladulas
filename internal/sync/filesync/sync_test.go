package filesync_test

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
)

// Two peers end up with the same tree: files, empty directories, symlinks
// and the exec bit, with mtimes replicated in full.
func TestPeersConverge(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})

	a.write("proj/README.md", "hello")
	a.write("proj/src/main.go", "package main")
	a.write("proj/src/deep/er/file.txt", "deep")
	a.write("other/notes.txt", "notes")

	must(t, os.MkdirAll(a.path("proj/empty/dir"), 0o755))
	must(t, os.Symlink("src/main.go", a.path("proj/link")))
	must(t, os.Symlink("/nonexistent/outside", a.path("proj/dangling")))
	must(t, os.Chmod(a.path("proj/src/main.go"), 0o755))

	old := time.Date(2020, 3, 4, 5, 6, 7, 123456789, time.UTC)
	must(t, os.Chtimes(a.path("proj/README.md"), old, old))

	b.write("mine/b.txt", "from b")

	pairAll(t, a, b)

	tree := converge(t, a, b)

	for _, want := range []string{
		"proj/README.md", "proj/src/main.go", "proj/src/deep/er/file.txt",
		"other/notes.txt", "proj/empty/dir", "proj/link", "proj/dangling",
		"mine/b.txt",
	} {
		if _, ok := tree[want]; !ok {
			t.Errorf("%s is missing from the converged tree", want)
		}
	}

	if got := b.read("proj/README.md"); got != "hello" {
		t.Errorf("README on b = %q", got)
	}

	info, err := os.Stat(b.path("proj/README.md"))
	must(t, err)

	if !info.ModTime().Equal(old) {
		t.Errorf("mtime on b = %v, want %v", info.ModTime(), old)
	}

	info, err = os.Stat(b.path("proj/src/main.go"))
	must(t, err)

	if info.Mode().Perm()&0o111 == 0 {
		t.Errorf("exec bit was not replicated: %v", info.Mode())
	}

	target, err := os.Readlink(b.path("proj/dangling"))
	must(t, err)

	if target != "/nonexistent/outside" {
		t.Errorf("symlink target on b = %q", target)
	}

	// Changes flow both ways, and a second round finds nothing to do.
	b.write("proj/README.md", "hello from b")
	a.write("proj/src/new.go", "package main // new")
	must(t, os.Chmod(a.path("proj/src/main.go"), 0o644))

	converge(t, a, b)

	if got := a.read("proj/README.md"); got != "hello from b" {
		t.Errorf("README on a = %q", got)
	}

	info, err = os.Stat(b.path("proj/src/main.go"))
	must(t, err)

	if info.Mode().Perm()&0o111 != 0 {
		t.Errorf("exec bit was not cleared on b: %v", info.Mode())
	}

	if c, _ := a.Daemon.Sync().Conflicts(t.Context(), true); len(c) != 0 {
		t.Errorf("conflicts on a: %+v", c)
	}

	if c, _ := b.Daemon.Sync().Conflicts(t.Context(), true); len(c) != 0 {
		t.Errorf("conflicts on b: %+v", c)
	}

	if left := b.stateFiles("tmp"); len(left) != 0 {
		t.Errorf("temporary files left on b: %v", left)
	}
}

// What a peer overwrites or deletes goes to the trash, from where it can
// be restored.
func TestTrash(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})

	a.write("proj/keep.txt", "v1")
	a.write("proj/gone.txt", "to be deleted")
	a.write("proj/dir/inner.txt", "inner")

	pairAll(t, a, b)
	converge(t, a, b)

	a.write("proj/keep.txt", "v2 is longer")
	a.remove("proj/gone.txt")
	a.remove("proj/dir")

	converge(t, a, b)

	if b.exists("proj/gone.txt") || b.exists("proj/dir") {
		t.Fatal("deletions did not reach b")
	}

	items, err := b.Daemon.Sync().Trash(t.Context())
	must(t, err)

	byPath := make(map[string]filesync.TrashItem)
	for _, it := range items {
		byPath[it.Path] = it
	}

	for path, reason := range map[string]string{
		"keep.txt": "overwritten", "gone.txt": "deleted", "dir/inner.txt": "deleted",
	} {
		it, ok := byPath[path]
		if !ok {
			t.Errorf("%s is not in b's trash: %+v", path, items)

			continue
		}

		if it.Reason != reason || it.Peer != a.ID() || it.Project != "proj" {
			t.Errorf("trash item for %s = %+v", path, it)
		}
	}

	if c, _ := b.Daemon.Sync().Conflicts(t.Context(), true); len(c) != 0 {
		t.Errorf("an overwrite of a known version was recorded as a conflict: %+v", c)
	}

	// The trash is in .ladulas-sync, mode 0700, and nothing of it is synced.
	info, err := os.Stat(b.path(".ladulas-sync"))
	must(t, err)

	if info.Mode().Perm() != 0o700 {
		t.Errorf(".ladulas-sync mode = %v", info.Mode().Perm())
	}

	if items, _ := a.Daemon.Sync().Trash(t.Context()); len(items) != 0 {
		t.Errorf("a's own changes put something in a's trash: %+v", items)
	}

	// Restoring puts the old version back, as a local change that syncs.
	must(t, b.Daemon.Sync().RestoreTrash(t.Context(), byPath["gone.txt"].ID))

	converge(t, a, b)

	if got := a.read("proj/gone.txt"); got != "to be deleted" {
		t.Errorf("restored file on a = %q", got)
	}

	// Expiry removes items and their files.
	must(t, b.Daemon.Sync().PurgeTrash(t.Context(), time.Now().Add(time.Hour)))

	if items, _ := b.Daemon.Sync().Trash(t.Context()); len(items) != 0 {
		t.Errorf("trash after purge: %+v", items)
	}

	if left := b.stateFiles("trash"); len(left) != 0 {
		t.Errorf("trash files after purge: %v", left)
	}
}

func must(tb testing.TB, err error) {
	tb.Helper()

	if err != nil {
		tb.Fatal(err)
	}
}

func manyFiles(p *peer, project string, n, size int) {
	p.t.Helper()

	buf := make([]byte, size)

	for i := range n {
		for j := range buf {
			buf[j] = byte(i*31 + j*7)
		}

		p.write(fmt.Sprintf("%s/d%02d/f%05d.txt", project, i%50, i), string(buf))
	}
}
