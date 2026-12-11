package filesync_test

import (
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
)

// failAt returns sync options whose failpoint stops the engine dead at
// point, once, after arm has been called.
func failAt(point string) (opts filesync.Options, arm func()) {
	var armed atomic.Bool

	opts.Failpoint = func(p string) error {
		if p == point && armed.CompareAndSwap(true, false) {
			return errors.New("killed by the test")
		}

		return nil
	}

	return opts, func() { armed.Store(true) }
}

func (p *peer) count(query string) int {
	p.t.Helper()

	var n int

	err := p.Daemon.DB().QueryRowContext(p.t.Context(), query).Scan(&n)
	if err != nil {
		p.t.Fatal(err)
	}

	return n
}

// crashAndRestart waits for the failpoint to stop the engine, lets the
// test damage the tree the way a power loss would, and starts the daemon
// again without the failpoint.
func (p *peer) crashAndRestart(powerLoss func()) {
	p.t.Helper()

	eventually(p.t, p.Name+" to stop at the failpoint", func() bool {
		return p.Daemon.Sync().Crashed()
	})

	p.stop()

	if powerLoss != nil {
		powerLoss()
	}

	p.sync.Failpoint = nil
	p.resume()
}

// never fails the test if cond becomes true within a short while.
func never(tb testing.TB, what string, cond func() bool) {
	tb.Helper()

	deadline := time.Now().Add(400 * time.Millisecond)

	for time.Now().Before(deadline) {
		if cond() {
			tb.Fatalf("%s", what)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

func setupCrash(t *testing.T, point string) (a, b *peer, arm func()) {
	t.Helper()

	opts, arm := failAt(point)

	a = startPeer(t, "a", filesync.Options{})
	b = startPeer(t, "b", opts)

	for _, name := range []string{"one", "two", "three", "four"} {
		a.write("proj/"+name+".txt", "version 1 of "+name)
	}

	pairAll(t, a, b)
	converge(t, a, b)

	return a, b, arm
}

func updateAll(a *peer) {
	for _, name := range []string{"one", "two", "three", "four"} {
		a.write("proj/"+name+".txt", "version 2 of "+name+", which is longer")
	}

	a.write("proj/new.txt", "a new file")
}

func checkAllVersion2(t *testing.T, peers ...*peer) {
	t.Helper()

	for _, p := range peers {
		for _, name := range []string{"one", "two", "three", "four"} {
			want := "version 2 of " + name + ", which is longer"
			if got := p.read("proj/" + name + ".txt"); got != want {
				t.Errorf("%s has %q in %s.txt", p.Name, got, name)
			}
		}

		if got := p.read("proj/new.txt"); got != "a new file" {
			t.Errorf("%s has %q in new.txt", p.Name, got)
		}

		conflicts, err := p.Daemon.Sync().Conflicts(t.Context(), true)
		must(t, err)

		if len(conflicts) != 0 {
			t.Errorf("%s recorded conflicts: %+v", p.Name, conflicts)
		}

		if n := p.count(`SELECT count(*) FROM intent`); n != 0 {
			t.Errorf("%s has %d intent rows left", p.Name, n)
		}

		if left := p.stateFiles("tmp"); len(left) != 0 {
			t.Errorf("%s has temporary files left: %v", p.Name, left)
		}
	}
}

// The daemon dies after committing the intent rows, before anything was
// renamed. The tree is untouched; recovery drops the intents, and the
// peer sends the entries again.
func TestCrashBeforeRename(t *testing.T) {
	a, b, arm := setupCrash(t, filesync.FailAfterIntent)

	arm()
	updateAll(a)
	a.scan()

	eventually(t, "b to stop at the failpoint", func() bool {
		return b.Daemon.Sync().Crashed()
	})

	if n := b.count(`SELECT count(*) FROM intent`); n != 5 {
		t.Errorf("intent rows at the crash = %d, want 5", n)
	}

	if got := b.read("proj/one.txt"); got != "version 1 of one" {
		t.Errorf("the tree changed before the crash: %q", got)
	}

	b.crashAndRestart(nil)

	if n := b.count(`SELECT count(*) FROM intent`); n != 0 {
		t.Errorf("intent rows after recovery = %d", n)
	}

	if left := b.stateFiles("tmp"); len(left) != 0 {
		t.Errorf("temporary files after recovery: %v", left)
	}

	converge(t, a, b)
	checkAllVersion2(t, a, b)
}

// The power fails after the files were renamed into place and before
// syncfs: the renames survived, the data did not. One file comes back
// empty, one as garbage, one with its old content, and one made it. None
// of that may be taken for a local edit: the index rows were never
// committed, the intent rows say what was going on, and the files are
// fetched again. The peer keeps its versions throughout.
func TestPowerLossBetweenRenameAndSyncfs(t *testing.T) {
	a, b, arm := setupCrash(t, filesync.FailAfterRename)

	arm()
	updateAll(a)
	a.scan()

	b.crashAndRestart(func() {
		// What a filesystem can leave of files whose data was never
		// flushed.
		must(t, os.WriteFile(b.path("proj/one.txt"), nil, 0o644))
		must(t, os.WriteFile(b.path("proj/two.txt"), []byte("\x00\x00\x00garbage\x00"), 0o644))
		must(t, os.WriteFile(b.path("proj/three.txt"), []byte("version 1 of three"), 0o644))
		must(t, os.Remove(b.path("proj/new.txt")))
	})

	// The index rows of the batch were not committed before the crash.
	// one and two hold neither version, and wait to be fetched again.
	// three holds what the index has, and new is gone like the index
	// says: as far as recovery can tell, their renames never happened.
	// four made it, and its row is committed.
	if n := b.count(`SELECT count(*) FROM intent WHERE state = 'refetch'`); n != 2 {
		t.Errorf("intents marked to be fetched again = %d, want 2", n)
	}

	if n := b.count(`SELECT count(*) FROM intent`); n != 2 {
		t.Errorf("intents after recovery = %d, want 2", n)
	}

	// The scanner sees the damage, and it must stay on b.
	b.scan()

	never(t, "damaged content reached the peer", func() bool {
		b.Daemon.Sync().Notify()

		return a.read("proj/one.txt") != "version 2 of one, which is longer" ||
			a.read("proj/two.txt") != "version 2 of two, which is longer" ||
			a.read("proj/three.txt") != "version 2 of three, which is longer" ||
			!a.exists("proj/new.txt")
	})

	converge(t, a, b)
	checkAllVersion2(t, a, b)

	if items, _ := a.Daemon.Sync().Trash(t.Context()); len(items) != 0 {
		t.Errorf("the peer was sent something that displaced its files: %+v", items)
	}

	// What was on disk in place of the lost data is kept, in the trash,
	// in case it was something after all.
	items, err := b.Daemon.Sync().Trash(t.Context())
	must(t, err)

	recovered := 0

	for _, it := range items {
		if it.Reason == "recovered" {
			recovered++
		}
	}

	if recovered < 2 {
		t.Errorf("trash on b = %+v, want the empty and the garbage file as recovered", items)
	}
}

// The daemon dies after the first rename of a batch: one path holds the
// new version, the others the old, and what the swap displaced is still
// under its temporary name.
func TestCrashAfterFirstRename(t *testing.T) {
	a, b, arm := setupCrash(t, filesync.FailAfterFirstRename)

	arm()
	updateAll(a)
	a.scan()

	b.crashAndRestart(nil)

	if n := b.count(`SELECT count(*) FROM intent`); n != 0 {
		t.Errorf("intent rows after recovery = %d", n)
	}

	b.scan()

	never(t, "an old version went back to the peer", func() bool {
		return a.read("proj/one.txt") != "version 2 of one, which is longer"
	})

	converge(t, a, b)
	checkAllVersion2(t, a, b)
}

// The daemon dies after syncfs and before the index rows are committed.
// The files are in place and durable; recovery commits their rows.
func TestCrashBetweenSyncfsAndCommit(t *testing.T) {
	a, b, arm := setupCrash(t, filesync.FailAfterSyncfs)

	arm()
	updateAll(a)
	a.scan()

	b.crashAndRestart(nil)

	// Recovery alone settles it, before any stream is open.
	if n := b.count(`SELECT count(*) FROM intent`); n != 0 {
		t.Errorf("intent rows after recovery = %d", n)
	}

	if got := b.read("proj/one.txt"); got != "version 2 of one, which is longer" {
		t.Errorf("one.txt after recovery = %q", got)
	}

	converge(t, a, b)
	checkAllVersion2(t, a, b)

	// The displaced old versions are in the trash, once each.
	items, err := b.Daemon.Sync().Trash(t.Context())
	must(t, err)

	if len(items) != 4 {
		t.Errorf("trash on b has %d items, want the 4 old versions: %+v", len(items), items)
	}
}

// A peer applies a deletion, and loses power before it is durable: the
// file is back after the restart. The tombstone must still be there to
// delete it again, because the peer never acknowledged it as durable.
func TestTombstoneSurvivesPeerCrash(t *testing.T) {
	a, b, arm := setupCrash(t, filesync.FailAfterRename)

	arm()
	a.remove("proj/one.txt")
	a.scan()

	b.crashAndRestart(func() {
		// The rename into the trash was lost with the power.
		names := b.stateFiles("trash")
		if len(names) != 1 {
			t.Fatalf("trash at the crash = %v", names)
		}

		must(t, os.Rename(filepath.Join(b.root, ".ladulas-sync", "trash", names[0]), b.path("proj/one.txt")))
	})

	if n := a.count(`SELECT count(*) FROM entry WHERE deleted = 1`); n != 1 {
		t.Fatalf("tombstones on a = %d: released before b made the deletion durable", n)
	}

	if !b.exists("proj/one.txt") {
		t.Fatal("the test did not bring the file back")
	}

	converge(t, a, b)

	if a.exists("proj/one.txt") || b.exists("proj/one.txt") {
		t.Error("the deleted file came back")
	}

	// Now that b has made it durable, the tombstone goes on both.
	for _, p := range []*peer{a, b} {
		eventually(t, "tombstone release on "+p.Name, func() bool {
			return p.count(`SELECT count(*) FROM entry WHERE deleted = 1`) == 0
		})
	}
}
