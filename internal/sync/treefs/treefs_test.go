package treefs_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/sync/treefs"
)

func open(t *testing.T, path string) *treefs.Dir {
	t.Helper()

	d, err := treefs.Open(path)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = d.Close() })

	return d
}

func write(t *testing.T, path, content string) {
	t.Helper()

	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(path, []byte(content), 0o644)
	if err != nil {
		t.Fatal(err)
	}
}

// A directory is only ever reached through real directories: a symlink
// among the components is refused, wherever it points.
func TestOpenDirRefusesSymlinks(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()

	write(t, filepath.Join(root, "real/sub/file"), "x")
	write(t, filepath.Join(outside, "authorized_keys"), "secret")

	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink("real", filepath.Join(root, "inside")); err != nil {
		t.Fatal(err)
	}

	d := open(t, root)

	sub, err := d.OpenDir("real/sub", false)
	if err != nil {
		t.Fatalf("a real directory: %v", err)
	}

	_ = sub.Close()

	for _, rel := range []string{"escape", "inside", "inside/sub", "real/sub/file"} {
		_, err := d.OpenDir(rel, false)
		if !errors.Is(err, treefs.ErrNotDir) {
			t.Errorf("OpenDir(%q) = %v, want ErrNotDir", rel, err)
		}

		// Creating does not make it through either, and must not
		// create anything on the other side of the link.
		_, err = d.OpenDir(rel+"/new", true)
		if err == nil {
			t.Errorf("OpenDir(%q, create) went through", rel+"/new")
		}
	}

	if _, err := os.Stat(filepath.Join(outside, "new")); err == nil {
		t.Error("a directory was created through a symlink out of the tree")
	}

	_, err = d.OpenDir("missing/dir", false)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing directory = %v", err)
	}

	made, err := d.OpenDir("made/on/demand", true)
	if err != nil {
		t.Fatal(err)
	}

	_ = made.Close()

	// Reading a file through a symlink is refused too.
	if err := os.Symlink(filepath.Join(outside, "authorized_keys"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}

	_, err = d.OpenFile("link")
	if err == nil {
		t.Error("a file was opened through a symlink")
	}
}

// Exchange swaps two entries atomically, whatever their types.
func TestExchangeAndNoReplace(t *testing.T) {
	root := t.TempDir()

	write(t, filepath.Join(root, "a/file"), "new")
	write(t, filepath.Join(root, "b/file"), "old")
	write(t, filepath.Join(root, "b/dir/inner"), "inner")

	a := open(t, filepath.Join(root, "a"))
	b := open(t, filepath.Join(root, "b"))

	before, err := b.Lstat("file")
	if err != nil {
		t.Fatal(err)
	}

	err = treefs.Exchange(a, "file", b, "file")
	if err != nil {
		t.Fatal(err)
	}

	got, _ := os.ReadFile(filepath.Join(root, "b/file"))
	displaced, _ := os.ReadFile(filepath.Join(root, "a/file"))

	if string(got) != "new" || string(displaced) != "old" {
		t.Errorf("after the swap: in place %q, displaced %q", got, displaced)
	}

	// The displaced file is the same inode it was in place.
	after, err := a.Lstat("file")
	if err != nil || after.Inode != before.Inode {
		t.Errorf("displaced inode %d, was %d (%v)", after.Inode, before.Inode, err)
	}

	// A file against a directory.
	err = treefs.Exchange(a, "file", b, "dir")
	if err != nil {
		t.Fatal(err)
	}

	st, err := a.Lstat("file")
	if err != nil || !st.IsDir() {
		t.Errorf("the directory was not swapped out: %+v, %v", st, err)
	}

	err = treefs.Exchange(a, "missing", b, "file")
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("exchange with a missing entry = %v", err)
	}

	err = treefs.RenameNoReplace(a, "file", b, "file")
	if !errors.Is(err, fs.ErrExist) {
		t.Errorf("rename onto an existing entry = %v", err)
	}

	err = treefs.RenameNoReplace(a, "file", b, "fresh")
	if err != nil {
		t.Fatal(err)
	}

	err = b.RemoveAll("fresh")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(root, "b/fresh")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("RemoveAll left the directory: %v", err)
	}

	if err := b.RemoveAll("never-there"); err != nil {
		t.Errorf("RemoveAll of a missing entry = %v", err)
	}

	if err := b.Syncfs(); err != nil {
		t.Errorf("syncfs: %v", err)
	}
}

func TestSymlinkAndMtime(t *testing.T) {
	d := open(t, t.TempDir())

	err := d.Symlink("../some/where", "link")
	if err != nil {
		t.Fatal(err)
	}

	target, err := d.Readlink("link")
	if err != nil || target != "../some/where" {
		t.Errorf("readlink = %q, %v", target, err)
	}

	const mtime = 1_600_000_000_123_456_789

	// The link's own time, not its target's: the target does not exist.
	err = d.SetMtime("link", mtime)
	if err != nil {
		t.Fatal(err)
	}

	st, err := d.Lstat("link")
	if err != nil || st.MtimeNS != mtime || st.Mode&fs.ModeSymlink == 0 {
		t.Errorf("lstat = %+v, %v", st, err)
	}
}
