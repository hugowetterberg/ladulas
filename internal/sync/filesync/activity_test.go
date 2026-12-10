package filesync_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/activity"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
)

// scanLog records the scans an activity manager runs.
type scanLog struct {
	mu    sync.Mutex
	scans []activity.ScanEvent
}

func (l *scanLog) record(ev activity.ScanEvent) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.scans = append(l.scans, ev)
}

func (l *scanLog) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.scans = nil
}

func (l *scanLog) of(project string) []activity.ScanEvent {
	l.mu.Lock()
	defer l.mu.Unlock()

	var out []activity.ScanEvent

	for _, ev := range l.scans {
		if ev.Project == project {
			out = append(out, ev)
		}
	}

	return out
}

// A peer's change makes the project active on the receiving machine, and
// what file sync writes into an active project is not taken for the
// user's work: it causes no scans, but the directories it creates are
// watched, so later local edits in them are seen.
func TestPeerChangesActivateWithoutEchoes(t *testing.T) {
	var scans scanLog

	a := startPeer(t, "a", filesync.Options{})

	b := &peer{
		t: t, name: "b", root: filepath.Join(t.TempDir(), "tree-b"),
		act: activity.Options{OnScan: scans.record},
	}
	must(t, os.MkdirAll(b.root, 0o755))
	b.start(daemontest.NewConfig(t))

	a.write("proj/one.txt", "one")

	pairAll(t, a, b)
	converge(t, a, b)

	eventually(t, "proj active on b", func() bool {
		st, ok := b.Daemon.Activity().Project(b.folder.ID, "proj")

		return ok && st.State == activity.Active
	})

	quiet(&scans, "proj")
	scans.reset()

	a.write("proj/new/dir/two.txt", "two")
	converge(t, a, b)

	// Longer than the settle time: an event that got through would have
	// been scanned by now.
	time.Sleep(time.Second)

	if got := scans.of("proj"); len(got) != 0 {
		t.Fatalf("file sync's writes on b were scanned as local changes: %+v", got)
	}

	b.write("proj/new/dir/local.txt", "mine")

	eventually(t, "b's local edit in the synced directory scanned", func() bool {
		for _, ev := range scans.of("proj") {
			if slices.ContainsFunc(ev.Dirs, func(d string) bool {
				return strings.HasPrefix(d, "new/dir")
			}) {
				return true
			}
		}

		return false
	})
}

// quiet waits until a project has had no scans for a while.
func quiet(l *scanLog, project string) {
	for {
		n := len(l.of(project))

		time.Sleep(500 * time.Millisecond)

		if len(l.of(project)) == n {
			return
		}
	}
}
