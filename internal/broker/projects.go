package broker

import (
	"context"
	"path/filepath"
	"strings"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// ProjectAllowPrefix marks a cwd_allow entry that names a synced project
// rather than a directory (decision BK): "project:ladulas" allows the
// project called ladulas, wherever this machine keeps it, in any parent
// folder.
const ProjectAllowPrefix = "project:"

// Projects is this machine's synced projects, as ladulas-sync knows them
// (decision BK). The broker resolves a requester's working directory through
// it, so a command runs in this machine's copy of the requester's project
// whatever path either machine keeps it at — docat assumed the operator kept
// checkouts at the same paths, and rewrote ~/ to make that mostly true.
type Projects interface {
	// Locate is where the project of that name in the parent folder with
	// that shared ID is on this machine.
	Locate(ctx context.Context, folderID, name string) (string, bool, error)
	// Named lists every directory here that holds a project of that name.
	Named(ctx context.Context, name string) ([]string, error)
}

// requestedCwd is the directory a request asks for on this machine: its
// project's copy here when it names one this machine syncs, and its cwd as
// it stands otherwise. A sync process that cannot be asked is a project not
// synced here.
func (s *Service) requestedCwd(ctx context.Context, msg *ladulasv1.ExecRequest) string {
	project := msg.GetProject()
	if project.GetName() == "" || s.Projects == nil {
		return msg.GetCwd()
	}

	root, ok, err := s.Projects.Locate(ctx, project.GetFolderId(), project.GetName())
	if err != nil || !ok {
		return msg.GetCwd()
	}

	inside := filepath.FromSlash(project.GetPath())
	if !filepath.IsLocal(inside) && inside != "" {
		// A path inside the project that climbs out of it is not inside it.
		return root
	}

	return filepath.Join(root, inside)
}

// withProjects is cmd with its project: entries in cwd_allow replaced by
// the directories that hold those projects here. A project this machine
// does not sync allows nothing.
func (s *Service) withProjects(ctx context.Context, cmd Command) Command {
	var allow []string

	for _, entry := range cmd.CwdAllow {
		name, isProject := strings.CutPrefix(entry, ProjectAllowPrefix)
		if !isProject {
			allow = append(allow, entry)

			continue
		}

		if s.Projects == nil || name == "" {
			continue
		}

		dirs, err := s.Projects.Named(ctx, name)
		if err != nil {
			continue
		}

		allow = append(allow, dirs...)
	}

	cmd.CwdAllow = allow

	return cmd
}
