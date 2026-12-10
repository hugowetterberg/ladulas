package daemon_test

import (
	"testing"

	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/gitsync"
)

// git is a runtime dependency of git-aware sync, not of the daemon: a
// machine without it still runs, and syncs files.
func TestDaemonRunsWithoutGit(t *testing.T) {
	inst := daemontest.Start(t, "a", daemontest.WithGit(gitsync.Options{
		Git: "/nonexistent/psync-test/git",
	}))

	if inst.Daemon.Git() != nil {
		t.Fatal("git sync is on without a git binary")
	}

	if inst.Daemon.Sync() == nil {
		t.Fatal("file sync is off")
	}

	_, err := inst.Client.Daemon.GetInfo(t.Context(), &localv1.GetInfoRequest{})
	if err != nil {
		t.Fatal(err)
	}

	withGit := daemontest.Start(t, "b")
	if withGit.Daemon.Git() == nil {
		t.Fatal("git sync is off although git is installed")
	}
}
