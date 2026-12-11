package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/cli"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
)

func runCLI(t *testing.T, inst *daemontest.Instance, args ...string) (string, int) {
	t.Helper()

	var out bytes.Buffer

	code := cli.Main(t.Context(),
		append([]string{"ladulas", "sync", "--sync-socket", inst.Config.SocketPath}, args...), &out, &out)

	return out.String(), code
}

func TestFolderAddJoinAndOptOut(t *testing.T) {
	a := daemontest.Start(t, "a")
	b := daemontest.Start(t, "b")

	rootA := filepath.Join(t.TempDir(), "projects")
	rootB := filepath.Join(t.TempDir(), "synced")

	if err := os.MkdirAll(filepath.Join(rootA, "proj"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(rootA, "proj", "f.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, code := runCLI(t, a, "folder", "add", rootA)
	if code != 0 || !strings.Contains(out, "ladulas sync folder join") {
		t.Fatalf("folder add exited %d: %s", code, out)
	}

	// The ID is the first word after the join command in the hint.
	_, hint, _ := strings.Cut(out, "ladulas sync folder join")
	id := strings.Fields(hint)[0]

	if _, err := os.Stat(filepath.Join(rootA, ".ladulas-sync")); err != nil {
		t.Errorf("the folder was not prepared: %v", err)
	}

	// The same directory again is refused as an overlap, a path inside it
	// too.
	if out, code := runCLI(t, a, "folder", "join", "other", filepath.Join(rootA, "proj")); code == 0 {
		t.Errorf("joining inside an existing folder succeeded: %s", out)
	}

	if out, code := runCLI(t, a, "folder", "join", id, filepath.Join(t.TempDir(), "elsewhere")); code == 0 {
		t.Errorf("joining a known ID at another path succeeded: %s", out)
	}

	out, code = runCLI(t, b, "folder", "join", id, rootB)
	if code != 0 {
		t.Fatalf("folder join exited %d: %s", code, out)
	}

	if _, err := os.Stat(filepath.Join(rootB, ".ladulas-sync")); err != nil {
		t.Errorf("the joined folder was not prepared: %v", err)
	}

	if out, _ = runCLI(t, b, "folder", "list"); !strings.Contains(out, id) || !strings.Contains(out, rootB) {
		t.Errorf("folder list = %q", out)
	}

	if out, code = runCLI(t, b, "folder", "add", "relative/path"); code == 0 {
		// A relative path is made absolute by the CLI, and does not exist.
		t.Errorf("adding a missing directory succeeded: %s", out)
	}

	daemontest.Pair(t, a, b)
	a.Daemon.Peers().Wake()
	b.Daemon.Peers().Wake()

	// The project reaches b, which can opt out of it and back in.
	waitFor(t, "proj to reach b", func() bool {
		_, err := os.Stat(filepath.Join(rootB, "proj", "f.txt"))

		return err == nil
	})

	if out, code = runCLI(t, b, "project", "opt-out", id, "proj"); code != 0 {
		t.Fatalf("opt-out exited %d: %s", code, out)
	}

	if _, err := os.Stat(filepath.Join(rootB, "proj")); err == nil {
		t.Error("proj is still in the tree after opting out")
	}

	if out, _ = runCLI(t, b, "status"); !strings.Contains(out, "opted out") {
		t.Errorf("status does not show the opt-out:\n%s", out)
	}

	if out, code = runCLI(t, b, "project", "opt-in", rootB, "proj"); code != 0 {
		t.Fatalf("opt-in exited %d: %s", code, out)
	}

	if _, err := os.Stat(filepath.Join(rootB, "proj", "f.txt")); err != nil {
		t.Errorf("proj did not come back: %v", err)
	}

	if out, code = runCLI(t, b, "project", "opt-out", "nosuch", "proj"); code == 0 {
		t.Errorf("opting out of an unknown folder succeeded: %s", out)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(20 * time.Second)

	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}

		time.Sleep(20 * time.Millisecond)
	}
}

// A folder that Syncthing still manages is refused, whether the marker is
// at its root, on a project or on an ancestor, until the marker is gone.
//
// Each case has its own daemon, started after the case's directory so
// that it is stopped before the directory is removed: the folder joined
// at the end is scanned, and a daemon still running would write .ladulas-sync
// into it while the cleanup removes it.
func TestFolderRefusedWhileSyncthingManagesIt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		marker string
	}{
		{"root", "projects/.stfolder"},
		{"project", "projects/proj/.stfolder"},
		{"ancestor", ".stfolder"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			a := daemontest.Start(t, "a")
			root := filepath.Join(base, "projects")
			marker := filepath.Join(base, filepath.FromSlash(tc.marker))

			if err := os.MkdirAll(filepath.Join(root, "proj"), 0o755); err != nil {
				t.Fatal(err)
			}

			if err := os.MkdirAll(marker, 0o755); err != nil {
				t.Fatal(err)
			}

			for _, args := range [][]string{
				{"folder", "add", root},
				{"folder", "join", "abc", root},
			} {
				out, code := runCLI(t, a, args...)
				if code == 0 || !strings.Contains(out, "syncthing still manages the folder") ||
					!strings.Contains(out, marker) {
					t.Errorf("%v exited %d: %s", args, code, out)
				}
			}

			if _, err := os.Stat(filepath.Join(root, ".ladulas-sync")); err == nil {
				t.Error("a refused folder was prepared")
			}

			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}

			if out, code := runCLI(t, a, "folder", "join", "id-"+tc.name, root); code != 0 {
				t.Errorf("folder join without the marker exited %d: %s", code, out)
			}
		})
	}
}
