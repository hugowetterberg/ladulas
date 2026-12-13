package daemon_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
)

// Two daemons in one process scan their own copies of a parent folder into
// their own indexes.
//
// The file sync engine runs a folder's first scan itself, so the test
// waits for it (Sync().FolderReady) instead of racing it with a scan of
// its own: whichever ran first would find the file, and the other
// nothing.
func TestDaemonsScanTheirOwnFolders(t *testing.T) {
	for _, name := range []string{"a", "b"} {
		inst := daemontest.Start(t, name)
		ctx := t.Context()

		parent := t.TempDir()

		err := os.MkdirAll(filepath.Join(parent, "proj"), 0o755)
		if err != nil {
			t.Fatal(err)
		}

		err = os.WriteFile(filepath.Join(parent, "proj", name+".txt"), []byte(name), 0o644)
		if err != nil {
			t.Fatal(err)
		}

		err = scanner.PrepareFolder(parent)
		if err != nil {
			t.Fatal(err)
		}

		f, err := inst.Daemon.Index().AddFolder(ctx, "shared", parent)
		if err != nil {
			t.Fatal(err)
		}

		inst.Daemon.Sync().Wake()

		deadline := time.Now().Add(10 * time.Second)

		for {
			ready, err := inst.Daemon.Sync().FolderReady(ctx, "shared")
			if err != nil {
				t.Fatal(err)
			}

			if ready {
				break
			}

			if time.Now().After(deadline) {
				t.Fatalf("%s: the first scan did not finish", name)
			}

			time.Sleep(10 * time.Millisecond)
		}

		projects, err := inst.Daemon.Index().Projects(ctx, f.ID)
		if err != nil {
			t.Fatal(err)
		}

		// The project, and the root project (the folder's loose files).
		projects = slices.DeleteFunc(projects, func(p index.Project) bool {
			return pathsafe.IsRoot(p.Name)
		})

		if len(projects) != 1 || projects[0].Name != "proj" {
			t.Fatalf("%s: projects %+v", name, projects)
		}

		entries, err := inst.Daemon.Index().Entries(ctx, projects[0].ID)
		if err != nil {
			t.Fatal(err)
		}

		if len(entries) != 1 {
			t.Errorf("%s: index holds %d entries, want only %s.txt", name, len(entries), name)
		}

		if e, ok := entries[name+".txt"]; !ok || e.Deleted {
			t.Errorf("%s: %s.txt not indexed: %+v", name, name, entries)
		}

		// A scan after the first finds nothing new.
		res, err := inst.Daemon.Scanner().ScanFolder(ctx, f)
		if err != nil {
			t.Fatal(err)
		}

		for _, p := range res.Projects {
			if len(p.Changes) != 0 {
				t.Errorf("%s: rescan found changes %+v", name, p.Changes)
			}
		}
	}
}
