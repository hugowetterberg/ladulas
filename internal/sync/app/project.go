package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// RootLabel is what the root project — the files lying directly in a parent
// folder, project "." — is called where a person reads it.
const RootLabel = "Files in the folder"

// ProjectLabel is a project's name as a person reads it: RootLabel for the
// root project, the name itself for every other.
func ProjectLabel(name string) string {
	if pathsafe.IsRoot(name) {
		return RootLabel
	}

	return name
}

// ProjectAt resolves a path on this machine to the synced project it is in
// (decision BK): the parent folder whose path holds it, and the directory
// directly inside that folder. It reports false for a path in no parent
// folder, one that is a parent folder itself, or a file lying directly in a
// parent folder (the root project's). The machines it names are
// the peers that take part in the project; an opted-out project is still
// the project, synced with nobody.
func ProjectAt(report *localv1.GetStatusResponse, path string) (*ladulasv1.SyncedProject, bool) {
	path = resolved(path)

	for _, f := range report.GetFolders() {
		root := filepath.Clean(f.GetPath())

		rel, err := filepath.Rel(root, path)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}

		name, inside, _ := strings.Cut(filepath.ToSlash(rel), "/")

		// A file lying directly in the parent folder is the root
		// project's, which is no project to a git card, a run or a chat
		// room: it names no repository and no directory of its own. A
		// directory the status does not list yet is a project all the
		// same, and so is a path that is not there.
		if inside == "" && !hasProject(f, name) && isFile(path) {
			return nil, false
		}

		out := ladulasv1.SyncedProject{Name: name, FolderId: f.GetFolderId(), Path: inside}

		for _, p := range f.GetProjects() {
			if p.GetName() != name {
				continue
			}

			for _, peer := range p.GetPeers() {
				if peer.GetShares() && peer.GetName() != "" {
					out.SyncedWith = append(out.SyncedWith, peer.GetName())
				}
			}
		}

		return &out, true
	}

	return nil, false
}

func isFile(path string) bool {
	info, err := os.Lstat(path)

	return err == nil && !info.IsDir()
}

func hasProject(f *localv1.FolderStatus, name string) bool {
	for _, p := range f.GetProjects() {
		if p.GetName() == name {
			return true
		}
	}

	return false
}

// ProjectOf asks the sync process behind b which synced project path is in,
// as ProjectAt.
func ProjectOf(ctx context.Context, b *Backend, path string) (*ladulasv1.SyncedProject, bool, error) {
	st, err := b.Session(Local).Status(ctx, false)
	if err != nil {
		return nil, false, fmt.Errorf("ask sync for its folders: %w", err)
	}

	p, ok := ProjectAt(st.Report, path)

	return p, ok, nil
}

// Locator finds synced projects on this machine for the broker (decision
// BK), asking the sync process behind it each time: a project added or a
// folder moved is seen by the next run.
type Locator struct {
	Backend *Backend
}

// Locate is where the project of that name in the parent folder with that
// shared ID is on this machine. A folder this machine has not joined, or a
// project it opted out of, is not here.
func (l Locator) Locate(ctx context.Context, folderID, name string) (string, bool, error) {
	if !projectName(name) {
		return "", false, nil
	}

	st, err := l.Backend.Session(Local).Status(ctx, false)
	if err != nil {
		return "", false, fmt.Errorf("ask sync for its folders: %w", err)
	}

	for _, f := range st.Report.GetFolders() {
		if f.GetFolderId() != folderID {
			continue
		}

		for _, p := range f.GetProjects() {
			if p.GetName() == name && p.GetState() != localv1.ProjectState_PROJECT_STATE_OPTED_OUT {
				return filepath.Join(f.GetPath(), name), true, nil
			}
		}
	}

	return "", false, nil
}

// Named lists every directory here that holds a synced project of that
// name, in any parent folder, opted-out ones left out.
func (l Locator) Named(ctx context.Context, name string) ([]string, error) {
	if !projectName(name) {
		return nil, nil
	}

	st, err := l.Backend.Session(Local).Status(ctx, false)
	if err != nil {
		return nil, fmt.Errorf("ask sync for its folders: %w", err)
	}

	var out []string

	for _, f := range st.Report.GetFolders() {
		for _, p := range f.GetProjects() {
			if p.GetName() == name && p.GetState() != localv1.ProjectState_PROJECT_STATE_OPTED_OUT {
				out = append(out, filepath.Join(f.GetPath(), name))
			}
		}
	}

	return out, nil
}

// projectName says name can be a directory directly inside a parent folder,
// so that joining it to the folder's path stays inside the folder.
func projectName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, `/\`)
}

// resolved is a path with its symlinks followed, as a parent folder's path
// is stored (FolderService resolves it when the folder is added): /tmp is
// /private/tmp on a Mac, and a project reached through a symlinked directory
// is still that project. A path that is not there stays as it was given.
func resolved(path string) string {
	path = filepath.Clean(path)

	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return path
	}

	return real
}
