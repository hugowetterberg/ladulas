package app

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// ProjectAt resolves a path on this machine to the synced project it is in
// (decision BK): the parent folder whose path holds it, and the directory
// directly inside that folder. It reports false for a path in no parent
// folder, or one that is a parent folder itself. The machines it names are
// the peers that take part in the project; an opted-out project is still
// the project, synced with nobody.
func ProjectAt(report *localv1.GetStatusResponse, path string) (*ladulasv1.SyncedProject, bool) {
	path = filepath.Clean(path)

	for _, f := range report.GetFolders() {
		root := filepath.Clean(f.GetPath())

		rel, err := filepath.Rel(root, path)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}

		name, inside, _ := strings.Cut(filepath.ToSlash(rel), "/")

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
