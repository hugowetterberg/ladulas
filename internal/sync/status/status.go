// Package status gathers what `ladulas sync status` reports: the peers, parent
// folders and projects with their activity states, demoted directories,
// unresolved conflicts and stale locks.
package status

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/activity"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
)

// DefaultStaleLockAge is how old a lock file in a .git directory has to be
// to be reported as stale. Git holds its locks for fractions of a second.
const DefaultStaleLockAge = 10 * time.Minute

// Options tunes the collector.
type Options struct {
	// StaleLockAge defaults to DefaultStaleLockAge.
	StaleLockAge time.Duration
	// Now defaults to time.Now.
	Now func() time.Time
}

// Collector reads the state of the daemon's subsystems.
type Collector struct {
	ix       *index.Index
	activity *activity.Manager
	sync     *filesync.Engine
	peers    *peering.Service
	opts     Options
}

// New creates a collector.
func New(
	ix *index.Index, act *activity.Manager, sync *filesync.Engine,
	peers *peering.Service, opts Options,
) *Collector {
	if opts.StaleLockAge <= 0 {
		opts.StaleLockAge = DefaultStaleLockAge
	}

	if opts.Now == nil {
		opts.Now = time.Now
	}

	return &Collector{ix: ix, activity: act, sync: sync, peers: peers, opts: opts}
}

// State is the state of a project on this machine.
type State string

const (
	Active   State = "active"
	Inactive State = "inactive"
	Dormant  State = "dormant"
	OptedOut State = "opted-out"
	// Paused is a project this machine paused: it keeps its copy, but
	// sends and takes no changes for it.
	Paused State = "paused"
	// Unknown is a project in the index that the activity manager has
	// not picked up yet.
	Unknown State = "unknown"
)

// Report is the status of the daemon.
type Report struct {
	Peers     []PeerStatus
	Folders   []FolderStatus
	Conflicts []filesync.Conflict
	// PeerNames maps peer IDs to names, this machine included.
	PeerNames  map[string]string
	StaleLocks []StaleLock
}

// PeerStatus is a peer and whether it is connected.
type PeerStatus struct {
	Peer      peering.Peer
	Connected bool
}

// FolderStatus is a parent folder.
type FolderStatus struct {
	index.Folder
	// Prepared is false when the folder has no state directory
	// (pathsafe.FolderPresent).
	Prepared bool
	// FirstScan: this machine's first scan of the folder is still
	// running, so the folder takes no part in sync yet.
	FirstScan bool
	Projects  []ProjectStatus
}

// ProjectPeer is how a peer is doing with a project.
type ProjectPeer struct {
	ID        string
	Connected bool
	Shares    bool
	// FirstScan: the first scan of the project's parent folder is still
	// running, on this machine or on the peer. InSync is false then.
	FirstScan bool
	InSync    bool
	// Paused: the connected peer paused the project. Shares is false
	// then.
	Paused bool
}

// ProjectStatus is a project.
type ProjectStatus struct {
	Name          string
	State         State
	Since         time.Time
	LastActivity  time.Time
	NextScan      time.Time
	Scanned       time.Time
	Demoted       []scanner.Demotion
	Watches       int
	Peers         []ProjectPeer
	OpenConflicts int
	// Empty: the root project, which has no live entries.
	Empty bool
}

// StaleLock is a lock file that has been lying around too long.
type StaleLock struct {
	FolderID string
	Project  string
	// Path is relative to the project root.
	Path     string
	Modified time.Time
}

// Collect gathers the report.
func (c *Collector) Collect(ctx context.Context) (*Report, error) {
	return c.collect(ctx, true)
}

// CollectQuick gathers the report without looking for stale locks, which
// means walking every repository's .git directory. It is what the desktop
// app's tray polls.
func (c *Collector) CollectQuick(ctx context.Context) (*Report, error) {
	return c.collect(ctx, false)
}

func (c *Collector) collect(ctx context.Context, withLocks bool) (*Report, error) {
	rep := Report{PeerNames: map[string]string{c.peers.ID(): c.peers.Name()}}

	peers, err := c.peers.Store().List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list peers: %w", err)
	}

	for _, p := range peers {
		rep.Peers = append(rep.Peers, PeerStatus{Peer: p, Connected: c.sync.Connected(p.ID)})

		if p.Name != "" {
			rep.PeerNames[p.ID] = p.Name
		}
	}

	rep.Conflicts, err = c.sync.Conflicts(ctx, false)
	if err != nil {
		return nil, fmt.Errorf("list conflicts: %w", err)
	}

	open := make(map[[2]string]int)

	for _, cf := range rep.Conflicts {
		open[[2]string{cf.FolderID, cf.Project}]++
	}

	activities := make(map[[2]any]activity.ProjectStatus)

	for _, a := range c.activity.Projects() {
		activities[[2]any{a.Folder, a.Name}] = a
	}

	folders, err := c.ix.Folders(ctx)
	if err != nil {
		return nil, fmt.Errorf("list folders: %w", err)
	}

	for _, f := range folders {
		fst, locks, err := c.folder(ctx, f, activities, open, withLocks)
		if err != nil {
			return nil, err
		}

		rep.Folders = append(rep.Folders, fst)
		rep.StaleLocks = append(rep.StaleLocks, locks...)
	}

	return &rep, nil
}

func (c *Collector) folder(
	ctx context.Context, f index.Folder,
	activities map[[2]any]activity.ProjectStatus, open map[[2]string]int, withLocks bool,
) (FolderStatus, []StaleLock, error) {
	out := FolderStatus{Folder: f}

	out.Prepared = pathsafe.FolderPresent(f.Path)

	projects, err := c.ix.Projects(ctx, f.ID)
	if err != nil {
		return out, nil, fmt.Errorf("list projects: %w", err)
	}

	// The sync status of every project at once, read after the list so
	// that it covers each of them. Asking per project costs a lookup and
	// a few queries each, which a desktop app polling a folder of a
	// hundred projects every two seconds turns into a busy daemon.
	sync, err := c.sync.FolderSyncStatus(ctx, f.FolderID)
	if err != nil {
		return out, nil, fmt.Errorf("read sync status of %s: %w", f.FolderID, err)
	}

	out.FirstScan = !sync.Ready

	var locks []StaleLock

	for _, p := range projects {
		ps := ProjectStatus{
			Name:          p.Name,
			State:         Unknown,
			Scanned:       p.Scanned,
			OpenConflicts: open[[2]string{f.FolderID, p.Name}],
		}

		if pathsafe.IsRoot(p.Name) {
			ps.Empty, err = c.rootEmpty(ctx, p.ID)
			if err != nil {
				return out, nil, err
			}
		}

		if a, ok := activities[[2]any{f.ID, p.Name}]; ok {
			ps.State = State(a.State)
			ps.Since = a.Since
			ps.LastActivity = a.LastActivity
			ps.NextScan = a.NextScan
			ps.Demoted = a.Demoted
			ps.Watches = a.Watches
		}

		// A project removed since the list was read has no sync
		// status, and is reported as one without peers.
		pst := sync.Projects[p.Name]

		switch {
		case pst.OptedOut:
			ps.State = OptedOut
		case pst.Paused:
			// The peers are left out: nothing is exchanged with them,
			// so how far they are says nothing.
			ps.State = Paused
		default:
			ps.Peers = projectPeers(pst.Peers)

			if out.Prepared && withLocks {
				// The root project is flat: no repository, and the
				// parent folder's own .git is no project's.
				if !pathsafe.IsRoot(p.Name) {
					locks = append(locks, c.staleLocks(f, p.Name)...)
				}
			}
		}

		out.Projects = append(out.Projects, ps)
	}

	return out, locks, nil
}

func projectPeers(sync []filesync.PeerSync) []ProjectPeer {
	out := make([]ProjectPeer, 0, len(sync))

	for _, s := range sync {
		out = append(out, ProjectPeer{
			ID: s.Peer, Connected: s.Connected, Shares: s.Shares,
			FirstScan: s.FirstScan, InSync: s.InSync, Paused: s.Paused,
		})
	}

	return out
}

// staleLocks finds lock files in a project's .git directory that are older
// than the stale lock age. It only looks; a lock is never removed.
// The object store is not searched, since git does not lock there.
func (c *Collector) staleLocks(f index.Folder, project string) []StaleLock {
	parent, err := os.OpenRoot(f.Path)
	if err != nil {
		return nil
	}

	defer func() { _ = parent.Close() }()

	info, err := parent.Lstat(path.Join(project, ".git"))
	if err != nil || !info.IsDir() {
		return nil
	}

	root, err := parent.OpenRoot(path.Join(project, ".git"))
	if err != nil {
		return nil
	}

	defer func() { _ = root.Close() }()

	var out []StaleLock

	cutoff := c.opts.Now().Add(-c.opts.StaleLockAge)

	_ = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // an unreadable directory has no locks we can see
		}

		if d.IsDir() {
			if p == "objects" || p == "modules" {
				return fs.SkipDir
			}

			return nil
		}

		if !d.Type().IsRegular() || !strings.HasSuffix(p, ".lock") {
			return nil
		}

		fi, err := d.Info()
		if err != nil || fi.ModTime().After(cutoff) {
			return nil //nolint:nilerr // gone, or young enough
		}

		out = append(out, StaleLock{
			FolderID: f.FolderID,
			Project:  project,
			Path:     path.Join(".git", p),
			Modified: fi.ModTime(),
		})

		return nil
	})

	return out
}

// rootEmpty reports whether a root project has no live entries. It is flat,
// so reading its index is cheap.
func (c *Collector) rootEmpty(ctx context.Context, project int64) (bool, error) {
	entries, err := c.ix.EntriesUnder(ctx, project, "")
	if err != nil {
		return false, fmt.Errorf("read the root project's index: %w", err)
	}

	for _, e := range entries {
		if !e.Deleted {
			return false, nil
		}
	}

	return true, nil
}
