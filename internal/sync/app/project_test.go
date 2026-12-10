package app_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/app"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

func TestProjectAt(t *testing.T) {
	report := &localv1.GetStatusResponse{Folders: []*localv1.FolderStatus{{
		FolderId: "f1", Path: "/home/hugo/Projects",
		Projects: []*localv1.ProjectStatus{{
			Name: "ladulas",
			Peers: []*localv1.ProjectPeer{
				{Name: "lazlo", Shares: true},
				{Name: "guppy", Shares: true},
				{Name: "phone", Shares: false},
			},
		}},
	}}}

	p, ok := app.ProjectAt(report, "/home/hugo/Projects/ladulas")
	if !ok || p.GetName() != "ladulas" || p.GetFolderId() != "f1" || p.GetPath() != "" {
		t.Fatalf("the project root: %v %v", p, ok)
	}

	if !slices.Equal(p.GetSyncedWith(), []string{"lazlo", "guppy"}) {
		t.Errorf("synced with %v", p.GetSyncedWith())
	}

	p, ok = app.ProjectAt(report, "/home/hugo/Projects/ladulas/vendor/thing/")
	if !ok || p.GetName() != "ladulas" || p.GetPath() != "vendor/thing" {
		t.Errorf("inside the project: %v %v", p, ok)
	}

	for _, path := range []string{"/home/hugo/Projects", "/home/hugo/Projects-old/x", "/home/hugo", "/srv/x"} {
		if p, ok := app.ProjectAt(report, path); ok {
			t.Errorf("%s resolved to %v", path, p)
		}
	}

	if p, ok := app.ProjectAt(report, "/home/hugo/Projects/newthing"); !ok || len(p.GetSyncedWith()) != 0 {
		t.Errorf("a project the status does not list yet: %v %v", p, ok)
	}
}

// ProjectOf asks a running sync process, as ladulas-sign does.
func TestProjectOf(t *testing.T) {
	inst := daemontest.Start(t, "workstation")

	root := filepath.Join(t.TempDir(), "work")
	if err := os.MkdirAll(filepath.Join(root, "proj", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}

	f, err := inst.Client.Folders.AddFolder(t.Context(), &localv1.AddFolderRequest{Path: root})
	if err != nil {
		t.Fatalf("add folder: %v", err)
	}

	b := app.NewBackend(inst.Config.SocketPath)

	p, ok, err := app.ProjectOf(t.Context(), b, filepath.Join(root, "proj", "sub"))
	if err != nil || !ok {
		t.Fatalf("ProjectOf: %v %v", ok, err)
	}

	if p.GetName() != "proj" || p.GetPath() != "sub" || p.GetFolderId() != f.GetFolder().GetFolderId() {
		t.Errorf("resolved to %v", p)
	}

	if _, ok, err := app.ProjectOf(t.Context(), b, t.TempDir()); err != nil || ok {
		t.Errorf("a path outside every folder: %v %v", ok, err)
	}

	if _, _, err := app.ProjectOf(t.Context(), app.NewBackend(filepath.Join(t.TempDir(), "none.sock")), root); err == nil {
		t.Error("no sync process is not an error")
	}

	// The broker's locator places the project by the folder's ID and its
	// name, once the sync process has seen it.
	l := app.Locator{Backend: b}
	folderID := f.GetFolder().GetFolderId()

	deadline := time.Now().Add(10 * time.Second)

	for {
		path, ok, err := l.Locate(t.Context(), folderID, "proj")
		if err != nil {
			t.Fatalf("locate: %v", err)
		}

		if ok {
			if path != filepath.Join(root, "proj") {
				t.Errorf("located at %q", path)
			}

			break
		}

		if time.Now().After(deadline) {
			t.Fatal("the project was never located")
		}

		time.Sleep(50 * time.Millisecond)
	}

	named, err := l.Named(t.Context(), "proj")
	if err != nil || !slices.Equal(named, []string{filepath.Join(root, "proj")}) {
		t.Errorf("Named: %v %v", named, err)
	}

	for _, bad := range []string{"", "..", "a/b"} {
		if _, ok, _ := l.Locate(t.Context(), folderID, bad); ok {
			t.Errorf("located %q", bad)
		}
	}
}
