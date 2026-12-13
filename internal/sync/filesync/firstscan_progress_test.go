package filesync_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
)

// logBuffer collects JSON log lines.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

// records returns the logged records with the given message.
func (b *logBuffer) records(t *testing.T, msg string) []map[string]any {
	t.Helper()

	b.mu.Lock()
	defer b.mu.Unlock()

	var out []map[string]any

	for line := range bytes.Lines(b.buf.Bytes()) {
		var rec map[string]any

		err := json.Unmarshal(line, &rec)
		if err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}

		if rec["msg"] == msg {
			out = append(out, rec)
		}
	}

	return out
}

// A first scan logs, at info level, a line per project it scanned and its
// progress at the progress interval.
func TestFirstScanLogsProgress(t *testing.T) {
	var logs logBuffer

	inst := daemontest.Start(t, "a",
		daemontest.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))),
		daemontest.WithSync(filesync.Options{FirstScanProgress: 50 * time.Millisecond}),
		// Slow enough that the progress is logged during the scan.
		daemontest.WithScanner(scanner.WithFirstScanFileRate(100)))

	root := filepath.Join(t.TempDir(), "tree")

	for _, p := range []string{"p1", "p2", "p3"} {
		for i := range 40 {
			buildTree(t, root, map[string]treeFile{
				fmt.Sprintf("%s/f%02d.txt", p, i): {content: "0123456789"},
			})
		}
	}

	err := scanner.PrepareFolder(root)
	if err != nil {
		t.Fatal(err)
	}

	_, err = inst.Daemon.Index().AddFolder(t.Context(), folderID, root)
	if err != nil {
		t.Fatal(err)
	}

	inst.Daemon.Sync().Wake()

	deadline := time.Now().Add(20 * time.Second)

	for {
		ready, err := inst.Daemon.Sync().FolderReady(t.Context(), folderID)
		if err != nil {
			t.Fatal(err)
		}

		if ready {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("the first scan did not finish")
		}

		time.Sleep(20 * time.Millisecond)
	}

	// The root project, the folder's loose files, comes first, with none.
	projects := logs.records(t, "first scan of a project done")
	if len(projects) != 4 || projects[0]["project"] != "." || projects[0]["files"] != float64(0) {
		t.Fatalf("%d project lines, want the root project's and 3: %v", len(projects), projects)
	}

	projects = projects[1:]

	for i, rec := range projects {
		if rec["level"] != "INFO" || rec["folder_id"] != folderID ||
			rec["project"] != fmt.Sprintf("p%d", i+1) ||
			rec["files"] != float64(40) || rec["hashed_bytes"] != float64(400) ||
			rec["duration"] == nil {
			t.Errorf("project line = %v", rec)
		}
	}

	progress := logs.records(t, "first scan of a parent folder in progress")
	if len(progress) == 0 {
		t.Fatal("no progress line")
	}

	for _, rec := range progress {
		if rec["level"] != "INFO" || rec["folder_id"] != folderID ||
			rec["projects"] != float64(4) || rec["projects_done"] == nil ||
			rec["hashed_bytes"] == nil || rec["rate"] == nil {
			t.Errorf("progress line = %v", rec)
		}
	}

	done := logs.records(t, "first scan of a parent folder done; syncing it")
	if len(done) != 1 || done[0]["hashed_bytes"] != float64(1200) {
		t.Errorf("done line = %v", done)
	}

	// The progress stops with the scan.
	n := len(progress)

	time.Sleep(200 * time.Millisecond)

	if got := len(logs.records(t, "first scan of a parent folder in progress")); got != n {
		t.Errorf("%d progress lines after the scan, %d before", got, n)
	}
}
