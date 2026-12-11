package gitsync_test

import (
	"os"
	"os/exec"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/sync/gitsync"
)

// A repository that exists on both machines before they are paired, as a
// tree Syncthing kept identical does, is merged without a transfer: git
// sync finds every object on both sides, and file sync every file. Only a
// branch one machine has on its own travels, as one pack.
func TestFirstSyncOfAnExistingRepository(t *testing.T) {
	a := startPeer(t, "a", gitsync.Options{})
	b := startPeer(t, "b", gitsync.Options{})

	a.initRepo()
	a.commit("src/main.go", "package main\n", "second", 1)
	a.run("branch", "topic")
	a.commit("src/util.go", "package main\n", "third", 2)

	// b's copy of the tree, made before ladulas-sync ran: everything, the
	// index and reflogs included.
	err := os.RemoveAll(b.path(""))
	if err != nil {
		t.Fatal(err)
	}

	out, err := exec.Command("cp", "-a", a.path(""), b.path("")).CombinedOutput()
	if err != nil {
		t.Fatalf("copy the repository: %v\n%s", err, out)
	}

	// A branch only b has, with the working tree back on main.
	b.run("checkout", "-q", "-b", "only-b")
	b.commit("notes.txt", "b's notes\n", "b's branch", 3)
	b.run("checkout", "-q", "main")

	// The harness registers the folders before the trees exist, so the
	// engine's first scan may have run on an empty folder, or in the
	// middle of the copy. Index both trees as they now stand, as a first
	// scan of a folder registered with its contents in place would.
	a.scan()
	b.scan()

	pairAll(t, a, b)
	sameRepo(t, a, b)

	if b.rev("refs/heads/only-b") == "" || a.rev("refs/heads/only-b") != b.rev("refs/heads/only-b") {
		t.Errorf("b's branch did not reach a\n%s", describe(a, b))
	}

	ga, gb := a.Daemon.Git().Stats(), b.Daemon.Git().Stats()

	if n := ga.PacksFetched.Load(); n != 1 {
		t.Errorf("a fetched %d packs, want 1 (b's branch)", n)
	}

	if n := gb.PacksFetched.Load(); n != 0 {
		t.Errorf("b fetched %d packs, want none", n)
	}

	if n := ga.Conflicts.Load() + gb.Conflicts.Load(); n != 0 {
		t.Errorf("%d ref conflicts", n)
	}

	if n := ga.IndexRebuilds.Load() + gb.IndexRebuilds.Load(); n != 0 {
		t.Errorf("%d indexes rebuilt, though HEAD did not move", n)
	}

	for _, p := range []*peer{a, b} {
		if n := p.Daemon.Sync().Stats().FilesReceived.Load(); n != 0 {
			t.Errorf("%s received %d files", p.name, n)
		}
	}
}
