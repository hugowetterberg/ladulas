package broker

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// fakeProjects is a sync process that keeps one project, ladulas, in one
// parent folder.
type fakeProjects struct {
	folderID, root string
}

func (f fakeProjects) Locate(_ context.Context, folderID, name string) (string, bool, error) {
	if folderID != f.folderID || name != "ladulas" {
		return "", false, nil
	}

	return filepath.Join(f.root, name), true, nil
}

func (f fakeProjects) Named(_ context.Context, name string) ([]string, error) {
	if name != "ladulas" {
		return nil, nil
	}

	return []string{filepath.Join(f.root, name)}, nil
}

// A request's project runs in this machine's copy of it, whatever path the
// requester keeps it at, and cwd_allow can name the project (decision BK).
func TestProjectsPlaceTheWorkingDirectory(t *testing.T) {
	root := t.TempDir()
	here := filepath.Join(root, "ladulas", "internal")

	if err := os.MkdirAll(here, 0o755); err != nil {
		t.Fatal(err)
	}

	s := &Service{Projects: fakeProjects{folderID: "f1", root: root}}
	cmd := s.withProjects(t.Context(), Command{CwdAllow: []string{"project:ladulas", "project:elsewhere", "/srv"}})

	if len(cmd.CwdAllow) != 2 || cmd.CwdAllow[0] != filepath.Join(root, "ladulas") || cmd.CwdAllow[1] != "/srv" {
		t.Fatalf("cwd_allow became %v", cmd.CwdAllow)
	}

	msg := &ladulasv1.ExecRequest{
		Cwd:     "/Users/somebody/code/ladulas/internal",
		Project: &ladulasv1.SyncedProject{Name: "ladulas", FolderId: "f1", Path: "internal"},
	}

	requested := s.requestedCwd(t.Context(), msg)
	if requested != here {
		t.Fatalf("the project resolved to %q, want %q", requested, here)
	}

	cwd, err := ResolveCwd(cmd, "", requested, false)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if want, _ := filepath.EvalSymlinks(here); cwd != want {
		t.Errorf("runs in %q, want %q", cwd, want)
	}

	// A project this machine does not sync leaves the path as it was.
	msg.Project.FolderId = "f2"
	if got := s.requestedCwd(t.Context(), msg); got != msg.GetCwd() {
		t.Errorf("an unknown project resolved to %q", got)
	}

	// A path inside the project that climbs out stays at the project.
	msg.Project = &ladulasv1.SyncedProject{Name: "ladulas", FolderId: "f1", Path: "../../etc"}
	if got := s.requestedCwd(t.Context(), msg); got != filepath.Join(root, "ladulas") {
		t.Errorf("a climbing path resolved to %q", got)
	}

	// With no sync to ask, project: entries allow nothing.
	none := (&Service{}).withProjects(t.Context(), Command{CwdAllow: []string{"project:ladulas"}})
	if len(none.CwdAllow) != 0 {
		t.Errorf("without sync, cwd_allow is %v", none.CwdAllow)
	}
}
