package filesync_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1/peerv1connect"
	"lukechampine.com/blake3"
)

// The files and symlinks lying directly in a parent folder sync as the
// root project, both ways; directories there stay projects; reserved names
// and the default ignores never sync.
func TestRootProjectSyncs(t *testing.T) {
	a := startPeer(t, "a", firstSyncOptions)
	b := startPeer(t, "b", firstSyncOptions)

	a.write("notes.md", "a's notes\n")
	a.write("proj/f.txt", "in a project\n")
	b.write("todo.txt", "b's list\n")
	a.write(".DS_Store", "finder droppings")

	err := os.Symlink("proj", a.path("current"))
	if err != nil {
		t.Fatal(err)
	}

	pairAll(t, a, b)

	converge := func() {
		t.Helper()

		convergeExcept(t, func(rel string) bool { return rel == ".DS_Store" }, a, b)
	}

	converge()

	for _, rel := range []string{"notes.md", "todo.txt", "proj/f.txt"} {
		if !a.exists(rel) || !b.exists(rel) {
			t.Errorf("%s is not on both machines", rel)
		}
	}

	if target, err := os.Readlink(b.path("current")); err != nil || target != "proj" {
		t.Errorf("b's current: %q, %v", target, err)
	}

	if b.exists(".DS_Store") {
		t.Error(".DS_Store was synced")
	}

	// An edit and a deletion travel like any other.
	b.write("notes.md", "b's edit\n")
	a.remove("todo.txt")
	converge()

	if got := a.read("notes.md"); got != "b's edit\n" {
		t.Errorf("a's notes.md is %q", got)
	}

	if b.exists("todo.txt") {
		t.Error("todo.txt came back on b")
	}

	// Deleting every loose file leaves the folder and its projects.
	a.remove("notes.md")
	a.remove("current")
	converge()

	if !b.exists("proj/f.txt") {
		t.Error("removing the loose files took a project with them")
	}

	// Opting out of the root project is refused; pausing it is not.
	err = a.Daemon.Sync().OptOut(t.Context(), folderID, pathsafe.RootProject)
	if !errors.Is(err, filesync.ErrRootProject) {
		t.Errorf("opt out of the root project: %v", err)
	}
}

// Pausing the root project keeps the loose files on one machine.
func TestRootProjectPaused(t *testing.T) {
	a := startPeer(t, "a", firstSyncOptions)
	b := startPeer(t, "b", firstSyncOptions)

	a.write("proj/f.txt", "x\n")
	a.scan()

	err := a.Daemon.Sync().Pause(t.Context(), folderID, pathsafe.RootProject)
	if err != nil {
		t.Fatal(err)
	}

	a.write("local.txt", "stays here\n")
	pairAll(t, a, b)
	converge(t, b)

	eventually(t, "the project to reach b", func() bool { return b.exists("proj/f.txt") })

	time.Sleep(500 * time.Millisecond)

	if b.exists("local.txt") {
		t.Error("a paused root project's file reached b")
	}
}

// A name that is a loose file on one machine and a project on the other:
// the directory wins on both, and the file is kept under a conflict name.
func TestRootFileAgainstProject(t *testing.T) {
	a := startPeer(t, "a", firstSyncOptions)
	b := startPeer(t, "b", firstSyncOptions)

	a.write("notes", "a's file\n")
	b.write("notes/n.txt", "b's project\n")

	pairAll(t, a, b)

	var aside string

	eventually(t, "the file to be moved aside on a", func() bool {
		entries, err := os.ReadDir(a.root)
		if err != nil {
			return false
		}

		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "notes.conflict-") {
				aside = e.Name()
			}
		}

		return aside != ""
	})

	tree := converge(t, a, b)

	if tree["notes"] != "dir" || !strings.HasPrefix(tree["notes/n.txt"], "file ") {
		t.Errorf("notes is %q, notes/n.txt %q: the project should win", tree["notes"], tree["notes/n.txt"])
	}

	if got := b.read(aside); got != "a's file\n" {
		t.Errorf("b's %s is %q, want a's file", aside, got)
	}

	conflicts, err := a.Daemon.Sync().Conflicts(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}

	if len(conflicts) != 1 || conflicts[0].Project != pathsafe.RootProject ||
		conflicts[0].Reason != filesync.ConflictDirFile {
		t.Errorf("a's conflicts: %+v", conflicts)
	}
}

// Machines that had the same loose files before either synced them (a
// Syncthing folder, or a build from before the root project) merge them
// by hash: identical files transfer nothing, and different ones conflict.
func TestRootFirstSyncMergesByHash(t *testing.T) {
	base := t.TempDir()
	rootA, rootB := filepath.Join(base, "a"), filepath.Join(base, "b")

	buildTree(t, rootA, map[string]treeFile{
		"same.txt":    {content: "same\n"},
		"differs.txt": {content: "a's\n", mtime: time.Hour},
	})
	buildTree(t, rootB, map[string]treeFile{
		"same.txt":    {content: "same\n"},
		"differs.txt": {content: "b's\n"},
	})

	a := startPeerAt(t, "a", rootA, firstSyncOptions)
	b := startPeerAt(t, "b", rootB, firstSyncOptions)

	pairAll(t, a, b)
	converge(t, a, b)

	if got := b.read("differs.txt"); got != "a's\n" {
		t.Errorf("differs.txt is %q, want a's newer version", got)
	}

	if n := a.Daemon.Sync().Stats().FilesReceived.Load() + b.Daemon.Sync().Stats().FilesReceived.Load(); n != 1 {
		t.Errorf("%d files transferred, want 1 (differs.txt)", n)
	}

	conflicts, err := b.Daemon.Sync().Conflicts(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}

	if len(conflicts) != 1 || conflicts[0].Path != "differs.txt" {
		t.Errorf("b's conflicts: %+v", conflicts)
	}
}

// The root project's directory is the parent folder, so serving it must
// not reach through it: a peer it is shared with gets a loose file, and
// nothing inside a project or the state directory however it asks.
func TestRootServesOnlyItsOwnFiles(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})

	files := map[string]string{
		"notes.md":                  "a loose file\n",
		"proj/secret.txt":           "a project's file\n",
		".ladulas-sync/trash/x.txt": "in the state directory\n",
	}

	for p, content := range files {
		a.write(p, content)
	}

	a.scan()

	asker := daemontest.PairPhone(t, a.Instance, "asker")

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	var (
		got map[string]bool
		err error
	)

	for ctx.Err() == nil {
		got, err = askThroughRoot(ctx, asker, files)
		if err == nil {
			break
		}

		time.Sleep(20 * time.Millisecond)
	}

	if err != nil {
		t.Fatal(err)
	}

	want := map[string]bool{"notes.md": true, "proj/secret.txt": false, ".ladulas-sync/trash/x.txt": false}

	for p, w := range want {
		if got[p] != w {
			t.Errorf("%s served through the root project: %v, want %v", p, got[p], w)
		}
	}
}

// askThroughRoot opens a stream as a two-way peer that takes part in the
// root project and asks for every file whole through it, returning which
// were served with their content.
func askThroughRoot(
	ctx context.Context, asker *daemontest.Phone, files map[string]string,
) (map[string]bool, error) {
	served := make(map[string]bool)

	err := asker.Call(ctx, false, func(ctx context.Context, hc *http.Client, base string) error {
		st, err := peerv1connect.NewSyncServiceClient(hc, base).Sync(ctx)
		if err != nil {
			return err
		}

		defer func() { _ = st.CloseResponse() }()

		theirs, err := st.Receive()
		if err != nil {
			return err
		}

		listed := false

		for _, f := range theirs.GetMessage().GetHello().GetFolders() {
			listed = listed || (f.GetFolderId() == folderID && f.GetRoot() != nil)
		}

		if !listed {
			return errors.New("the root project is not listed yet")
		}

		req := &peerv1.GetFiles{RequestId: 9, FolderId: folderID, Project: pathsafe.RootProject}
		paths := make([]string, 0, len(files))

		for p, content := range files {
			sum := blake3.Sum256([]byte(content))
			req.Files = append(req.Files, &peerv1.FileRef{Path: p, Hash: sum[:]})
			paths = append(paths, p)
		}

		for _, m := range []*peerv1.SyncMessage{
			{Message: &peerv1.SyncMessage_Hello{Hello: &peerv1.SyncHello{
				IndexId: "asker-index",
				Folders: []*peerv1.FolderState{{
					FolderId: folderID,
					Root:     &peerv1.ProjectState{Name: pathsafe.RootProject},
				}},
			}}},
			{Message: &peerv1.SyncMessage_GetFiles{GetFiles: req}},
		} {
			err := st.Send(&peerv1.SyncRequest{Message: m})
			if err != nil {
				return err
			}
		}

		data := make(map[string][]byte)

		for {
			m, err := st.Receive()
			if err != nil {
				return err
			}

			batch := m.GetMessage().GetFileBatch()
			if batch == nil || batch.GetRequestId() != 9 {
				continue
			}

			for _, fd := range batch.GetFiles() {
				if fd.GetStatus() == peerv1.FileStatus_FILE_STATUS_OK {
					p := paths[fd.GetIndex()]
					data[p] = append(data[p], fd.GetData()...)
				}
			}

			if batch.GetDone() {
				break
			}
		}

		for p, content := range data {
			served[p] = string(content) == files[p]
		}

		return nil
	})

	return served, err
}
