package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
)

// Target names a project, or a file or directory in one. A tool takes
// either an absolute path, which is what an agent knows (its working
// directory), or a parent folder and a project name.
type Target struct {
	Path string `json:"path,omitempty" jsonschema:"absolute path of a project directory or of a file or directory inside one, such as your working directory"` //nolint:lll // a struct tag cannot be split across lines
	// Folder and Project are the alternative to Path.
	Folder  string `json:"folder,omitempty" jsonschema:"parent folder, by its shared ID or its absolute local path; use together with project instead of path"` //nolint:lll // a struct tag cannot be split across lines
	Project string `json:"project,omitempty" jsonschema:"project name: a directory directly inside the parent folder"`
}

func (t Target) empty() bool {
	return t.Path == "" && t.Folder == "" && t.Project == ""
}

// location is a resolved Target.
type location struct {
	Folder  index.Folder
	Project string
	// Rel is the slash-separated path within the project, "" for the
	// project itself.
	Rel string
}

func (l location) abs() string {
	return l.absIn(l.Folder.Path)
}

// absIn is the absolute path of the location in the parent folder at
// folderPath.
func (l location) absIn(folderPath string) string {
	return filepath.Join(folderPath, l.Project, filepath.FromSlash(l.Rel))
}

var errNoTarget = errors.New("give path, or folder and project")

// resolve finds the parent folder and project a Target names.
func (s *Server) resolve(ctx context.Context, t Target) (location, error) {
	folders, err := s.opts.Index.Folders(ctx)
	if err != nil {
		return location{}, fmt.Errorf("list parent folders: %w", err)
	}

	if t.Path != "" {
		if t.Folder != "" || t.Project != "" {
			return location{}, errors.New("give either path, or folder and project, not both")
		}

		return resolvePath(folders, t.Path)
	}

	if t.Folder == "" || t.Project == "" {
		return location{}, errNoTarget
	}

	f, err := findFolder(folders, t.Folder)
	if err != nil {
		return location{}, err
	}

	err = pathsafe.CheckProjectRef(t.Project)
	if err != nil {
		return location{}, fmt.Errorf("project: %w", err)
	}

	return location{Folder: f, Project: t.Project}, nil
}

// resolvePath finds the parent folder an absolute path is in. The path is
// tried as given and, failing that, with its symlinks resolved, since an
// agent's working directory may reach the tree through a link.
func resolvePath(folders []index.Folder, p string) (location, error) {
	if !filepath.IsAbs(p) {
		return location{}, fmt.Errorf("path %q is not absolute", p)
	}

	loc, err := locate(folders, filepath.Clean(p))
	if err == nil {
		return loc, nil
	}

	resolved, rerr := filepath.EvalSymlinks(p)
	if rerr != nil {
		return location{}, err
	}

	loc, rerr = locate(folders, resolved)
	if rerr != nil {
		return location{}, err
	}

	return loc, nil
}

func locate(folders []index.Folder, p string) (location, error) {
	var (
		best    index.Folder
		bestRel string
		found   bool
	)

	for _, f := range folders {
		rel, err := filepath.Rel(filepath.Clean(f.Path), p)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}

		if !found || len(f.Path) > len(best.Path) {
			best, bestRel, found = f, rel, true
		}
	}

	if !found {
		return location{}, fmt.Errorf("%s is not in a parent folder ladulas-sync syncs", p)
	}

	// The parent folder itself is the root project's directory: its
	// loose files are that project.
	if bestRel == "." {
		return location{Folder: best, Project: pathsafe.RootProject}, nil
	}

	rel := filepath.ToSlash(bestRel)
	project, rest, _ := strings.Cut(rel, "/")

	// A file lying directly in the parent folder is the root project's,
	// not a project named after it.
	if rest == "" {
		info, err := os.Lstat(p)
		if err == nil && !info.IsDir() {
			err := pathsafe.CheckRootEntry(project)
			if err != nil {
				return location{}, fmt.Errorf("%s: %w", p, err)
			}

			return location{Folder: best, Project: pathsafe.RootProject, Rel: project}, nil
		}
	}

	err := pathsafe.CheckProjectName(project)
	if err != nil {
		return location{}, fmt.Errorf("%s: %w", p, err)
	}

	if rest != "" {
		err = pathsafe.CheckPath(rest)
		if err != nil {
			return location{}, fmt.Errorf("%s: %w", p, err)
		}
	}

	return location{Folder: best, Project: project, Rel: rest}, nil
}

// findFolder finds a parent folder by its shared ID or its local path.
func findFolder(folders []index.Folder, ref string) (index.Folder, error) {
	if filepath.IsAbs(ref) {
		ref = filepath.Clean(ref)
	}

	for _, f := range folders {
		if f.FolderID == ref || filepath.Clean(f.Path) == ref {
			return f, nil
		}
	}

	return index.Folder{}, fmt.Errorf("no parent folder %q", ref)
}

// folderFilter turns an optional Target into a filter on (folder ID,
// project, path prefix) for the listing tools. An empty Target matches
// everything.
type folderFilter struct {
	any      bool
	folderID string
	project  string
	prefix   string
}

func (s *Server) filter(ctx context.Context, t Target) (folderFilter, error) {
	if t.empty() {
		return folderFilter{any: true}, nil
	}

	if t.Path == "" && t.Project == "" && t.Folder != "" {
		folders, err := s.opts.Index.Folders(ctx)
		if err != nil {
			return folderFilter{}, fmt.Errorf("list parent folders: %w", err)
		}

		f, err := findFolder(folders, t.Folder)
		if err != nil {
			return folderFilter{}, err
		}

		return folderFilter{folderID: f.FolderID}, nil
	}

	loc, err := s.resolve(ctx, t)
	if err != nil {
		return folderFilter{}, err
	}

	return folderFilter{folderID: loc.Folder.FolderID, project: loc.Project, prefix: loc.Rel}, nil
}

func (f folderFilter) match(folderID, project, p string) bool {
	if f.any {
		return true
	}

	if folderID != f.folderID || (f.project != "" && project != f.project) {
		return false
	}

	if f.prefix == "" {
		return true
	}

	return p == f.prefix || strings.HasPrefix(p, f.prefix+"/") ||
		// A whole project in the trash covers every path in it.
		p == ""
}

// under reports whether p is dir or inside it, "" being the whole
// project.
func under(p, dir string) bool {
	return dir == "" || p == dir || strings.HasPrefix(p, dir+"/")
}
