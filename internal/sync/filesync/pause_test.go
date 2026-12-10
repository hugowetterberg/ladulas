package filesync_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
)

// A peer that pauses a project keeps its copy, and nothing of the project
// is exchanged until it resumes; the other projects sync on. The other
// peer keeps what it knows the paused one has, so its tombstones wait.
// Resuming exchanges what changed on either side meanwhile, and edits to
// the same file become a conflict.
func TestPause(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})

	a.write("keep/file.txt", "kept on both")
	a.write("proj/shared.txt", "shared")
	a.write("proj/gone.txt", "deleted on a while b is paused")
	a.write("proj/both.txt", "edited on both")

	pairAll(t, a, b)
	converge(t, a, b)

	must(t, b.Daemon.Sync().Pause(t.Context(), folderID, "proj"))

	paused, err := b.Daemon.Sync().Paused(t.Context(), folderID, "proj")
	must(t, err)

	if !paused {
		t.Fatal("b does not report the project as paused")
	}

	inProj := func(rel string) bool { return strings.HasPrefix(rel, "proj/") }

	convergeExcept(t, inProj, a, b)

	a.write("proj/new.txt", "made on a while b is paused")
	a.write("proj/both.txt", "a's edit")
	a.remove("proj/gone.txt")
	a.write("keep/file.txt", "changed on a")
	b.write("proj/local.txt", "made on b while paused")
	b.write("proj/both.txt", "b's edit")

	connect(a, b)

	eventually(t, "the other project to sync", func() bool {
		a.scan()
		b.scan()

		return b.read("keep/file.txt") == "changed on a"
	})

	never(t, "a change crossed a paused project", func() bool {
		return b.exists("proj/new.txt") || a.exists("proj/local.txt") ||
			!b.exists("proj/gone.txt") || b.read("proj/both.txt") != "b's edit" ||
			a.read("proj/both.txt") != "a's edit"
	})

	// Each side reports the pause: b shares the project with nobody, and
	// a sees b as paused rather than as gone.
	status, err := b.Daemon.Sync().SyncStatus(t.Context(), folderID, "proj")
	must(t, err)

	for _, ps := range status {
		if ps.Shares {
			t.Errorf("b counts %s as sharing a project it paused: %+v", ps.Peer, ps)
		}
	}

	status, err = a.Daemon.Sync().SyncStatus(t.Context(), folderID, "proj")
	must(t, err)

	if len(status) != 1 || !status[0].Connected || status[0].Shares || !status[0].Paused {
		t.Errorf("a's view of b = %+v, want connected and paused", status)
	}

	// b still holds gone.txt, so a's tombstone for it waits for b.
	if tombstones(a) == 0 {
		t.Error("a released its tombstone while b, which still holds the file, is paused")
	}

	// The pause outlives a restart.
	b.restart()
	connect(a, b)

	never(t, "a change crossed a paused project after a restart", func() bool {
		a.scan()

		return b.exists("proj/new.txt") || a.exists("proj/local.txt")
	})

	must(t, b.Daemon.Sync().Resume(t.Context(), folderID, "proj"))

	tree := converge(t, a, b)

	for _, want := range []string{"proj/new.txt", "proj/local.txt", "proj/shared.txt"} {
		if _, ok := tree[want]; !ok {
			t.Errorf("%s is missing after the resume", want)
		}
	}

	if _, ok := tree["proj/gone.txt"]; ok {
		t.Error("the file a deleted during the pause is still there after the resume")
	}

	var found bool

	for _, p := range []*peer{a, b} {
		conflicts, err := p.Daemon.Sync().Conflicts(t.Context(), false)
		must(t, err)

		for _, c := range conflicts {
			if c.Project == "proj" && c.Path == "both.txt" {
				found = true
			}
		}
	}

	if !found {
		t.Error("the file edited on both sides during the pause is not a conflict")
	}

	eventually(t, "a's tombstone to be released once b has the deletion", func() bool {
		return tombstones(a) == 0
	})
}

// A project this machine opted out of has nothing to pause.
func TestPauseOptedOut(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})

	a.write("proj/file.txt", "file")
	a.scan()

	must(t, a.Daemon.Sync().OptOut(t.Context(), folderID, "proj"))

	err := a.Daemon.Sync().Pause(t.Context(), folderID, "proj")
	if !errors.Is(err, filesync.ErrOptedOut) {
		t.Fatalf("pausing an opted-out project: %v, want ErrOptedOut", err)
	}
}
