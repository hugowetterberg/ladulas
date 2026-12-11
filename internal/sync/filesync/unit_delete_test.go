package filesync_test

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
)

// A project deleted on one machine goes to the other's trash with one
// rename, ignored content and all, and can be restored from there.
func TestDeletedProjectGoesToTrashAsAUnit(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})

	a.write("gone/src/main.go", "package main")
	a.write("gone/src/util/util.go", "package util")
	a.write("gone/readme", "readme")
	a.write("stays/readme", "another project")

	pairAll(t, a, b)
	converge(t, a, b)

	// Ignored by the built-in defaults: never synced, and only on b.
	b.write("gone/node_modules/dep/index.js", "a dependency")

	a.remove("gone")
	a.scan()

	eventually(t, "the project to go on b", func() bool {
		return !b.exists("gone")
	})

	items, err := b.Daemon.Sync().Trash(t.Context())
	must(t, err)

	if len(items) != 1 || items[0].Project != "gone" || items[0].Path != "" ||
		items[0].Reason != "project-deleted" || items[0].Peer != a.ID() {
		t.Fatalf("b's trash: %+v", items)
	}

	for rel, want := range map[string]string{
		"src/main.go":               "package main",
		"src/util/util.go":          "package util",
		"readme":                    "readme",
		"node_modules/dep/index.js": "a dependency",
	} {
		data, err := os.ReadFile(b.path(".ladulas-sync/trash/" + items[0].ID + "/" + rel))
		if err != nil || string(data) != want {
			t.Errorf("trashed %s: %q, %v", rel, data, err)
		}
	}

	tree := converge(t, a, b)

	if _, ok := tree["stays/readme"]; !ok || len(tree) != 2 {
		t.Fatalf("after the deletion: %v", tree)
	}

	// Restored, it is a project again on both machines.
	must(t, b.Daemon.Sync().RestoreTrash(t.Context(), items[0].ID))

	if b.read("gone/node_modules/dep/index.js") != "a dependency" {
		t.Fatal("the ignored content did not come back with the project")
	}

	// Ignored, so only on b; out of the way for comparing the trees.
	b.remove("gone/node_modules")

	tree = converge(t, a, b)

	if _, ok := tree["gone/src/util/util.go"]; !ok {
		t.Fatalf("after the restore: %v", tree)
	}
}

// A project that holds something the deleting peer has not seen is not
// moved away: what the peer deleted goes, file by file, and the rest
// stays and travels back.
func TestDeletedProjectWithUnseenContentStays(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})

	a.write("proj/readme", "readme")
	a.write("proj/src/main.go", "package main")

	pairAll(t, a, b)
	converge(t, a, b)

	// Written on b a moment before the deletion arrives, and not yet
	// scanned.
	b.write("proj/notes.txt", "written on b")

	a.remove("proj")
	a.scan()

	eventually(t, "a's files to go on b", func() bool {
		return !b.exists("proj/readme") && !b.exists("proj/src/main.go")
	})

	if b.read("proj/notes.txt") != "written on b" {
		t.Fatal("b lost a file a had not seen")
	}

	tree := converge(t, a, b)

	if _, ok := tree["proj/notes.txt"]; !ok {
		t.Fatalf("the file did not travel back: %v", tree)
	}

	items, err := b.Daemon.Sync().Trash(t.Context())
	must(t, err)

	for _, it := range items {
		if it.Path == "" {
			t.Fatalf("the project went to the trash whole: %+v", it)
		}
	}
}

// A directory deleted on one machine goes on the other even when the
// other's announcement of what was in it has not been acknowledged yet.
// The deleting peer's tombstones for the content show it had seen it;
// keeping the directory would give it a new version that brings it back
// on every machine. With more files than fit in one update, the content's
// tombstones arrive in updates of their own, before the directory's.
func TestDirectoryDeletedBeforeTheAnnouncementIsAcknowledged(t *testing.T) {
	for _, n := range []int{1, 1100} {
		t.Run(fmt.Sprintf("%d files", n), func(t *testing.T) {
			directoryDeletedBeforeAck(t, n)
		})
	}
}

func directoryDeletedBeforeAck(t *testing.T, files int) {
	t.Helper()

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

	a := startPeer(t, "a", filesync.Options{
		BeforeApply: func(_, _, _ string) {
			if hold.Load() {
				<-release
			}
		},
	})
	b := startPeer(t, "b", filesync.Options{})

	// Cleanups run last first: a's worker is released before the daemons
	// are stopped, or stopping a would wait for it.
	t.Cleanup(unhold)

	a.write("proj/keep.txt", "keep")

	pairAll(t, a, b)
	converge(t, a, b)

	// From here a applies nothing of b's, and so acknowledges nothing:
	// b's announcement of the directory's content stays unacknowledged.
	hold.Store(true)

	name := func(i int) string {
		return fmt.Sprintf("proj/dir/f%04d.txt", i)
	}

	for i := range files {
		a.write(name(i), strconv.Itoa(i))
	}

	a.scan()

	eventually(t, "the directory to reach b", func() bool {
		return b.exists(name(0)) && b.exists(name(files-1))
	})

	a.remove("proj/dir")
	a.scan()

	eventually(t, "the directory to go on b", func() bool {
		return !b.exists("proj/dir")
	})

	never(t, "b put the directory back", func() bool { return b.exists("proj/dir") })

	unhold()
	converge(t, a, b)

	// The bug was b keeping the directory under a version of its own,
	// which beat the deletion everywhere. Whatever a makes of b's echoes
	// once it acknowledges, b never made the directory a version.
	var by string

	err := b.Daemon.DB().QueryRowContext(t.Context(),
		`SELECT modified_by FROM entry_version WHERE path = 'dir'`).Scan(&by)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}

	if by == b.ID() {
		t.Error("b gave the deleted directory a version of its own")
	}
}

// A parent folder whose disk is not mounted leaves an empty mount point,
// where every project looks deleted, and a parent folder that is itself
// deleted is treated the same way. Neither is announced as a deletion:
// the peers keep their copies, and the project is whole on both machines
// once the folder is back.
func TestUnavailableFolderDeletesNothing(t *testing.T) {
	for _, mountPoint := range []bool{true, false} {
		name := "deleted folder"
		if mountPoint {
			name = "unmounted disk"
		}

		t.Run(name, func(t *testing.T) {
			unavailableFolder(t, mountPoint)
		})
	}
}

func unavailableFolder(t *testing.T, mountPoint bool) {
	t.Helper()

	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})

	a.write("proj/a.txt", "a")
	a.write("proj/sub/b.txt", "b")

	pairAll(t, a, b)
	converge(t, a, b)

	// A change b has not seen, so that a has something to announce when
	// b comes back.
	b.stop()

	a.write("proj/new.txt", "new")
	a.scan()

	// The folder goes away, leaving an empty mount point or nothing.
	must(t, os.Rename(a.root, a.root+".away"))

	if mountPoint {
		must(t, os.Mkdir(a.root, 0o755))
	}

	b.resume()
	connect(a, b)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !b.exists("proj/a.txt") || !b.exists("proj/sub/b.txt") {
			t.Fatal("b deleted the project while a's folder was away")
		}

		time.Sleep(20 * time.Millisecond)
	}

	// The folder comes back.
	if mountPoint {
		must(t, os.Remove(a.root))
	}

	must(t, os.Rename(a.root+".away", a.root))

	converge(t, a, b)

	for _, p := range []string{"proj/a.txt", "proj/sub/b.txt", "proj/new.txt"} {
		if !a.exists(p) || !b.exists(p) {
			t.Errorf("%s is missing after the folder came back: a=%v b=%v", p, a.exists(p), b.exists(p))
		}
	}
}
