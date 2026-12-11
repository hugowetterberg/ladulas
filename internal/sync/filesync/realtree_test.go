package filesync_test

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
)

// TestFirstSyncRealTree pairs two copies of a real parent folder, such as
// ~/Projects, at the path in LADULAS_SYNC_TEST_FIRST_SYNC_TREE, and checks that
// nothing is transferred but the files that differ. It is opt-in because
// it copies the whole tree, twice, into the test's temporary directory;
// set TMPDIR to somewhere with room. The tree itself is only read.
//
// The second copy is made from the first, so that both are identical even
// if the original changes meanwhile, as Syncthing would have kept them.
// Syncthing's .stfolder markers are removed from the copies, as they must
// be before 'ladulas sync folder join' accepts a folder. Then each copy gets a
// file of its own in the first project, and a file that differs.
func TestFirstSyncRealTree(t *testing.T) {
	src := os.Getenv("LADULAS_SYNC_TEST_FIRST_SYNC_TREE")
	if src == "" {
		t.Skip("set LADULAS_SYNC_TEST_FIRST_SYNC_TREE to a parent folder to run")
	}

	base := t.TempDir()
	rootA, rootB := filepath.Join(base, "a"), filepath.Join(base, "b")

	copyTree := func(from, to string) {
		start := time.Now()

		out, err := exec.Command("cp", "-a", from, to).CombinedOutput()
		if err != nil {
			t.Fatalf("copy %s: %v\n%s", from, err, out)
		}

		t.Logf("copied %s in %s", from, time.Since(start))
	}

	copyTree(filepath.Clean(src)+"/.", rootA)

	err := os.RemoveAll(filepath.Join(rootA, pathsafe.StateDir))
	if err != nil {
		t.Fatal(err)
	}

	markers, _ := filepath.Glob(filepath.Join(rootA, "*", ".stfolder"))
	markers = append(markers, filepath.Join(rootA, ".stfolder"))

	for _, m := range markers {
		err := os.RemoveAll(m)
		if err != nil {
			t.Fatal(err)
		}
	}

	copyTree(rootA, rootB)

	entries, err := os.ReadDir(rootA)
	if err != nil {
		t.Fatal(err)
	}

	project := ""

	for _, e := range entries {
		if e.IsDir() && pathsafe.CheckProjectName(e.Name()) == nil {
			project = e.Name()

			break
		}
	}

	if project == "" {
		t.Fatal("the tree has no project")
	}

	at := time.Now().Add(-time.Hour)

	buildTree(t, rootA, map[string]treeFile{
		project + "/ladulas-sync-first-sync-test-a.txt": {content: "only on a\n"},
		project + "/ladulas-sync-first-sync-test-differs.txt": {
			content: "a's version\n", mtime: at.Sub(firstSyncBase),
		},
	})
	buildTree(t, rootB, map[string]treeFile{
		project + "/ladulas-sync-first-sync-test-b.txt": {content: "only on b\n"},
		project + "/ladulas-sync-first-sync-test-differs.txt": {
			content: "b's version, newer\n", mtime: at.Add(time.Minute).Sub(firstSyncBase),
		},
	})

	start := time.Now()

	a := startPeerAt(t, "a", rootA, filesync.Options{})
	b := startPeerAt(t, "b", rootB, filesync.Options{})

	pairAll(t, a, b)

	// Wait for both first scans, then for both to have nothing left to
	// send, with the streams open.
	deadline := time.Now().Add(2 * time.Hour)
	lastLog := time.Now()

	for {
		done := true

		for _, p := range []*peer{a, b} {
			ready, err := p.Daemon.Sync().FolderReady(t.Context(), folderID)
			if err != nil {
				t.Fatal(err)
			}

			done = done && ready && p.connectedAndSettled(t)
		}

		if done && b.exists(project+"/ladulas-sync-first-sync-test-a.txt") &&
			a.exists(project+"/ladulas-sync-first-sync-test-b.txt") {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("the copies did not converge")
		}

		if time.Since(lastLog) > time.Minute {
			lastLog = time.Now()

			t.Logf("waiting after %s", time.Since(start).Round(time.Second))
		}

		time.Sleep(time.Second)
	}

	t.Logf("converged in %s", time.Since(start))

	sa, sb := a.Daemon.Sync().Stats(), b.Daemon.Sync().Stats()
	t.Logf("a received %d files, %d bytes; b received %d files, %d bytes",
		sa.FilesReceived.Load(), sa.BytesReceived.Load(),
		sb.FilesReceived.Load(), sb.BytesReceived.Load())

	if n := sa.FilesReceived.Load(); n != 2 {
		t.Errorf("a received %d files, want 2 (b's file and the newer version of the one that differs)", n)
	}

	if n := sb.FilesReceived.Load(); n != 1 {
		t.Errorf("b received %d files, want 1 (a's file)", n)
	}

	for _, p := range []*peer{a, b} {
		if n := p.Daemon.Git().Stats().PacksFetched.Load(); n != 0 {
			t.Errorf("%s fetched %d git packs", p.name, n)
		}
	}

	ta, tb := a.tree(), b.tree()
	if !maps.Equal(ta, tb) {
		t.Errorf("the copies differ: %s", diff("a", ta, "b", tb))
	}

	conflicts, err := a.Daemon.Sync().Conflicts(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}

	var paths []string
	for _, c := range conflicts {
		paths = append(paths, c.Project+"/"+c.Path)
	}

	slices.Sort(paths)

	if strings.Join(paths, ",") != project+"/ladulas-sync-first-sync-test-differs.txt" {
		t.Errorf("a's conflicts: %v", paths)
	}
}

// connectedAndSettled reports whether the peer has a stream with every
// peer of every project, and nothing left to send any of them.
func (p *peer) connectedAndSettled(tb testing.TB) bool {
	tb.Helper()

	ctx := tb.Context()

	projects, err := p.Daemon.Index().Projects(ctx, p.folder.ID)
	if err != nil || len(projects) == 0 {
		return false
	}

	for _, proj := range projects {
		status, err := p.Daemon.Sync().SyncStatus(ctx, folderID, proj.Name)
		if err != nil {
			return false
		}

		for _, ps := range status {
			if !ps.Connected || !ps.InSync {
				return false
			}
		}
	}

	return true
}
