package filesync_test

import (
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
)

// folderSyncAgrees reports whether FolderSyncStatus says, for every
// project of the peer's folder, what FolderReady, OptedOut and SyncStatus
// say project by project. The two are read one after the other, so a
// caller retries a disagreement until the sync state holds still.
func folderSyncAgrees(tb testing.TB, p *peer) (string, bool) {
	tb.Helper()

	ctx := tb.Context()
	sync := p.Daemon.Sync()

	fs, err := sync.FolderSyncStatus(ctx, folderID)
	must(tb, err)

	ready, err := sync.FolderReady(ctx, folderID)
	must(tb, err)

	if fs.Ready != ready {
		return fmt.Sprintf("%s: ready %v, want %v", p.name, fs.Ready, ready), false
	}

	projects, err := p.Daemon.Index().Projects(ctx, p.folder.ID)
	must(tb, err)

	if len(fs.Projects) != len(projects) {
		return fmt.Sprintf("%s: %d projects, want %d", p.name, len(fs.Projects), len(projects)), false
	}

	for _, proj := range projects {
		got, ok := fs.Projects[proj.Name]
		if !ok {
			return fmt.Sprintf("%s: project %s missing", p.name, proj.Name), false
		}

		out, err := sync.OptedOut(ctx, folderID, proj.Name)
		must(tb, err)

		peers, err := sync.SyncStatus(ctx, folderID, proj.Name)
		must(tb, err)

		want := filesync.ProjectSync{OptedOut: out, Peers: peers}

		if !reflect.DeepEqual(got, want) {
			return fmt.Sprintf("%s: project %s: %+v, want %+v", p.name, proj.Name, got, want), false
		}
	}

	return "", true
}

// requireFolderSyncAgrees waits until folderSyncAgrees holds on every
// peer, and fails the test with the last disagreement if it does not.
func requireFolderSyncAgrees(t *testing.T, what string, peers ...*peer) {
	t.Helper()

	for _, p := range peers {
		deadline := time.Now().Add(convergeTimeout)

		for {
			msg, ok := folderSyncAgrees(t, p)
			if ok {
				break
			}

			if time.Now().After(deadline) {
				t.Fatalf("%s: %s", what, msg)
			}

			time.Sleep(20 * time.Millisecond)
		}
	}
}

// FolderSyncStatus, which status reports are made of, agrees with the
// per-project FolderReady, OptedOut and SyncStatus through a first scan,
// on the scanning machine and on its peer, in sync, with a change a peer
// has not got, with a peer away, and after an opt-out.
func TestFolderSyncStatusAgrees(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	a.write("keep/file.txt", "kept")
	a.write("big/one.txt", "one")
	a.write("big/sub/two.txt", "two")
	a.scan()

	// b has projects of its own, and a first scan slow enough to be
	// caught with some of them indexed.
	rootB := filepath.Join(t.TempDir(), "tree-b")

	files := map[string]treeFile{}

	for _, proj := range []string{"b1", "b2", "b3"} {
		for i := range 15 {
			files[fmt.Sprintf("%s/f%02d.txt", proj, i)] = treeFile{content: proj}
		}
	}

	buildTree(t, rootB, files)

	b := startPeerAt(t, "b", rootB, filesync.Options{}, scanner.WithFirstScanFileRate(8))

	pairAll(t, a, b)

	eventually(t, "b to have indexed a project in its first scan", func() bool {
		projects, err := b.Daemon.Index().Projects(t.Context(), b.folder.ID)
		must(t, err)

		return len(projects) > 0
	})

	eventually(t, "a to see b in its first scan", func() bool {
		status, err := a.Daemon.Sync().SyncStatus(t.Context(), folderID, "keep")
		must(t, err)

		return len(status) == 1 && status[0].FirstScan
	})

	requireFolderSyncAgrees(t, "first scan", a, b)

	fs, err := b.Daemon.Sync().FolderSyncStatus(t.Context(), folderID)
	must(t, err)

	if fs.Ready {
		t.Fatal("b's first scan ended before it was checked; slow it down")
	}

	converge(t, a, b)
	requireFolderSyncAgrees(t, "in sync", a, b)

	// A change b has not been sent: b is away.
	b.stop()
	a.write("keep/file.txt", "changed while b was away")
	a.scan()
	requireFolderSyncAgrees(t, "b away", a)

	b.resume()
	converge(t, a, b)

	must(t, b.Daemon.Sync().OptOut(t.Context(), folderID, "big"))
	connect(a, b)
	requireFolderSyncAgrees(t, "opted out", a, b)

	fs, err = b.Daemon.Sync().FolderSyncStatus(t.Context(), folderID)
	must(t, err)

	if !fs.Projects["big"].OptedOut || fs.Projects["keep"].OptedOut {
		t.Errorf("b's opt-outs: %+v", fs.Projects)
	}
}
