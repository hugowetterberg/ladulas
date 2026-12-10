package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	"github.com/hugowetterberg/ladulas/internal/sync/rules"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TrashItem is something in the trash.
type TrashItem struct {
	ID      string    `json:"id"`
	Folder  string    `json:"folder"`
	Project string    `json:"project"`
	Path    string    `json:"path" jsonschema:"path within the project; empty for a whole project"`
	AbsPath string    `json:"abs_path,omitempty" jsonschema:"where it is restored to"`
	Kind    string    `json:"kind"`
	Size    int64     `json:"size"`
	Reason  string    `json:"reason" jsonschema:"overwritten, deleted, deleted-with-directory, opt-out, conflict-resolved or recovered"` //nolint:lll // a struct tag cannot be split across lines
	Peer    *PeerRef  `json:"peer,omitempty" jsonschema:"the peer whose change put it here; absent for a local action"`
	Trashed time.Time `json:"trashed"`
	Expires time.Time `json:"expires"`
}

// TrashList is what list_trash returns.
type TrashList struct {
	Items []TrashItem `json:"items"`
}

type trashIn struct {
	ID string `json:"id" jsonschema:"the trash item's ID, or a unique prefix of it"`
}

// RestoreResult is what restore_trash returns.
type RestoreResult struct {
	ID       string `json:"id"`
	Restored string `json:"restored" jsonschema:"the absolute path it was restored to"`
}

// PendingFile is a large file waiting for an approval.
type PendingFile struct {
	Folder  string `json:"folder"`
	Project string `json:"project"`
	Path    string `json:"path"`
	AbsPath string `json:"abs_path,omitempty"`
	Size    int64  `json:"size"`
}

// PendingList is what list_large_files returns.
type PendingList struct {
	LimitBytes int64         `json:"limit_bytes"`
	Files      []PendingFile `json:"files"`
}

type approveIn struct {
	Target

	Pattern string `json:"pattern,omitempty" jsonschema:"gitignore-syntax pattern relative to the project root, such as data/*.parquet; when empty, path must name the file, and exactly that file is approved"` //nolint:lll // a struct tag cannot be split across lines
}

func (s *Server) addTrashTools() {
	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:  "list_trash",
		Title: "List the trash",
		Description: "List what ladulas-sync moved to the trash: files a peer deleted or overwrote, " +
			"conflict versions that were replaced, opted-out projects. Items are kept for 30 days. " +
			"Optionally only for one project or path.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.listTrash)

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:  "restore_trash",
		Title: "Restore from the trash",
		Description: "Move an item from the trash back to where it was. It fails if " +
			"something is there now. The restored file syncs to every peer as a local change.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: new(false)},
	}, s.restoreTrash)

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:  "list_large_files",
		Title: "List unapproved large files",
		Description: "List files larger than the limit (100 MB by default) that are not " +
			"synced because no approval covers them.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.listLargeFiles)

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:  "approve_large_file",
		Title: "Approve large files",
		Description: "Approve large files for syncing in one project, with a gitignore-syntax " +
			"pattern (an exact path, or something like data/*.parquet). The approval covers " +
			"later versions and new files that match. It replicates to every peer and is " +
			"recorded in the rule history, where the user can undo it.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: new(false)},
	}, s.approveLargeFile)
}

func (s *Server) listTrash(
	ctx context.Context, _ *mcp.CallToolRequest, in Target,
) (*mcp.CallToolResult, TrashList, error) {
	filter, err := s.filter(ctx, in)
	if err != nil {
		return nil, TrashList{}, err
	}

	items, err := s.opts.Sync.Trash(ctx)
	if err != nil {
		return nil, TrashList{}, fmt.Errorf("list trash: %w", err)
	}

	names := s.peerNames(ctx)
	paths := s.folderPaths(ctx)
	out := TrashList{Items: []TrashItem{}}

	for _, t := range items {
		if filter.match(t.FolderID, t.Project, t.Path) {
			out.Items = append(out.Items, trashItem(t, names, paths))
		}
	}

	return nil, out, nil
}

func (s *Server) restoreTrash(
	ctx context.Context, _ *mcp.CallToolRequest, in trashIn,
) (*mcp.CallToolResult, RestoreResult, error) {
	if in.ID == "" {
		return nil, RestoreResult{}, errors.New("give a trash item ID")
	}

	items, err := s.opts.Sync.Trash(ctx)
	if err != nil {
		return nil, RestoreResult{}, fmt.Errorf("list trash: %w", err)
	}

	var found []filesync.TrashItem

	for _, t := range items {
		if t.ID == in.ID {
			found = []filesync.TrashItem{t}

			break
		}

		if strings.HasPrefix(t.ID, in.ID) {
			found = append(found, t)
		}
	}

	switch len(found) {
	case 0:
		return nil, RestoreResult{}, fmt.Errorf("no trash item %q", in.ID)
	case 1:
	default:
		return nil, RestoreResult{}, fmt.Errorf("trash ID prefix %q is ambiguous", in.ID)
	}

	t := found[0]

	err = s.opts.Sync.RestoreTrash(ctx, t.ID)
	if err != nil {
		return nil, RestoreResult{}, fmt.Errorf("restore: %w", err)
	}

	return nil, RestoreResult{
		ID:       t.ID,
		Restored: trashItem(t, nil, s.folderPaths(ctx)).AbsPath,
	}, nil
}

func trashItem(t filesync.TrashItem, names, paths map[string]string) TrashItem {
	out := TrashItem{
		ID:      t.ID,
		Folder:  t.FolderID,
		Project: t.Project,
		Path:    t.Path,
		Kind:    string(t.Kind),
		Size:    t.Size,
		Reason:  t.Reason,
		Trashed: t.Trashed,
		Expires: t.Trashed.Add(filesync.DefaultTrashRetention),
	}

	if t.Peer != "" {
		out.Peer = &PeerRef{ID: t.Peer, Name: names[t.Peer]}
	}

	if p := paths[t.FolderID]; p != "" {
		out.AbsPath = location{Project: t.Project, Rel: t.Path}.absIn(p)
	}

	return out
}

func (s *Server) listLargeFiles(
	ctx context.Context, _ *mcp.CallToolRequest, in Target,
) (*mcp.CallToolResult, PendingList, error) {
	filter, err := s.filter(ctx, in)
	if err != nil {
		return nil, PendingList{}, err
	}

	files, err := s.opts.Rules.PendingLargeFiles(ctx, filter.folderID, filter.project)
	if err != nil {
		return nil, PendingList{}, fmt.Errorf("list pending large files: %w", err)
	}

	paths := s.folderPaths(ctx)
	out := PendingList{LimitBytes: s.opts.Rules.LargeFileLimit(), Files: []PendingFile{}}

	for _, f := range files {
		if !filter.match(f.FolderID, f.Project, f.Path) {
			continue
		}

		pf := PendingFile{Folder: f.FolderID, Project: f.Project, Path: f.Path, Size: f.Size}
		if p := paths[f.FolderID]; p != "" {
			pf.AbsPath = location{Project: f.Project, Rel: f.Path}.absIn(p)
		}

		out.Files = append(out.Files, pf)
	}

	return nil, out, nil
}

func (s *Server) approveLargeFile(
	ctx context.Context, _ *mcp.CallToolRequest, in approveIn,
) (*mcp.CallToolResult, RuleInfo, error) {
	loc, err := s.resolve(ctx, in.Target)
	if err != nil {
		return nil, RuleInfo{}, err
	}

	pattern := in.Pattern
	if pattern == "" {
		if loc.Rel == "" {
			return nil, RuleInfo{}, errors.New("give a pattern, or a path naming the file to approve")
		}

		pattern = rules.ExactPattern(loc.Rel)
	}

	r, err := s.opts.Rules.AddBy(ctx, Actor, rules.Approve,
		rules.ProjectScope(loc.Folder.FolderID, loc.Project), pattern)
	if err != nil {
		return nil, RuleInfo{}, fmt.Errorf("approve: %w", err)
	}

	return nil, ruleInfo(r, s.peerNames(ctx)), nil
}
