package githold

import (
	"os"
	"path/filepath"
	"testing"
)

// An approved hold lands in the tree it names and nowhere else: a directory
// of the project that the agent machine replaced with a symlink, by an
// update that was not held, is not followed. And a .git/hooks that the
// approved update turns into a symlink replaces the directory that was
// there.
func TestApplyFollowsNoSymlink(t *testing.T) {
	folder := t.TempDir()
	outside := t.TempDir()

	must(t, os.MkdirAll(filepath.Join(folder, "proj", ".git", "hooks"), 0o755))
	must(t, os.WriteFile(filepath.Join(folder, "proj", ".git", "hooks", "pre-commit.sample"),
		[]byte("#!/bin/sh\n"), 0o755))
	must(t, os.Symlink(outside, filepath.Join(folder, "proj", "sub")))

	m := New(Options{})

	escaped := Hold{
		FolderPath: folder, Project: "proj", Path: "sub/.git/config",
		Kind: "file", Content: []byte("[core]\n"),
	}

	if err := m.apply(escaped); err == nil {
		t.Error("a hold below a symlinked directory was applied")
	}

	if _, err := os.Lstat(filepath.Join(outside, ".git")); !os.IsNotExist(err) {
		t.Errorf("the hold was written outside the tree: %v", err)
	}

	l, err := escaped.readLocal()
	if err == nil && l.exists {
		t.Errorf("read through a symlinked directory: %+v", l)
	}

	hooks := Hold{
		FolderPath: folder, Project: "proj", Path: ".git/hooks",
		Kind: "symlink", Content: []byte("../tools/hooks"),
	}

	must(t, m.apply(hooks))

	target, err := os.Readlink(filepath.Join(folder, "proj", ".git", "hooks"))
	must(t, err)

	if target != "../tools/hooks" {
		t.Errorf("hooks link %q", target)
	}

	hook := Hold{
		FolderPath: folder, Project: "proj", Path: ".git/config",
		Kind: "file", Exec: false, Content: []byte("[core]\n\tbare = false\n"),
	}

	must(t, m.apply(hook))

	l, err = hook.readLocal()
	must(t, err)

	if !hook.inPlace(l) {
		t.Errorf("config not in place: %+v", l)
	}
}

func must(t *testing.T, err error) {
	t.Helper()

	if err != nil {
		t.Fatal(err)
	}
}
