// Package gitsync replicates git repositories between peers.
//
// A repository's .git directory is not synced as plain files. Objects
// travel as packs built by git itself, refs as logical values merged
// three ways and written through git's lock protocol, and the stash as a
// union of its reflog. The index, and the reflogs of HEAD and of
// branches, stay on each machine; config, hooks and info are left to file
// sync. See docs/git-sync.md.
package gitsync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1/peerv1connect"
)

// MinProtocol is the peer protocol version git sync needs.
const MinProtocol = 3

// UnsupportedReftable is why a repository that stores its refs in the
// reftable format is not replicated.
const UnsupportedReftable = "reftable"

// UnsupportedPaused is why a repository of a project this machine paused
// is not replicated. Peers see it as they see any other reason, and leave
// the repository alone until the project resumes.
const UnsupportedPaused = "paused"

// Defaults for Options.
const (
	DefaultPollInterval    = time.Second
	DefaultDialInterval    = 15 * time.Second
	DefaultRetryInterval   = 30 * time.Second
	DefaultCallTimeout     = time.Minute
	DefaultWorktreeTimeout = 20 * time.Second
	DefaultStaleLockAge    = 15 * time.Minute
	// fullInterval is how often every repository is read again, whether
	// or not the index has seen it change.
	fullInterval = 10 * time.Minute
)

// Options configures an Engine.
type Options struct {
	DB    *sql.DB
	Index *index.Index
	// Peers provides the peer rows, the connections to peers and this
	// machine's identity.
	Peers  *peering.Service
	Logger *slog.Logger

	// Git is the git binary. Defaults to "git", found on PATH.
	Git string

	// WaitWorktree, if set, is called before a peer's update moves the
	// checked-out branch of a repository. It returns once this machine
	// holds the peer's working-tree files up to the peer's index
	// sequence number seq, or with an error when ctx ends first; the
	// update is then put off.
	WaitWorktree func(ctx context.Context, peer, folderID, project string, seq int64) error
	// OnApplied, if set, is called after a peer's changes have been
	// written to a repository of a project.
	OnApplied func(folderID, project string)

	// PollInterval is how often the engine checks the index for changes
	// to repositories it was not told about with Notify.
	PollInterval time.Duration
	// DialInterval is how often peers without a stream are dialed.
	DialInterval time.Duration
	// RetryInterval is how often a repository that could not be synced
	// is tried again: one that is locked, or waits for its working tree.
	RetryInterval time.Duration
	// CallTimeout bounds reading a peer's refs.
	CallTimeout time.Duration
	// WorktreeTimeout is how long one attempt waits for the working
	// tree before it is put off.
	WorktreeTimeout time.Duration
	// StaleLockAge is the age from which a lock file in a repository is
	// reported as stale.
	StaleLockAge time.Duration
}

// Stats counts what the engine has done since it started.
type Stats struct {
	// RefsRead and PacksServed count calls this machine answered.
	RefsRead    atomic.Int64
	PacksServed atomic.Int64
	// Rounds counts the times a peer's refs were read, PacksFetched and
	// PackBytes the packs installed, RefUpdates the refs written,
	// Conflicts the ref conflicts found, and IndexRebuilds the indexes
	// rebuilt from HEAD.
	Rounds        atomic.Int64
	PacksFetched  atomic.Int64
	PackBytes     atomic.Int64
	RefUpdates    atomic.Int64
	Conflicts     atomic.Int64
	IndexRebuilds atomic.Int64
}

// RepoKey names a repository: the shared ID of its parent folder, its
// project, and the path of its .git directory within the project.
type RepoKey struct {
	FolderID string
	Project  string
	GitDir   string
}

func (k RepoKey) String() string {
	return k.FolderID + "/" + k.Project + "/" + k.GitDir
}

func compareKeys(a, b RepoKey) int {
	return strings.Compare(a.String(), b.String())
}

// localRepo is what the engine knows of a repository on this machine.
type localRepo struct {
	digest      []byte
	unsupported string
	// project is the project's row, and sig what the index held of the
	// repository's refs when it was last read.
	project int64
	sig     signature
}

// Engine is the git sync subsystem of a daemon.
type Engine struct {
	opts  Options
	st    *store
	ix    *index.Index
	peers *peering.Service
	log   *slog.Logger
	self  string
	stats Stats

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	wake   chan struct{}
	notify chan struct{}
	reread chan struct{}

	mu     sync.Mutex
	closed bool
	// local holds every repository of this machine that can be served.
	local map[RepoKey]localRepo
	// changed is closed and replaced whenever local changes.
	changed chan struct{}
	links   map[string]*link
	// watchers are the streams peers have open to this machine.
	watchers  map[string]map[*context.CancelFunc]struct{}
	repoLocks map[RepoKey]*sync.Mutex
	// warned holds what has been logged once already.
	warned map[string]bool
	// dirty holds the repositories that could not be read when they
	// changed, and are read again at the next retry.
	dirty map[RepoKey]bool
}

// New sets up git sync. It fails if git cannot be run.
func New(opts Options) (*Engine, error) {
	if opts.DB == nil || opts.Index == nil || opts.Peers == nil {
		return nil, errors.New("gitsync: database, index and peers are required")
	}

	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}

	if opts.Git == "" {
		opts.Git = "git"
	}

	gitPath, err := exec.LookPath(opts.Git)
	if err != nil {
		return nil, fmt.Errorf("gitsync: git is a runtime dependency: %w", err)
	}

	opts.Git = gitPath

	setDefault := func(d *time.Duration, def time.Duration) {
		if *d <= 0 {
			*d = def
		}
	}

	setDefault(&opts.PollInterval, DefaultPollInterval)
	setDefault(&opts.DialInterval, DefaultDialInterval)
	setDefault(&opts.RetryInterval, DefaultRetryInterval)
	setDefault(&opts.CallTimeout, DefaultCallTimeout)
	setDefault(&opts.WorktreeTimeout, DefaultWorktreeTimeout)
	setDefault(&opts.StaleLockAge, DefaultStaleLockAge)

	e := Engine{
		opts:      opts,
		st:        &store{db: opts.DB},
		ix:        opts.Index,
		peers:     opts.Peers,
		log:       opts.Logger,
		self:      opts.Peers.ID(),
		wake:      make(chan struct{}, 1),
		notify:    make(chan struct{}, 1),
		reread:    make(chan struct{}, 1),
		local:     make(map[RepoKey]localRepo),
		changed:   make(chan struct{}),
		links:     make(map[string]*link),
		watchers:  make(map[string]map[*context.CancelFunc]struct{}),
		repoLocks: make(map[RepoKey]*sync.Mutex),
		warned:    make(map[string]bool),
		dirty:     make(map[RepoKey]bool),
	}

	// Not derived from a caller's context: the engine lives until Close.
	e.ctx, e.cancel = context.WithCancel(context.Background())

	opts.Peers.OnForget(e.peerForgotten)

	return &e, nil
}

// Handler is the git service of the peer API. It must be mounted behind
// the peer listener's approval check.
func (e *Engine) Handler() (string, http.Handler) {
	return peerv1connect.NewGitServiceHandler(e,
		connect.WithReadMaxBytes(peering.MaxMessageBytes))
}

// Stats returns the engine's counters.
func (e *Engine) Stats() *Stats { return &e.stats }

// enter counts a goroutine or a call that Close waits for. It reports
// false when the engine is closed.
func (e *Engine) enter() bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.closed {
		return false
	}

	e.wg.Add(1)

	return true
}

// Notify tells the engine that the index has changed, so that it looks
// for changed repositories now rather than at the next poll.
func (e *Engine) Notify() {
	select {
	case e.notify <- struct{}{}:
	default:
	}
}

// ProjectChanged makes the engine read the repositories of a project
// again now, as when the project was paused or resumed: whether they are
// replicated has changed, though nothing in them has.
func (e *Engine) ProjectChanged(folderID, project string) {
	e.mu.Lock()

	for k := range e.local {
		if k.FolderID == folderID && k.Project == project {
			e.dirty[k] = true
		}
	}

	e.mu.Unlock()

	select {
	case e.reread <- struct{}{}:
	default:
	}
}

// Wake makes the engine dial peers it has no stream with, and try again
// what is waiting, now rather than at the next interval.
func (e *Engine) Wake() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// Run watches the index for changes to repositories and keeps a stream
// to every peer, until ctx is cancelled.
func (e *Engine) Run(ctx context.Context) error {
	if !e.enter() {
		return errors.New("gitsync: engine is closed")
	}

	defer e.wg.Done()

	stop := context.AfterFunc(ctx, e.cancel)
	defer stop()

	dial := time.NewTicker(e.opts.DialInterval)
	defer dial.Stop()

	poll := time.NewTicker(e.opts.PollInterval)
	defer poll.Stop()

	retry := time.NewTicker(e.opts.RetryInterval)
	defer retry.Stop()

	cursor, err := e.discover(e.ctx)
	if err != nil && e.ctx.Err() == nil {
		e.log.Warn("find git repositories", "err", err)
	}

	// Nothing is being fetched yet, so a .keep file of ladulas-sync's is one a
	// daemon that died left behind.
	for _, rp := range e.Repos() {
		r, _, err := e.resolve(e.ctx, rp.RepoKey)
		if err == nil {
			r.removeStaleKeeps()
		}
	}

	full := time.Now()

	e.rebuildPending(e.ctx)
	e.dialPeers()

	look := func() {
		next, err := e.refreshChanged(e.ctx, cursor)
		if err != nil {
			if e.ctx.Err() == nil {
				e.log.Warn("look for changed git repositories", "err", err)
			}

			return
		}

		cursor = next
	}

	for {
		select {
		case <-e.ctx.Done():
			return nil
		case <-dial.C:
			e.dialPeers()
		case <-e.wake:
			e.dialPeers()
			e.wakeLinks()
		case <-retry.C:
			e.rebuildPending(e.ctx)
			e.refreshDirty(e.ctx)

			if time.Since(full) >= fullInterval {
				full = time.Now()

				_, err := e.discover(e.ctx)
				if err != nil && e.ctx.Err() == nil {
					e.log.Warn("find git repositories", "err", err)
				}
			}

			e.wakeLinks()
		case <-poll.C:
			look()
		case <-e.notify:
			look()
		case <-e.reread:
			e.refreshDirty(e.ctx)
		}
	}
}

// Close stops every stream and waits for the engine's goroutines. The
// database must stay open until it returns.
func (e *Engine) Close() error {
	e.mu.Lock()
	e.closed = true
	e.mu.Unlock()

	e.cancel()
	e.wg.Wait()

	return nil
}

// warnOnce logs a warning the first time it is called with a key.
func (e *Engine) warnOnce(key, msg string, args ...any) {
	e.mu.Lock()
	seen := e.warned[key]
	e.warned[key] = true
	e.mu.Unlock()

	if !seen {
		e.log.Warn(msg, args...)
	}
}

// --- Repositories on this machine ------------------------------------

// errAbsent is returned for a repository whose .git directory is not
// there.
var errAbsent = errors.New("no .git directory")

// checkKey validates a repository name received from a peer.
func checkKey(k RepoKey) error {
	err := pathsafe.CheckProjectName(k.Project)
	if err != nil {
		return fmt.Errorf("check project name: %w", err)
	}

	err = pathsafe.CheckPath(k.GitDir)
	if err != nil {
		return fmt.Errorf("check repository path: %w", err)
	}

	gitDir, inside, ok := splitGitPath(k.GitDir)
	if !ok || inside != "" || gitDir != k.GitDir {
		return fmt.Errorf("%q is not a .git directory", k.GitDir)
	}

	return nil
}

// resolve finds a repository on disk. Every component of its path below
// the parent folder must be a real directory: a symlink is never
// followed, so a peer cannot point git at a directory outside the tree.
// It returns errAbsent when the .git directory, or the project, does not
// exist in a parent folder that is there; the project's row ID is
// returned whenever the project is known.
func (e *Engine) resolve(ctx context.Context, k RepoKey) (repo, int64, error) {
	err := checkKey(k)
	if err != nil {
		return repo{}, 0, err
	}

	project, folderPath, ok, err := e.st.project(ctx, k.FolderID, k.Project)
	if err != nil {
		return repo{}, 0, err
	}

	if !ok {
		return repo{}, 0, fmt.Errorf("%w: project %s is not known here", errAbsent, k.Project)
	}

	// On an unmounted disk every repository looks deleted. Unavailable is
	// not absent: what is known of the repository stands until the folder
	// is back.
	if !pathsafe.FolderPresent(folderPath) {
		return repo{}, project, fmt.Errorf("parent folder %s is not available", folderPath)
	}

	dir := filepath.Join(folderPath, k.Project)

	parts := append([]string{""}, strings.Split(k.GitDir, "/")...)
	for _, c := range parts {
		dir = filepath.Join(dir, c)

		info, err := os.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return repo{}, project, fmt.Errorf("%w: %w", errAbsent, err)
		}

		if err != nil {
			return repo{}, project, fmt.Errorf("inspect %s: %w", dir, err)
		}

		if !info.IsDir() {
			return repo{}, project, fmt.Errorf("%w: %s is not a directory", errAbsent, dir)
		}
	}

	paused, err := e.st.paused(ctx, project)
	if err != nil {
		return repo{}, project, err
	}

	return repo{git: e.opts.Git, gitDir: dir, workTree: filepath.Dir(dir), paused: paused}, project, nil
}

func (e *Engine) repoLock(k RepoKey) *sync.Mutex {
	e.mu.Lock()
	defer e.mu.Unlock()

	l := e.repoLocks[k]
	if l == nil {
		l = &sync.Mutex{}
		e.repoLocks[k] = l
	}

	return l
}

// digest summarises what is replicated of a repository. Equal digests
// mean equal refs and equal stashes.
func digest(s *snapshot) []byte {
	h := sha256.New()

	for _, name := range slices.Sorted(maps.Keys(s.refs)) {
		h.Write([]byte("ref\x00" + name + "\x00" + s.refs[name] + "\n"))
	}

	for _, oid := range slices.Sorted(maps.Keys(stashSet(s.stash))) {
		h.Write([]byte("stash\x00" + oid + "\n"))
	}

	return h.Sum(nil)
}

// discover reads every repository the index has, and returns the
// sequence number the index was at.
func (e *Engine) discover(ctx context.Context) (int64, error) {
	cursor, err := e.st.currentSeq(ctx)
	if err != nil {
		return 0, err
	}

	rows, err := e.st.repos(ctx)
	if err != nil {
		return cursor, err
	}

	for _, r := range rows {
		if ctx.Err() != nil {
			return cursor, ctx.Err()
		}

		e.refreshLocal(ctx, r.key)
	}

	return cursor, nil
}

// refreshChanged reads the repositories the index has seen change since
// the sequence number after.
func (e *Engine) refreshChanged(ctx context.Context, after int64) (int64, error) {
	cursor, err := e.st.currentSeq(ctx)
	if err != nil {
		return after, err
	}

	if cursor == after {
		return after, nil
	}

	rows, err := e.st.changedRepos(ctx, after)
	if err != nil {
		return after, err
	}

	seen := make(map[RepoKey]bool)

	for _, r := range rows {
		seen[r.key] = true

		e.refreshLocal(ctx, r.key)
	}

	// A ref that was deleted leaves a tombstone in the index, and a
	// tombstone is released as soon as every peer has it, which can be
	// before this looks. So the repositories that are known are also
	// compared by what the index has of them now.
	e.mu.Lock()
	known := maps.Clone(e.local)
	e.mu.Unlock()

	for k, st := range known {
		if seen[k] {
			continue
		}

		sig, err := e.st.repoSignature(ctx, st.project, k.GitDir)
		if err != nil {
			return after, err
		}

		if sig != st.sig {
			e.refreshLocal(ctx, k)
		}
	}

	return cursor, nil
}

// refreshDirty reads again the repositories that could not be read when
// they changed.
func (e *Engine) refreshDirty(ctx context.Context) {
	e.mu.Lock()
	dirty := slices.Collect(maps.Keys(e.dirty))
	e.mu.Unlock()

	for _, k := range dirty {
		e.refreshLocal(ctx, k)
	}
}

// refreshLocal reads a repository of this machine again and, if what is
// replicated of it has changed, tells the peers that watch. A repository
// that cannot be read keeps its state and is read again at the next
// retry.
func (e *Engine) refreshLocal(ctx context.Context, k RepoKey) {
	var (
		state   localRepo
		present bool
	)

	failed := func() {
		e.mu.Lock()
		e.dirty[k] = true
		e.mu.Unlock()
	}

	r, project, err := e.resolve(ctx, k)

	switch {
	case err == nil && r.isRepo():
		present = true
		state.project = project
		state.unsupported = r.unsupported()

		// Before the refs are read: a change after this is seen as
		// one.
		state.sig, err = e.st.repoSignature(ctx, project, k.GitDir)
		if err != nil {
			if ctx.Err() == nil {
				e.log.Warn("read index of git repository", "project", k.Project, "err", err)
			}

			failed()

			return
		}

		if state.unsupported == UnsupportedPaused {
			break
		}

		if state.unsupported != "" {
			e.warnOnce("unsupported "+k.String(),
				"git repository is not replicated: unsupported ref storage",
				"folder_id", k.FolderID, "project", k.Project, "git_dir", k.GitDir,
				"reason", state.unsupported)

			break
		}

		snap, err := r.readSnapshot(ctx)
		if err != nil {
			if ctx.Err() == nil {
				e.log.Warn("read git repository",
					"project", k.Project, "git_dir", k.GitDir, "err", err)
			}

			// Whatever was known of it stands.
			failed()

			return
		}

		state.digest = digest(snap)
	case err == nil || errors.Is(err, errAbsent):
	default:
		if ctx.Err() == nil {
			e.log.Warn("find git repository",
				"project", k.Project, "git_dir", k.GitDir, "err", err)
		}

		failed()

		return
	}

	e.mu.Lock()

	delete(e.dirty, k)

	old, had := e.local[k]
	same := had == present && bytes.Equal(old.digest, state.digest) &&
		old.unsupported == state.unsupported

	if present {
		e.local[k] = state
	} else {
		delete(e.local, k)
	}

	if !same {
		close(e.changed)
		e.changed = make(chan struct{})
	}

	e.mu.Unlock()

	if had && !present && project != 0 {
		// The repository is gone. Should one appear at the same path
		// again, it starts from nothing.
		err := e.st.dropBase(ctx, "", project, k.GitDir)
		if err != nil && ctx.Err() == nil {
			e.log.Warn("forget ref base", "project", k.Project, "err", err)
		}
	}

	if !same {
		e.log.Debug("git repository changed",
			"project", k.Project, "git_dir", k.GitDir, "present", present,
			"unsupported", state.unsupported)

		e.wakeLinks()
	}
}

// Repo describes a repository of this machine.
type Repo struct {
	RepoKey

	// Unsupported says why the repository is not replicated; empty when
	// it is.
	Unsupported string
}

// Repos lists the repositories of this machine that git sync knows.
func (e *Engine) Repos() []Repo {
	e.mu.Lock()
	defer e.mu.Unlock()

	out := make([]Repo, 0, len(e.local))
	for k, st := range e.local {
		out = append(out, Repo{RepoKey: k, Unsupported: st.unsupported})
	}

	slices.SortFunc(out, func(a, b Repo) int { return compareKeys(a.RepoKey, b.RepoKey) })

	return out
}

// Unsupported lists the repositories that are not replicated because of
// how they store their refs.
func (e *Engine) Unsupported() []Repo {
	var out []Repo

	for _, r := range e.Repos() {
		if r.Unsupported != "" {
			out = append(out, r)
		}
	}

	return out
}

// RefConflict is the loser of a ref conflict, kept under
// refs/ladulas-conflict.
type RefConflict struct {
	RepoKey

	// ConflictRef is the full name of the ref that holds the loser.
	ConflictRef string
	// Peer made the losing value, and Ref is the ref's name as it was
	// kept: the short name of a branch, or the path below refs/.
	Peer string
	Ref  string
	OID  string
}

// Conflicts lists the ref conflicts in every repository of this machine.
// A conflict is resolved by merging or rebasing, and deleting its ref.
func (e *Engine) Conflicts(ctx context.Context) ([]RefConflict, error) {
	var out []RefConflict

	for _, rp := range e.Repos() {
		if rp.Unsupported != "" {
			continue
		}

		r, _, err := e.resolve(ctx, rp.RepoKey)
		if err != nil {
			continue
		}

		snap, err := r.readSnapshot(ctx)
		if err != nil {
			return nil, err
		}

		for _, name := range slices.Sorted(maps.Keys(snap.refs)) {
			rest, ok := strings.CutPrefix(name, ConflictPrefix)
			if !ok {
				continue
			}

			peer, ref, _ := strings.Cut(rest, "/")

			out = append(out, RefConflict{
				RepoKey: rp.RepoKey, ConflictRef: name,
				Peer: PeerFromRef(peer), Ref: ref, OID: snap.refs[name],
			})
		}
	}

	return out, nil
}

// StaleLock is a lock file in a repository that has been there longer
// than a git command takes. ladulas-sync reports it and never removes it.
type StaleLock struct {
	RepoKey

	// Path is the lock file, relative to the .git directory.
	Path string
	Age  time.Duration
}

// StaleLocks looks for lock files older than Options.StaleLockAge in
// every repository of this machine.
func (e *Engine) StaleLocks(ctx context.Context) ([]StaleLock, error) {
	var out []StaleLock

	for _, rp := range e.Repos() {
		r, _, err := e.resolve(ctx, rp.RepoKey)
		if err != nil {
			continue
		}

		locks, err := r.staleLocks(e.opts.StaleLockAge)
		if err != nil {
			return nil, err
		}

		for _, l := range locks {
			l.RepoKey = rp.RepoKey
			out = append(out, l)
		}
	}

	return out, nil
}

// staleLocks finds lock files older than age: next to the files git
// locks in the .git directory, and anywhere below refs/.
func (r repo) staleLocks(age time.Duration) ([]StaleLock, error) {
	var out []StaleLock

	check := func(rel string) {
		info, err := os.Lstat(filepath.Join(r.gitDir, filepath.FromSlash(rel)))
		if err != nil || !info.Mode().IsRegular() {
			return
		}

		if old := time.Since(info.ModTime()); old >= age {
			out = append(out, StaleLock{Path: rel, Age: old})
		}
	}

	for _, name := range []string{headRef, "index", "packed-refs", "config", "shallow"} {
		check(name + ".lock")
	}

	root, err := os.OpenRoot(r.gitDir)
	if err != nil {
		return nil, fmt.Errorf("open repository: %w", err)
	}

	defer func() { _ = root.Close() }()

	var walk func(dir string) error

	walk = func(dir string) error {
		f, err := root.Open(dir)
		if err != nil {
			return nil //nolint:nilerr // gone, or not readable: nothing to report
		}

		entries, err := f.ReadDir(-1)
		_ = f.Close()

		if err != nil {
			return nil //nolint:nilerr // as above
		}

		for _, en := range entries {
			rel := path.Join(dir, en.Name())

			switch {
			case en.IsDir():
				err := walk(rel)
				if err != nil {
					return err
				}
			case path.Ext(en.Name()) == ".lock":
				check(rel)
			}
		}

		return nil
	}

	err = walk("refs")
	if err != nil {
		return nil, err
	}

	slices.SortFunc(out, func(a, b StaleLock) int { return strings.Compare(a.Path, b.Path) })

	return out, nil
}

// reportStale logs the stale locks of a repository that could not be
// written because it is locked.
func (e *Engine) reportStale(k RepoKey, r repo) {
	locks, err := r.staleLocks(e.opts.StaleLockAge)
	if err != nil {
		return
	}

	for _, l := range locks {
		e.warnOnce("stale "+k.String()+" "+l.Path,
			"stale lock in git repository; ladulas-sync does not remove it",
			"folder_id", k.FolderID, "project", k.Project, "git_dir", k.GitDir,
			"lock", l.Path, "age", l.Age.Round(time.Second))
	}
}

// rebuildPending rebuilds the index of every repository that still
// waits for it: after a crash, or because the index was locked.
func (e *Engine) rebuildPending(ctx context.Context) {
	rows, err := e.st.indexPending(ctx)
	if err != nil {
		if ctx.Err() == nil {
			e.log.Warn("list pending index rebuilds", "err", err)
		}

		return
	}

	for _, row := range rows {
		r, project, err := e.resolve(ctx, row.key)
		if errors.Is(err, errAbsent) {
			_ = e.st.clearIndexPending(ctx, row.project, row.key.GitDir)

			continue
		}

		if err != nil {
			continue
		}

		lock := e.repoLock(row.key)

		lock.Lock()
		e.rebuildIndex(ctx, row.key, r, project)
		lock.Unlock()
	}
}

// rebuildIndex rebuilds a repository's index from HEAD and clears its
// pending row. On failure the row stays, and the rebuild is tried again.
func (e *Engine) rebuildIndex(ctx context.Context, k RepoKey, r repo, project int64) {
	err := r.rebuildIndex(ctx)
	if err != nil {
		level := slog.LevelWarn

		if errors.Is(err, errLocked) {
			// Something of the user's holds the index: nothing unusual
			// unless the lock is stale.
			level = slog.LevelDebug

			e.reportStale(k, r)
		}

		if ctx.Err() == nil {
			e.log.Log(ctx, level, "rebuild git index from HEAD; will try again",
				"project", k.Project, "git_dir", k.GitDir, "err", err)
		}

		return
	}

	e.stats.IndexRebuilds.Add(1)

	err = e.st.clearIndexPending(ctx, project, k.GitDir)
	if err != nil && ctx.Err() == nil {
		e.log.Warn("clear pending index rebuild", "err", err)
	}
}
