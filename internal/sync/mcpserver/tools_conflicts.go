package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/conflictview"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Ways to resolve a conflict, as resolve_conflict takes them.
const (
	ResolveKeepCurrent  = "keep-current"
	ResolveRestoreLoser = "restore-loser"
	ResolveKeepBoth     = "keep-both"
)

// PeerRef is a peer by ID and name.
type PeerRef struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// ConflictInfo describes a file conflict.
type ConflictInfo struct {
	ID         string    `json:"id"`
	Folder     string    `json:"folder"`
	FolderPath string    `json:"folder_path,omitempty"`
	Project    string    `json:"project"`
	Path       string    `json:"path" jsonschema:"the file's path within the project"`
	Kind       string    `json:"kind" jsonschema:"file, dir or symlink: the kind of the losing version"`
	Reason     string    `json:"reason" jsonschema:"concurrent-edit, edit-delete (an edit beat a delete), dir-file (a directory beat a file) or local-edit (a local edit caught while a peer's version was put in place)"` //nolint:lll // a struct tag cannot be split across lines
	LoserKept  bool      `json:"loser_kept" jsonschema:"whether the losing version is kept and can be shown or restored"`
	Loser      PeerRef   `json:"loser" jsonschema:"the peer that made the losing version"`
	Winner     PeerRef   `json:"winner" jsonschema:"the peer that made the version in place"`
	Created    time.Time `json:"created"`
	Resolved   bool      `json:"resolved"`
	CurrentAbs string    `json:"current_path,omitempty" jsonschema:"absolute path of the version in place"`
}

// RefConflictInfo is the loser of a git ref conflict. It is resolved with
// an ordinary merge or rebase of ConflictRef.
type RefConflictInfo struct {
	Folder      string  `json:"folder"`
	Project     string  `json:"project"`
	GitDir      string  `json:"git_dir"`
	Ref         string  `json:"ref"`
	ConflictRef string  `json:"conflict_ref"`
	OID         string  `json:"oid"`
	Peer        PeerRef `json:"peer"`
}

type listConflictsIn struct {
	Target

	IncludeResolved bool `json:"include_resolved,omitempty" jsonschema:"also list resolved conflicts"`
}

// ConflictList is what list_conflicts returns.
type ConflictList struct {
	Conflicts    []ConflictInfo    `json:"conflicts"`
	RefConflicts []RefConflictInfo `json:"ref_conflicts" jsonschema:"git refs that lost a conflict, kept under refs/ladulas-conflict; resolve them with git merge or rebase"` //nolint:lll // a struct tag cannot be split across lines
}

type conflictIn struct {
	ID string `json:"id" jsonschema:"the conflict's ID, or a unique prefix of it"`
}

// Version describes one version of a conflicting file.
type Version = conflictview.Version

// ConflictDetail is what show_conflict returns.
type ConflictDetail struct {
	ConflictInfo

	Current Version `json:"current" jsonschema:"the version in place"`
	Loser   Version `json:"loser" jsonschema:"the losing version"`
	// Diff is a unified diff from the version in place to the loser.
	Diff      string `json:"diff,omitempty"`
	Truncated bool   `json:"truncated,omitempty" jsonschema:"a version was larger than the diff limit, and only its start was compared"` //nolint:lll // a struct tag cannot be split across lines
}

type resolveIn struct {
	ID         string `json:"id" jsonschema:"the conflict's ID, or a unique prefix of it"`
	Resolution string `json:"resolution" jsonschema:"keep-current: keep the version in place, the loser moves to the trash; restore-loser: put the loser in place, the current version moves to the trash; keep-both: write the loser next to the file for a manual merge"` //nolint:lll // a struct tag cannot be split across lines
}

// ResolveResult is what resolve_conflict returns.
type ResolveResult struct {
	ID         string `json:"id"`
	Resolution string `json:"resolution"`
	// Written is where keep-both put the loser, within the project.
	Written    string `json:"written,omitempty"`
	WrittenAbs string `json:"written_path,omitempty"`
}

func (s *Server) addConflictTools() {
	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:  "list_conflicts",
		Title: "List sync conflicts",
		Description: "List the sync conflicts on this machine, optionally for one project " +
			"or path. When two machines change a file concurrently, the newer version " +
			"stays in place and the other is kept out of the tree as the loser. Also " +
			"lists git refs that lost a conflict.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.listConflicts)

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:  "show_conflict",
		Title: "Show a conflict",
		Description: "Show both versions of a conflicting file, with a unified diff from " +
			"the version in place to the losing version.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.showConflict)

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:  "resolve_conflict",
		Title: "Resolve a conflict",
		Description: "Resolve a file conflict: keep-current keeps the version in place, " +
			"restore-loser puts the losing version in its place, keep-both writes the " +
			"loser next to the file (name.conflict-<date>-<peer>.ext) for a manual merge. " +
			"Whatever is replaced goes to the trash, and the result syncs to every peer.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: new(false)},
	}, s.resolveConflict)
}

func (s *Server) listConflicts(
	ctx context.Context, _ *mcp.CallToolRequest, in listConflictsIn,
) (*mcp.CallToolResult, ConflictList, error) {
	filter, err := s.filter(ctx, in.Target)
	if err != nil {
		return nil, ConflictList{}, err
	}

	all, err := s.opts.Sync.Conflicts(ctx, in.IncludeResolved)
	if err != nil {
		return nil, ConflictList{}, fmt.Errorf("list conflicts: %w", err)
	}

	names := s.peerNames(ctx)
	paths := s.folderPaths(ctx)

	out := ConflictList{Conflicts: []ConflictInfo{}, RefConflicts: []RefConflictInfo{}}

	for _, c := range all {
		if filter.match(c.FolderID, c.Project, c.Path) {
			out.Conflicts = append(out.Conflicts, conflictInfo(c, names, paths))
		}
	}

	if s.opts.Git != nil {
		refs, err := s.opts.Git.Conflicts(ctx)
		if err != nil {
			return nil, ConflictList{}, fmt.Errorf("list ref conflicts: %w", err)
		}

		for _, r := range refs {
			// A repository belongs to its project as a whole.
			if !filter.match(r.FolderID, r.Project, "") {
				continue
			}

			out.RefConflicts = append(out.RefConflicts, RefConflictInfo{
				Folder:      r.FolderID,
				Project:     r.Project,
				GitDir:      r.GitDir,
				Ref:         r.Ref,
				ConflictRef: r.ConflictRef,
				OID:         r.OID,
				Peer:        PeerRef{ID: r.Peer, Name: names[r.Peer]},
			})
		}
	}

	return nil, out, nil
}

func (s *Server) showConflict(
	ctx context.Context, _ *mcp.CallToolRequest, in conflictIn,
) (*mcp.CallToolResult, ConflictDetail, error) {
	c, err := s.findConflict(ctx, in.ID)
	if err != nil {
		return nil, ConflictDetail{}, err
	}

	f, err := s.folderByID(ctx, c.FolderID)
	if err != nil {
		return nil, ConflictDetail{}, err
	}

	out := ConflictDetail{
		ConflictInfo: conflictInfo(c, s.peerNames(ctx), s.folderPaths(ctx)),
	}

	detail, err := conflictview.Read(ctx, s.opts.Sync, f, c, s.opts.MaxDiffBytes)
	if err != nil {
		return nil, ConflictDetail{}, fmt.Errorf("read conflict versions: %w", err)
	}

	out.Current = detail.Current
	out.Loser = detail.Loser
	out.Diff = detail.Diff
	out.Truncated = detail.Truncated

	return nil, out, nil
}

func (s *Server) resolveConflict(
	ctx context.Context, _ *mcp.CallToolRequest, in resolveIn,
) (*mcp.CallToolResult, ResolveResult, error) {
	var how filesync.Resolution

	switch in.Resolution {
	case ResolveKeepCurrent:
		how = filesync.KeepCurrent
	case ResolveRestoreLoser:
		how = filesync.RestoreLoser
	case ResolveKeepBoth:
		how = filesync.KeepBoth
	default:
		return nil, ResolveResult{}, fmt.Errorf(
			"resolution must be %s, %s or %s", ResolveKeepCurrent, ResolveRestoreLoser, ResolveKeepBoth)
	}

	c, err := s.findConflict(ctx, in.ID)
	if err != nil {
		return nil, ResolveResult{}, err
	}

	written, err := s.opts.Sync.ResolveConflict(ctx, c.ID, how)
	if err != nil {
		return nil, ResolveResult{}, fmt.Errorf("resolve conflict: %w", err)
	}

	out := ResolveResult{ID: c.ID, Resolution: in.Resolution, Written: written}

	if written != "" {
		if f, err := s.folderByID(ctx, c.FolderID); err == nil {
			out.WrittenAbs = location{Folder: f, Project: c.Project, Rel: written}.abs()
		}
	}

	return nil, out, nil
}

// findConflict finds a conflict by its ID or a unique prefix of it.
func (s *Server) findConflict(ctx context.Context, id string) (filesync.Conflict, error) {
	if id == "" {
		return filesync.Conflict{}, errors.New("give a conflict ID")
	}

	all, err := s.opts.Sync.Conflicts(ctx, true)
	if err != nil {
		return filesync.Conflict{}, fmt.Errorf("list conflicts: %w", err)
	}

	var found []filesync.Conflict

	for _, c := range all {
		if c.ID == id {
			return c, nil
		}

		if strings.HasPrefix(c.ID, id) {
			found = append(found, c)
		}
	}

	switch len(found) {
	case 0:
		return filesync.Conflict{}, fmt.Errorf("no conflict %q", id)
	case 1:
		return found[0], nil
	default:
		return filesync.Conflict{}, fmt.Errorf("conflict ID prefix %q is ambiguous", id)
	}
}

func (s *Server) folderByID(ctx context.Context, folderID string) (index.Folder, error) {
	folders, err := s.opts.Index.Folders(ctx)
	if err != nil {
		return index.Folder{}, fmt.Errorf("list parent folders: %w", err)
	}

	return findFolder(folders, folderID)
}

func (s *Server) folderPaths(ctx context.Context) map[string]string {
	out := make(map[string]string)

	folders, err := s.opts.Index.Folders(ctx)
	if err != nil {
		return out
	}

	for _, f := range folders {
		out[f.FolderID] = f.Path
	}

	return out
}

func conflictInfo(c filesync.Conflict, names, paths map[string]string) ConflictInfo {
	info := ConflictInfo{
		ID:         c.ID,
		Folder:     c.FolderID,
		FolderPath: paths[c.FolderID],
		Project:    c.Project,
		Path:       c.Path,
		Kind:       string(c.Kind),
		Reason:     c.Reason,
		LoserKept:  c.Stored,
		Loser:      PeerRef{ID: c.LoserPeer, Name: names[c.LoserPeer]},
		Winner:     PeerRef{ID: c.WinnerPeer, Name: names[c.WinnerPeer]},
		Created:    c.Created,
		Resolved:   c.Resolved,
	}

	if p := paths[c.FolderID]; p != "" {
		info.CurrentAbs = location{Project: c.Project, Rel: c.Path}.absIn(p)
	}

	return info
}
