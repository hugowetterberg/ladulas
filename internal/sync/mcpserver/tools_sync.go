package mcpserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/activity"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Peer states reported by the in-sync check.
const (
	PeerInSync     = "in-sync"
	PeerSyncing    = "syncing"
	PeerFirstScan  = "first-scan"
	PeerUnknown    = "unknown"
	PeerNotSharing = "not-sharing"
	PeerPaused     = "paused"
)

type syncStatusIn struct {
	Target

	Scan        *bool   `json:"scan,omitempty" jsonschema:"scan the project for local changes before checking (default true)"`                                                 //nolint:lll // a struct tag cannot be split across lines
	WaitSeconds float64 `json:"wait_seconds,omitempty" jsonschema:"wait up to this many seconds for every online peer to have the local versions in place; 0 reports at once"` //nolint:lll // a struct tag cannot be split across lines
}

type syncDirectoryIn struct {
	Target

	WaitSeconds float64 `json:"wait_seconds,omitempty" jsonschema:"wait up to this many seconds for every online peer to have the local versions in place; 0 reports at once"` //nolint:lll // a struct tag cannot be split across lines
}

// PeerState is how far a peer is with a project.
type PeerState struct {
	ID    string `json:"id"`
	Name  string `json:"name,omitempty"`
	State string `json:"state" jsonschema:"in-sync; syncing; first-scan (the first scan of the parent folder is still running, on this machine or the peer, and nothing syncs until it is done); unknown (the peer is offline, so its state cannot be known); not-sharing (online, but it does not take part in the project); or paused (online, but it paused the project and catches up when it resumes)"` //nolint:lll // a struct tag cannot be split across lines
	// Applied is the peer's watermark in this machine's index of the
	// project, and Target where the index is.
	Applied int64 `json:"applied"`
	Target  int64 `json:"target"`
}

// ScanSummary describes a scan a tool ran.
type ScanSummary struct {
	Dir      string   `json:"dir,omitempty"`
	Changes  int      `json:"changes"`
	Hashed   int      `json:"hashed"`
	Rejected []string `json:"rejected,omitempty"`
	Errors   []string `json:"errors,omitempty"`
}

// Demotion is a directory polled rather than watched.
type Demotion struct {
	Path      string `json:"path"`
	Reason    string `json:"reason" jsonschema:"rule, data-files or watch-limit"`
	Rule      string `json:"rule,omitempty"`
	DataFiles int    `json:"data_files,omitempty"`
}

// SyncStatus is the result of the in-sync check.
type SyncStatus struct {
	Folder     string `json:"folder"`
	FolderPath string `json:"folder_path"`
	Project    string `json:"project"`
	// InSync: this machine's first scan of the parent folder is done,
	// and every online peer that shares the project has the local
	// versions renamed into place. It does not wait for their syncfs.
	InSync bool `json:"in_sync"`
	// FirstScan: this machine's first scan of the parent folder is still
	// running, so nothing of the folder syncs yet.
	FirstScan bool `json:"first_scan,omitempty"`
	// Paused: this machine paused the project, so nothing of it syncs
	// until it resumes, and it is not in sync.
	Paused         bool         `json:"paused,omitempty"`
	AllPeersOnline bool         `json:"all_peers_online"`
	TimedOut       bool         `json:"timed_out,omitempty"`
	Scan           *ScanSummary `json:"scan,omitempty"`
	Peers          []PeerState  `json:"peers"`
	// Demoted is set by sync_directory: the demoted directories that
	// cover the directory synced, or lie inside it.
	Demoted []Demotion `json:"demoted,omitempty"`
}

// ActivateResult is what activate_project reports.
type ActivateResult struct {
	Folder  string       `json:"folder"`
	Project string       `json:"project"`
	Was     string       `json:"was,omitempty"`
	State   string       `json:"state"`
	Scan    *ScanSummary `json:"scan,omitempty"`
	Demoted []Demotion   `json:"demoted,omitempty"`
}

type activateIn struct {
	Target

	Rescan *bool `json:"rescan,omitempty" jsonschema:"scan the whole project now and wait for the scan (default true)"`
}

func (s *Server) addSyncTools() {
	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:  "sync_status",
		Title: "Check that peers are in sync",
		Description: "Check that every peer has this machine's versions of a project. " +
			"Call it when you have finished changing files. It first scans the project, " +
			"so your changes are picked up without waiting for a scheduled scan, then " +
			"reports each peer: in-sync, syncing, first-scan, unknown (offline), " +
			"not-sharing or paused. in_sync is true when every online peer that shares the " +
			"project has the files renamed into place; never while a first scan of " +
			"the parent folder runs here or on a peer, nor while this machine has paused " +
			"the project (paused is then set). With wait_seconds it waits for that.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: new(false)},
	}, s.syncStatus)

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:  "sync_directory",
		Title: "Sync a directory now",
		Description: "Scan one directory of a project now and send what changed, " +
			"instead of waiting for the next poll. Use it after changing files in a " +
			"demoted directory, which ladulas-sync polls every few minutes rather than " +
			"watches. Reports the peers as sync_status does, and the demotions that " +
			"cover the directory.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: new(false)},
	}, s.syncDirectory)

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:  "activate_project",
		Title: "Activate a project",
		Description: "Make a project active, so that it is watched for changes rather " +
			"than scanned on a schedule, and rescan it now. Use it before working in a " +
			"project ladulas-sync has let rest (inactive or dormant).",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: new(false)},
	}, s.activateProject)
}

func (s *Server) syncStatus(
	ctx context.Context, _ *mcp.CallToolRequest, in syncStatusIn,
) (*mcp.CallToolResult, SyncStatus, error) {
	loc, err := s.resolve(ctx, in.Target)
	if err != nil {
		return nil, SyncStatus{}, err
	}

	var summary *ScanSummary

	if in.Scan == nil || *in.Scan {
		summary, err = s.scan(ctx, loc.Folder, loc.Project, "")
		if err != nil {
			return nil, SyncStatus{}, err
		}
	}

	out, err := s.checkSync(ctx, loc, in.WaitSeconds)
	if err != nil {
		return nil, SyncStatus{}, err
	}

	out.Scan = summary

	return nil, out, nil
}

func (s *Server) syncDirectory(
	ctx context.Context, _ *mcp.CallToolRequest, in syncDirectoryIn,
) (*mcp.CallToolResult, SyncStatus, error) {
	loc, err := s.resolve(ctx, in.Target)
	if err != nil {
		return nil, SyncStatus{}, err
	}

	info, err := os.Lstat(loc.abs())
	if err != nil {
		return nil, SyncStatus{}, fmt.Errorf("directory: %w", err)
	}

	if !info.IsDir() {
		return nil, SyncStatus{}, fmt.Errorf("%s is not a directory", loc.abs())
	}

	summary, err := s.scan(ctx, loc.Folder, loc.Project, loc.Rel)
	if err != nil {
		return nil, SyncStatus{}, err
	}

	out, err := s.checkSync(ctx, loc, in.WaitSeconds)
	if err != nil {
		return nil, SyncStatus{}, err
	}

	out.Scan = summary

	if st, ok := s.opts.Activity.Project(loc.Folder.ID, loc.Project); ok {
		for _, d := range st.Demoted {
			if under(loc.Rel, d.Path) || under(d.Path, loc.Rel) {
				out.Demoted = append(out.Demoted, demotion(d))
			}
		}
	}

	return nil, out, nil
}

func (s *Server) activateProject(
	ctx context.Context, _ *mcp.CallToolRequest, in activateIn,
) (*mcp.CallToolResult, ActivateResult, error) {
	loc, err := s.resolve(ctx, in.Target)
	if err != nil {
		return nil, ActivateResult{}, err
	}

	// A path inside the project names the project.
	loc.Rel = ""

	info, err := os.Lstat(loc.abs())
	if err != nil {
		return nil, ActivateResult{}, fmt.Errorf("project: %w", err)
	}

	if !info.IsDir() {
		return nil, ActivateResult{}, fmt.Errorf("%s is not a project directory", loc.abs())
	}

	out := ActivateResult{Folder: loc.Folder.FolderID, Project: loc.Project}

	if st, ok := s.opts.Activity.Project(loc.Folder.ID, loc.Project); ok {
		out.Was = string(st.State)
	}

	err = s.markActive(ctx, loc.Folder, loc.Project, activity.ReasonRequest)
	if err != nil {
		return nil, ActivateResult{}, err
	}

	if in.Rescan == nil || *in.Rescan {
		out.Scan, err = s.scan(ctx, loc.Folder, loc.Project, "")
		if err != nil {
			return nil, ActivateResult{}, err
		}
	}

	if st, ok := s.opts.Activity.Project(loc.Folder.ID, loc.Project); ok {
		out.State = string(st.State)

		for _, d := range st.Demoted {
			out.Demoted = append(out.Demoted, demotion(d))
		}
	}

	return nil, out, nil
}

// markActive marks a project active, picking up a parent folder the
// activity manager has not seen yet.
func (s *Server) markActive(
	ctx context.Context, f index.Folder, project string, reason activity.Reason,
) error {
	err := s.opts.Activity.MarkActive(ctx, f.ID, project, reason)
	if errors.Is(err, index.ErrNotFound) {
		err = s.opts.Activity.SyncFolders(ctx)
		if err == nil {
			err = s.opts.Activity.MarkActive(ctx, f.ID, project, reason)
		}
	}

	if err != nil {
		return fmt.Errorf("activate %s: %w", project, err)
	}

	return nil
}

// scan scans a project, or a directory in it, and hands what it found to
// file sync and git sync at once. A scan that finds a local change is
// activity, as it is when the activity manager runs it.
func (s *Server) scan(
	ctx context.Context, f index.Folder, project, dir string,
) (*ScanSummary, error) {
	res, err := s.opts.Scanner.ScanDir(ctx, f, project, dir)
	if err != nil {
		return nil, fmt.Errorf("scan %s: %w", project, err)
	}

	s.opts.Sync.Notify()

	if s.opts.Git != nil {
		s.opts.Git.Notify()
	}

	out := ScanSummary{Dir: dir, Changes: len(res.Changes), Hashed: res.Hashed}

	for _, p := range res.Rejected {
		out.Rejected = append(out.Rejected, fmt.Sprintf("%s: %v", p.Path, p.Err))
	}

	for _, p := range res.Errors {
		out.Errors = append(out.Errors, fmt.Sprintf("%s: %v", p.Path, p.Err))
	}

	if len(res.Changes) > 0 {
		err = s.markActive(ctx, f, project, activity.ReasonLocalChange)
		if err != nil {
			s.logger.WarnContext(ctx, "mark project active after an MCP scan",
				"folder_id", f.FolderID, "project", project, "err", err)
		}
	}

	return &out, nil
}

// checkSync reports how far every peer is with a project, waiting up to
// wait seconds for the online ones to catch up.
func (s *Server) checkSync(ctx context.Context, loc location, wait float64) (SyncStatus, error) {
	out := SyncStatus{
		Folder:     loc.Folder.FolderID,
		FolderPath: loc.Folder.Path,
		Project:    loc.Project,
	}

	var (
		peers []filesync.PeerSync
		err   error
	)

	if wait > 0 {
		d := min(time.Duration(wait*float64(time.Second)), s.opts.MaxWait)

		wctx, cancel := context.WithTimeout(ctx, d)
		peers, err = s.opts.Sync.WaitInSync(wctx, loc.Folder.FolderID, loc.Project)

		cancel()

		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			out.TimedOut = true
			err = nil
		}
	} else {
		peers, err = s.opts.Sync.SyncStatus(ctx, loc.Folder.FolderID, loc.Project)
	}

	if err != nil {
		return SyncStatus{}, fmt.Errorf("sync status of %s: %w", loc.Project, err)
	}

	ready, err := s.opts.Sync.FolderReady(ctx, loc.Folder.FolderID)
	if err != nil {
		return SyncStatus{}, fmt.Errorf("first scan of %s: %w", loc.Folder.FolderID, err)
	}

	paused, err := s.opts.Sync.Paused(ctx, loc.Folder.FolderID, loc.Project)
	if err != nil {
		return SyncStatus{}, fmt.Errorf("pause of %s: %w", loc.Project, err)
	}

	names := s.peerNames(ctx)

	out.FirstScan = !ready
	out.Paused = paused
	out.InSync = ready && !paused
	out.AllPeersOnline = true
	out.Peers = []PeerState{}

	for _, p := range peers {
		ps := PeerState{ID: p.Peer, Name: names[p.Peer], Applied: p.Applied, Target: p.Target}

		switch {
		case !p.Connected:
			ps.State = PeerUnknown
			out.AllPeersOnline = false
		case p.Paused:
			ps.State = PeerPaused
		case !p.Shares:
			ps.State = PeerNotSharing
		case p.FirstScan:
			ps.State = PeerFirstScan
			out.InSync = false
		case p.InSync:
			ps.State = PeerInSync
		default:
			ps.State = PeerSyncing
			out.InSync = false
		}

		out.Peers = append(out.Peers, ps)
	}

	slices.SortFunc(out.Peers, func(a, b PeerState) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})

	return out, nil
}

// peerNames maps peer IDs to the names they announced. A failure to read
// them leaves the names out rather than failing the tool.
func (s *Server) peerNames(ctx context.Context) map[string]string {
	names := map[string]string{s.opts.Peers.ID(): s.opts.Peers.Name()}

	peers, err := s.opts.Peers.Store().List(ctx)
	if err != nil {
		s.logger.WarnContext(ctx, "list peers for their names", "err", err)

		return names
	}

	for _, p := range peers {
		names[p.ID] = p.Name
	}

	return names
}

func demotion(d scanner.Demotion) Demotion {
	return Demotion{Path: d.Path, Reason: string(d.Reason), Rule: d.Rule, DataFiles: d.DataFiles}
}
