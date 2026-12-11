package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
)

// A folder joined on b while a has it: until b's first scan of it is done,
// ladulas sync status shows b in its first scan rather than in sync, on a, and
// shows the scan running on b.
func TestStatusShowsFirstScan(t *testing.T) {
	release := make(chan struct{})
	open := sync.OnceFunc(func() { close(release) })

	a := daemontest.Start(t, "a")
	b := daemontest.Start(t, "b", daemontest.WithSync(filesync.Options{
		BeforeFirstScan: func(string) { <-release },
	}))

	// Before the daemon stops, which waits for the scan.
	t.Cleanup(open)

	rootA := filepath.Join(t.TempDir(), "projects")
	rootB := filepath.Join(t.TempDir(), "synced")

	if err := os.MkdirAll(filepath.Join(rootA, "proj"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(rootA, "proj", "f.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, code := runCLI(t, a, "folder", "add", rootA)
	if code != 0 {
		t.Fatalf("folder add exited %d: %s", code, out)
	}

	_, hint, ok := strings.Cut(out, "ladulas sync folder join")
	if !ok {
		t.Fatalf("folder add gave no join hint: %s", out)
	}

	id := strings.Fields(hint)[0]

	waitFor(t, "a's first scan", func() bool {
		ready, err := a.Daemon.Sync().FolderReady(t.Context(), id)

		return err == nil && ready
	})

	if out, code = runCLI(t, b, "folder", "join", id, rootB); code != 0 {
		t.Fatalf("folder join exited %d: %s", code, out)
	}

	daemontest.Pair(t, a, b)

	waitFor(t, "a to show b in its first scan", func() bool {
		out, _ = runCLI(t, a, "status")

		return strings.Contains(out, "b (first scan)")
	})

	if strings.Contains(out, "first scan running") {
		t.Errorf("a shows a first scan of its own:\n%s", out)
	}

	if out, _ = runCLI(t, b, "status"); !strings.Contains(out, "first scan running") {
		t.Errorf("b's status does not show its first scan:\n%s", out)
	}

	open()

	waitFor(t, "a to show b in sync", func() bool {
		out, _ = runCLI(t, a, "status")

		return strings.Contains(out, "b (in sync)")
	})

	waitFor(t, "b to show a in sync", func() bool {
		out, _ = runCLI(t, b, "status")

		return !strings.Contains(out, "first scan") && strings.Contains(out, "a (in sync)")
	})
}
