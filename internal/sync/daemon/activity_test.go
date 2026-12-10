package daemon_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/activity"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
)

// The daemon watches its parent folders, and a project's activity state
// survives a restart.
func TestDaemonActivitySurvivesRestart(t *testing.T) {
	ctx := t.Context()
	parent := t.TempDir()

	err := os.MkdirAll(filepath.Join(parent, "proj"), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	err = scanner.PrepareFolder(parent)
	if err != nil {
		t.Fatal(err)
	}

	opts := []daemontest.Option{
		daemontest.WithActivity(activity.Options{Settle: 10 * time.Millisecond}),
		daemontest.WithScanner(scanner.WithByteRate(0), scanner.WithFileRate(0)),
	}

	inst := daemontest.Start(t, "a", opts...)

	f, err := inst.Daemon.Index().AddFolder(ctx, "shared", parent)
	if err != nil {
		t.Fatal(err)
	}

	err = inst.Daemon.Activity().SyncFolders(ctx)
	if err != nil {
		t.Fatal(err)
	}

	st, ok := inst.Daemon.Activity().Project(f.ID, "proj")
	if !ok || st.State != activity.Inactive {
		t.Fatalf("new project: %+v", st)
	}

	err = inst.Daemon.Activity().MarkActive(ctx, f.ID, "proj", activity.ReasonPeer)
	if err != nil {
		t.Fatal(err)
	}

	err = inst.Stop()
	if err != nil {
		t.Fatal(err)
	}

	again := daemontest.Start(t, "a", append(opts, daemontest.WithConfig(inst.Config))...)

	deadline := time.Now().Add(5 * time.Second)

	for {
		st, ok = again.Daemon.Activity().Project(f.ID, "proj")
		if ok {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("project not loaded after restart")
		}

		time.Sleep(5 * time.Millisecond)
	}

	if st.State != activity.Active || st.Watches == 0 {
		t.Errorf("after restart: %+v", st)
	}
}
