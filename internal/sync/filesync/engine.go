// Package filesync replicates working-tree files between peers.
//
// Every entry of the index carries a version vector. Peers exchange their
// indexes over one long-lived, symmetric stream per pair, ask each other
// for the content they are missing, and apply it in an order that makes a
// crash safe: content goes to a temporary file, an intent row is committed
// before the file is swapped into place with renameat2(RENAME_EXCHANGE),
// the filesystem is flushed with one syncfs for a whole batch, and only
// then are the index rows committed. See docs/development.md.
package filesync

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"github.com/hugowetterberg/ladulas/internal/sync/history"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/internal/sync/rules"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
	"github.com/hugowetterberg/ladulas/internal/sync/treefs"
	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1/peerv1connect"
)

// MinProtocol is the peer protocol version file sync needs.
const MinProtocol = 2

// Defaults for Options.
const (
	DefaultPollInterval   = time.Second
	DefaultDialInterval   = 15 * time.Second
	DefaultFetchTimeout   = time.Minute
	DefaultTrashRetention = 30 * 24 * time.Hour
	// DefaultFirstScanProgress is how often a running first scan logs
	// its progress.
	DefaultFirstScanProgress = 30 * time.Second
	// DefaultKeepaliveInterval is how often a stream with nothing else to
	// say sends a Keepalive.
	DefaultKeepaliveInterval = 20 * time.Second
	// keepaliveMisses is how many of a peer's keepalive intervals may
	// pass without a message before its stream is taken for dead. Large
	// enough that one message of the largest size the stream carries
	// arrives inside it on a slow link.
	keepaliveMisses = 6
	// maxKeepalive caps the interval a peer's hello may ask for, so that
	// a deadline derived from it stays meaningful.
	maxKeepalive        = 10 * time.Minute
	maintenanceInterval = time.Hour
)

// Options configures an Engine.
type Options struct {
	DB    *sql.DB
	Index *index.Index
	Rules *rules.Store
	// Peers provides the peer rows, the connections to peers and this
	// machine's identity.
	Peers *peering.Service
	// Scanner, if set, is asked to look again at a directory when the
	// tree turns out to differ from the index.
	Scanner *scanner.Scanner
	Logger  *slog.Logger

	// Durability flushes a filesystem. Defaults to Syncfs.
	Durability Durability
	// Failpoint, if set, is called at each of the Fail* points of an
	// apply. An error from it stops the engine dead, without any
	// cleanup, as a crash would. For tests.
	Failpoint func(point string) error
	// BeforeFirstScan, if set, is called with a parent folder's ID before
	// its first scan, which waits for it to return. For tests, to hold a
	// first scan open.
	BeforeFirstScan func(folderID string)
	// BeforeApply, if set, is called with the peer, the parent folder's
	// ID and the project before a peer's batch of changes is applied, and
	// the apply waits for it to return. Nothing of the batch is
	// acknowledged until it does. For tests, to hold an acknowledgement
	// back.
	BeforeApply func(peer, folderID, project string)
	// OnApplied, if set, is called after a peer's changes to a project
	// have been applied: a remote change makes a project active.
	OnApplied func(folder index.Folder, project string)
	// OnPauseChanged, if set, is called after this machine paused or
	// resumed a project, so that git sync can stop or start replicating
	// its repositories.
	OnPauseChanged func(folderID, project string)
	// ExpectWrite, if set, is called with the absolute path of every
	// file or directory an apply is about to create, replace or move out
	// of a tree, including the project directory and parent directories
	// it may create. The returned function is called once the change is
	// in place. This is how the watcher tells sync's own writes from the
	// user's (see activity.Manager.ExpectWrite).
	ExpectWrite func(abs string) (done func())
	// OnHeld, if set, is called after an agent machine's update to git
	// configuration was held rather than applied (decision BJ).
	OnHeld func()
	// FoldsNames, if set, says whether a folder's volume folds names that
	// differ only in case or normalisation, instead of probing it
	// (decision BZ). For tests, which run on volumes that do not.
	FoldsNames func(folderID string) bool

	// PollInterval is how often the engine checks the index for local
	// changes it was not told about with Notify.
	PollInterval time.Duration
	// DialInterval is how often peers without a stream are dialed.
	DialInterval time.Duration
	// FetchTimeout is how long a peer may take to answer.
	FetchTimeout time.Duration
	// SmallFileLimit is the size from which files are chunked.
	SmallFileLimit int64
	// Chunking bounds the chunks of large files.
	Chunking ChunkParams
	// TrashRetention is how long the trash keeps an item.
	TrashRetention time.Duration
	// FirstScanProgress is how often a running first scan logs its
	// progress.
	FirstScanProgress time.Duration
	// KeepaliveInterval is how often a stream sends a Keepalive when it
	// has nothing else to send. A peer that announced keepalives and is
	// silent for keepaliveMisses of its intervals has its stream ended.
	KeepaliveInterval time.Duration

	// RulePosition, if set, returns this machine's rule index and how far
	// it goes, which a seeding peer waits to have followed before its
	// mirror pass (RoundDone).
	RulePosition func(ctx context.Context) (indexID string, seq int64, err error)
	// RulesReached, if set, reports whether this machine has followed a
	// peer's rules up to a position the peer gave in a RoundDone. Without
	// it the mirror pass does not wait for rules.
	RulesReached func(ctx context.Context, peer, indexID string, seq int64) (bool, error)
}

// Stats counts what the engine has transferred since it started.
type Stats struct {
	FilesSent     atomic.Int64
	BytesSent     atomic.Int64
	FilesReceived atomic.Int64
	BytesReceived atomic.Int64
	// BytesReused were copied from the old local version of a large
	// file instead of being transferred.
	BytesReused atomic.Int64
	// BytesResumed were already there from an interrupted transfer.
	BytesResumed atomic.Int64
}

// Engine is the file sync subsystem of a daemon.
type Engine struct {
	opts  Options
	st    *store
	ix    *index.Index
	rules *rules.Store
	peers *peering.Service
	log   *slog.Logger
	self  string
	// folds remembers, per folder, whether its volume folds names
	// (casefold.go).
	foldMu sync.Mutex
	folds  map[string]bool
	dq     *durabilityQueue
	stats  Stats

	indexID string

	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	crashed atomic.Bool
	wake    chan struct{}

	mu       sync.Mutex
	closed   bool
	sessions map[string]*session
	locks    map[int64]*sync.Mutex
	floors   map[int64]int64
	// firstScans holds the parent folders whose first scan is running.
	firstScans map[int64]bool
	// redialed is when each peer was last dialed at once after an open
	// stream with it ended.
	redialed map[string]time.Time
	// applied holds the stat of every path that is in place but whose
	// index row is not committed yet.
	applied map[appliedKey]treefs.Stat
	// progress is closed and replaced whenever a peer acknowledges
	// something or a stream opens or closes.
	progress chan struct{}
	// changed is closed and replaced on progress and on Notify.
	changed chan struct{}
	// xfers holds the transfers not yet written to sync_transfer.
	xfers *transferLog
	// seedWaiting says, by parent folder row, what a seed that has had
	// its first round is waiting for.
	seedWaiting map[int64]string
}

type appliedKey struct {
	project int64
	path    string
}

// New creates the engine. Call Recover before Run.
func New(ctx context.Context, opts Options) (*Engine, error) {
	if opts.DB == nil || opts.Index == nil || opts.Rules == nil || opts.Peers == nil {
		return nil, errors.New("filesync: database, index, rules and peers are required")
	}

	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}

	if opts.Durability == nil {
		opts.Durability = Syncfs{}
	}

	if opts.PollInterval <= 0 {
		opts.PollInterval = DefaultPollInterval
	}

	if opts.DialInterval <= 0 {
		opts.DialInterval = DefaultDialInterval
	}

	if opts.FetchTimeout <= 0 {
		opts.FetchTimeout = DefaultFetchTimeout
	}

	if opts.FirstScanProgress <= 0 {
		opts.FirstScanProgress = DefaultFirstScanProgress
	}

	if opts.KeepaliveInterval <= 0 {
		opts.KeepaliveInterval = DefaultKeepaliveInterval
	}

	if opts.SmallFileLimit <= 0 {
		opts.SmallFileLimit = DefaultSmallFileLimit
	}

	if opts.Chunking == (ChunkParams{}) {
		opts.Chunking = DefaultChunkParams
	}

	if opts.TrashRetention <= 0 {
		opts.TrashRetention = DefaultTrashRetention
	}

	self := opts.Peers.ID()

	e := Engine{
		opts:        opts,
		st:          &store{db: opts.DB, self: self},
		ix:          opts.Index,
		rules:       opts.Rules,
		peers:       opts.Peers,
		log:         opts.Logger,
		self:        self,
		dq:          newDurabilityQueue(opts.Durability),
		wake:        make(chan struct{}, 1),
		sessions:    make(map[string]*session),
		locks:       make(map[int64]*sync.Mutex),
		floors:      make(map[int64]int64),
		firstScans:  make(map[int64]bool),
		seedWaiting: make(map[int64]string),
		redialed:    make(map[string]time.Time),
		applied:     make(map[appliedKey]treefs.Stat),
		progress:    make(chan struct{}),
		changed:     make(chan struct{}),
		xfers:       newTransferLog(),
	}

	// Not derived from ctx: the engine lives until Close.
	e.ctx, e.cancel = context.WithCancel(context.Background())

	var err error

	e.indexID, err = e.st.indexID(ctx)
	if err != nil {
		return nil, err
	}

	opts.Peers.OnForget(e.peerForgotten)

	return &e, nil
}

// Handler is the sync service of the peer API. It must be mounted behind
// the peer listener's approval check.
func (e *Engine) Handler() (string, http.Handler) {
	return peerv1connect.NewSyncServiceHandler(e,
		connect.WithReadMaxBytes(peering.MaxMessageBytes))
}

// Stats returns the engine's transfer counters.
func (e *Engine) Stats() *Stats { return &e.stats }

// enter counts a goroutine that Close waits for. It reports false when
// the engine is closed.
func (e *Engine) enter() bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.closed {
		return false
	}

	e.wg.Add(1)

	return true
}

// goTracked runs fn on a goroutine that Close waits for.
func (e *Engine) goTracked(fn func()) {
	if !e.enter() {
		return
	}

	go func() {
		defer e.wg.Done()

		fn()
	}()
}

// Sync implements the peer API's SyncService: a peer opened a stream.
func (e *Engine) Sync(
	ctx context.Context, st *connect.BidiStream[peerv1.SyncRequest, peerv1.SyncResponse],
) error {
	caller, ok := peering.CallerFromContext(ctx)
	if !ok {
		return connect.NewError(connect.CodeUnauthenticated, errors.New("no caller identity"))
	}

	if !e.enter() {
		return connect.NewError(connect.CodeUnavailable, errors.New("shutting down"))
	}

	defer e.wg.Done()

	s := e.newSession(caller.ID, false)
	s.stream = serverStream{s: st}

	// The stream ends with the request.
	stop := context.AfterFunc(ctx, func() { s.fail(context.Cause(ctx)) })
	defer stop()

	if !e.register(s) {
		s.cancel(nil)

		return connect.NewError(connect.CodeAborted,
			errors.New("a stream with this peer is already open"))
	}

	defer e.unregister(s)

	err := s.run()

	e.log.Info("sync stream closed", "peer", s.peer, "dialed", false, "err", err)

	if err == nil || errors.Is(err, context.Canceled) {
		return nil
	}

	return connect.NewError(connect.CodeAborted, err)
}

// register makes s the stream with its peer. Two peers can dial each
// other at the same moment; the stream dialed by the smaller ID wins.
func (e *Engine) register(s *session) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.closed || e.crashed.Load() {
		return false
	}

	old := e.sessions[s.peer]
	if old != nil {
		if s.dialed || (old.dialed && e.self < s.peer) {
			return false
		}

		old.cancel(errReplaced)
	}

	e.sessions[s.peer] = s

	return true
}

func (e *Engine) unregister(s *session) {
	e.mu.Lock()

	if e.sessions[s.peer] == s {
		delete(e.sessions, s.peer)
	}

	e.mu.Unlock()

	e.progressed()
}

// peerShares reports whether a stream with the peer is open, whether the
// peer takes part in the project, whether it paused the project, and
// whether it said in its hello that
// its first scan of the project's parent folder is still running. A peer
// in its first scan takes part, as far as this machine can tell: its hello
// lists none of the folder's projects, so not its opt-outs either.
func (e *Engine) peerShares(peer string, ref projectRef) (connected, shares, paused, firstScan bool) {
	e.mu.Lock()
	defer e.mu.Unlock()

	s := e.sessions[peer]
	if s == nil || !s.established.Load() {
		return false, false, false, false
	}

	if s.remoteFirstScan[ref.Folder.FolderID] {
		return true, true, false, true
	}

	state := s.remote[projectKey{ref.Folder.FolderID, ref.Project.Name}]
	has := s.remoteFolders[ref.Folder.FolderID] && !state.GetOptedOut()

	// The root project is shared only with a peer whose hello listed it.
	if pathsafe.IsRoot(ref.Project.Name) {
		has = has && s.remoteRoot[ref.Folder.FolderID]
	}

	return true, has && !state.GetPaused(), has && state.GetPaused(), false
}

// progressed wakes everything that waits for the sync state to change.
func (e *Engine) progressed() {
	e.mu.Lock()
	close(e.progress)
	e.progress = make(chan struct{})
	e.changedLocked()
	e.mu.Unlock()
}

// Notify tells the engine that the index changed: local changes are
// stamped with a version and announced to every peer. Without it, the
// engine notices by itself within the poll interval.
func (e *Engine) Notify() {
	e.mu.Lock()
	defer e.mu.Unlock()

	for _, s := range e.sessions {
		select {
		case s.notify <- struct{}{}:
		default:
		}
	}

	// The index changed, so may the sync state.
	e.changedLocked()
}

// Changed returns a channel that is closed at the next change that may
// move the sync state: the index changed, a peer acknowledged something,
// or a stream opened or closed. It is apart from what WaitInSync waits
// on, which wakes only on progress.
func (e *Engine) Changed() <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.changed
}

// signalChanged wakes whoever waits on Changed.
func (e *Engine) signalChanged() {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.changedLocked()
}

// changedLocked wakes whoever waits on Changed. e.mu must be held.
func (e *Engine) changedLocked() {
	close(e.changed)
	e.changed = make(chan struct{})
}

// Wake makes the engine dial peers it has no stream with now, rather than
// at the next interval.
func (e *Engine) Wake() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// Run dials peers and watches the index until ctx is cancelled.
func (e *Engine) Run(ctx context.Context) error {
	if !e.enter() {
		return errors.New("filesync: engine is closed")
	}

	defer e.wg.Done()

	stop := context.AfterFunc(ctx, e.cancel)
	defer stop()

	dial := time.NewTicker(e.opts.DialInterval)
	defer dial.Stop()

	poll := time.NewTicker(e.opts.PollInterval)
	defer poll.Stop()

	maintain := time.NewTicker(maintenanceInterval)
	defer maintain.Stop()

	flush := time.NewTicker(transferFlushInterval)
	defer flush.Stop()

	e.maintain(e.ctx)
	e.startFirstScans()
	e.dialPeers()

	var lastSeq int64

	for {
		select {
		case <-e.ctx.Done():
			// Stopped by a failpoint: stay down, as a daemon whose
			// engine is gone, until the daemon itself stops.
			<-ctx.Done()

			return nil
		case <-dial.C:
			e.startFirstScans()
			e.dialPeers()
		case <-e.wake:
			e.startFirstScans()
			e.dialPeers()
		case <-maintain.C:
			e.maintain(e.ctx)
		case <-flush.C:
			err := e.flushTransfers(e.ctx)
			if err != nil && e.ctx.Err() == nil {
				e.log.Warn("record transfers", "err", err)
			}
		case <-poll.C:
			seq, err := e.st.currentSeq(e.ctx)
			if err == nil && seq != lastSeq {
				lastSeq = seq

				e.Notify()
			}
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
	e.dq.Close()

	// What moved since the last write, while the database is still open.
	err := e.flushTransfers(context.Background())
	if err != nil {
		e.log.Warn("record transfers", "err", err)
	}

	return nil
}

// failpoint stops the engine dead if the test's hook says so.
func (e *Engine) failpoint(point string) error {
	if e.opts.Failpoint == nil {
		return nil
	}

	err := e.opts.Failpoint(point)
	if err == nil {
		return nil
	}

	e.crashed.Store(true)
	e.cancel()

	e.log.Warn("stopped at failpoint", "point", point)

	return fmt.Errorf("%w: %s: %w", ErrCrashed, point, err)
}

// Crashed reports whether a failpoint has stopped the engine.
func (e *Engine) Crashed() bool {
	return e.crashed.Load()
}

func (e *Engine) dialPeers() {
	peers, err := e.peers.Store().List(e.ctx)
	if err != nil {
		if e.ctx.Err() == nil {
			e.log.Warn("list peers", "err", err)
		}

		return
	}

	for _, p := range peers {
		if p.State() != peering.StatePaired || p.ProtocolVersion < MinProtocol {
			continue
		}

		e.mu.Lock()
		_, have := e.sessions[p.ID]
		e.mu.Unlock()

		if have {
			continue
		}

		e.goTracked(func() { e.dial(p) })
	}
}

// dial opens a stream to a peer on the first address that works.
func (e *Engine) dial(p peering.Peer) {
	for _, addr := range p.DialOrder() {
		s := e.newSession(p.ID, true)

		if !e.register(s) {
			s.cancel(nil)

			return
		}

		hc := e.peers.StreamClient(p.ID)
		client := peerv1connect.NewSyncServiceClient(hc, peering.BaseURL(addr),
			connect.WithReadMaxBytes(peering.MaxMessageBytes))

		st, err := client.Sync(s.ctx)
		if err == nil {
			s.stream = clientStream{s: st}
			err = s.run()
		} else {
			s.cancel(err)
		}

		e.unregister(s)
		hc.CloseIdleConnections()

		established := s.established.Load()

		if e.ctx.Err() != nil {
			return
		}

		level := slog.LevelDebug
		if established {
			level = slog.LevelInfo
		}

		e.log.Log(e.ctx, level, "sync stream closed",
			"peer", p.ID, "address", addr, "dialed", true, "err", err)

		if established {
			// The stream worked until now. Either side may have
			// closed it to open it again with a new hello, as at the
			// end of a first scan or after an opt-out, so dial again
			// now rather than at the next interval.
			if e.redialNow(p.ID) {
				e.Wake()
			}

			return
		}

		if errors.Is(err, errReplaced) {
			return
		}

		if connect.CodeOf(err) == connect.CodeAborted {
			// The peer has a stream with us already. That is a race
			// with its own dial, settled once; refused again at every
			// interval, it is a stream the peer still holds and this
			// machine does not, which the peer's keepalive deadline
			// ends. Logged so that the wait is visible.
			e.log.Info("peer refused the stream", "peer", p.ID, "address", addr, "err", err)

			return
		}
	}
}

// redialNow reports whether a peer whose open stream ended may be dialed
// again at once: at most once per dial interval, so that a peer that
// closes every stream it accepts is not dialed in a tight loop.
func (e *Engine) redialNow(peer string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	now := time.Now()

	if last, ok := e.redialed[peer]; ok && now.Sub(last) < e.opts.DialInterval {
		return false
	}

	e.redialed[peer] = now

	return true
}

// peerForgotten ends the stream with a peer that was forgotten. Its
// watermark rows went with its peer row, which releases the tombstones
// that were waiting for it.
func (e *Engine) peerForgotten(id string) {
	e.mu.Lock()
	s := e.sessions[id]
	e.mu.Unlock()

	if s != nil {
		s.fail(errors.New("peer was forgotten"))
	}

	e.goTracked(func() { e.releaseAll(e.ctx) })
}

// closeSessions ends every stream. They are dialed again with a fresh
// hello, which is how a change such as an opt-out reaches the peers.
func (e *Engine) closeSessions(reason string) {
	e.mu.Lock()

	for _, s := range e.sessions {
		s.fail(errors.New(reason))
	}

	e.mu.Unlock()

	e.Wake()
}

func (e *Engine) projectLock(id int64) *sync.Mutex {
	e.mu.Lock()
	defer e.mu.Unlock()

	l := e.locks[id]
	if l == nil {
		l = &sync.Mutex{}
		e.locks[id] = l
	}

	return l
}

// stampProject gives the project's local changes their versions.
func (e *Engine) stampProject(ctx context.Context, project int64) error {
	e.mu.Lock()
	floor := e.floors[project]
	e.mu.Unlock()

	next, err := e.st.stamp(ctx, project, floor)
	if err != nil {
		return err
	}

	e.mu.Lock()
	e.floors[project] = max(e.floors[project], next)
	e.mu.Unlock()

	return nil
}

// folder finds a parent folder by its shared ID.
func (e *Engine) folder(ctx context.Context, folderID string) (index.Folder, bool, error) {
	folders, err := e.ix.Folders(ctx)
	if err != nil {
		return index.Folder{}, false, err //nolint:wrapcheck // already descriptive
	}

	for _, f := range folders {
		if f.FolderID == folderID {
			return f, true, nil
		}
	}

	return index.Folder{}, false, nil
}

// lookup finds an existing project by folder ID and name.
func (e *Engine) lookup(ctx context.Context, folderID, name string) (projectRef, bool, error) {
	f, ok, err := e.folder(ctx, folderID)
	if err != nil || !ok {
		return projectRef{}, false, err
	}

	projects, err := e.ix.Projects(ctx, f.ID)
	if err != nil {
		return projectRef{}, false, err //nolint:wrapcheck // already descriptive
	}

	for _, p := range projects {
		if p.Name == name {
			return projectRef{Folder: f, Project: p}, true, nil
		}
	}

	return projectRef{}, false, nil
}

// rescan asks the scanner to look at a directory of a project again, in
// the background, and announces what it finds.
func (e *Engine) rescan(_ context.Context, ref projectRef, dir string) {
	if e.opts.Scanner == nil {
		return
	}

	e.goTracked(func() {
		_, err := e.opts.Scanner.ScanDir(e.ctx, ref.Folder, ref.Project.Name, dir)
		if err != nil {
			if e.ctx.Err() == nil {
				e.log.Warn("rescan failed", "project", ref.Project.Name, "dir", dir, "err", err)
			}

			return
		}

		e.Notify()
	})
}

func (e *Engine) noteApplied(ref projectRef, a *action) {
	if a.remote.Deleted {
		return
	}

	e.mu.Lock()
	e.applied[appliedKey{ref.Project.ID, a.remote.Path}] = a.stat
	e.mu.Unlock()
}

func (e *Engine) forgetApplied(ref projectRef, acts []*action) {
	e.mu.Lock()

	for _, a := range acts {
		delete(e.applied, appliedKey{ref.Project.ID, a.remote.Path})
	}

	e.mu.Unlock()
}

// RecentlyApplied returns the stat sync left a path with when it moved a
// peer's version into place, while the index row for it is not committed
// yet. Afterwards the index row has the same stat. A watcher drops events
// whose stat matches either: they are sync's own writes.
func (e *Engine) RecentlyApplied(ctx context.Context, folderID, project, path string) (treefs.Stat, bool) {
	ref, ok, err := e.lookup(ctx, folderID, project)
	if err != nil || !ok {
		return treefs.Stat{}, false
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	st, ok := e.applied[appliedKey{ref.Project.ID, path}]

	return st, ok
}

// maintain runs the periodic chores: expiring the trash, releasing
// tombstones and pruning the chunk index.
func (e *Engine) maintain(ctx context.Context) {
	err := e.PurgeTrash(ctx, time.Now().Add(-e.opts.TrashRetention))
	if err != nil && ctx.Err() == nil {
		e.log.Warn("purge trash", "err", err)
	}

	e.releaseAll(ctx)

	_, err = history.NewStore(e.opts.DB).Prune(ctx, time.Now().Add(-history.Retention))
	if err != nil && ctx.Err() == nil {
		e.log.Warn("prune history", "err", err)
	}

	err = e.st.pruneChunks(ctx)
	if err != nil && ctx.Err() == nil {
		e.log.Warn("prune chunk index", "err", err)
	}

	err = e.pruneTransfers(ctx)
	if err != nil && ctx.Err() == nil {
		e.log.Warn("prune transfers", "err", err)
	}
}

// releaseAll releases the tombstones of every project that no peer waits
// for any more.
func (e *Engine) releaseAll(ctx context.Context) {
	folders, err := e.ix.Folders(ctx)
	if err != nil {
		return
	}

	for _, f := range folders {
		projects, err := e.ix.Projects(ctx, f.ID)
		if err != nil {
			return
		}

		for _, p := range projects {
			err := e.stampProject(ctx, p.ID)
			if err == nil {
				err = e.st.releaseTombstones(ctx, p.ID)
			}

			if err != nil && ctx.Err() == nil {
				e.log.Warn("release tombstones", "project", p.Name, "err", err)
			}
		}
	}
}

// PeerSync is how far a peer is with a project.
type PeerSync struct {
	Peer string
	// Connected reports whether a stream with the peer is open. The
	// state of a peer that is not connected is unknown.
	Connected bool
	// Shares reports whether the connected peer takes part in the
	// project: it has the parent folder and has not opted out.
	Shares bool
	// FirstScan: the peer is connected and shares the project, but the
	// first scan of the project's parent folder is still running, on this
	// machine or on the peer. Nothing is synced for the folder until both
	// are done (see firstsync.go), so the peer is not in sync.
	FirstScan bool
	// Paused: the peer is connected and has the parent folder, but paused
	// the project. It does not share it until it resumes.
	Paused bool
	// InSync: the peer is connected and has every local version renamed
	// into place. It does not wait for the peer's syncfs, and is never
	// set during a first scan.
	InSync bool
	// Applied and Durable are the peer's watermarks in this machine's
	// index of the project, and Target is where the index is.
	Applied int64
	Durable int64
	Target  int64
}

// SyncStatus reports, for every paired peer, whether it has the local
// versions of a project in place.
func (e *Engine) SyncStatus(ctx context.Context, folderID, project string) ([]PeerSync, error) {
	ref, ok, err := e.lookup(ctx, folderID, project)
	if err != nil {
		return nil, err
	}

	if !ok {
		return nil, fmt.Errorf("%w: project %s in folder %s", index.ErrNotFound, project, folderID)
	}

	err = e.stampProject(ctx, ref.Project.ID)
	if err != nil {
		return nil, err
	}

	e.Notify()

	target, err := e.st.projectMaxSeq(ctx, ref.Project.ID)
	if err != nil {
		return nil, err
	}

	marks, err := e.st.peerProjects(ctx, ref.Project.ID)
	if err != nil {
		return nil, err
	}

	peers, err := e.peers.Store().List(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // already descriptive
	}

	ready, err := e.ready(ctx, ref.Folder.ID)
	if err != nil {
		return nil, err
	}

	paused, err := e.st.paused(ctx, ref.Project.ID)
	if err != nil {
		return nil, err
	}

	return e.peerSyncs(peers, ref, ready, paused, target, marks), nil
}

// peerSyncs works out SyncStatus's answer for every paired peer, from the
// project's highest sequence number and the peers' watermarks. While this
// machine has paused the project, no peer shares it.
func (e *Engine) peerSyncs(
	peers []peering.Peer, ref projectRef, ready, paused bool, target int64, marks map[string]peerProject,
) []PeerSync {
	var out []PeerSync

	for _, p := range peers {
		if p.State() != peering.StatePaired {
			continue
		}

		pp, known := marks[p.ID]
		ps := PeerSync{
			Peer:    p.ID,
			Applied: pp.AckApplied,
			Durable: pp.AckDurable,
			Target:  target,
		}

		var peerFirstScan bool

		ps.Connected, ps.Shares, ps.Paused, peerFirstScan = e.peerShares(p.ID, ref)
		ps.Shares = ps.Shares && !paused
		ps.FirstScan = ps.Connected && ps.Shares && (peerFirstScan || !ready)
		ps.InSync = ps.Connected && ps.Shares && !ps.FirstScan &&
			(target == 0 || (known && pp.AckApplied >= target))

		out = append(out, ps)
	}

	return out
}

// FolderSync is the sync status of a parent folder and its projects.
type FolderSync struct {
	// Ready is FolderReady: this machine's first scan of the folder is
	// done.
	Ready bool
	// Projects holds every project of the folder, by name.
	Projects map[string]ProjectSync
}

// ProjectSync is the sync status of a project.
type ProjectSync struct {
	// OptedOut is OptedOut: this machine opted out of the project.
	OptedOut bool
	// Paused is Paused: this machine paused the project.
	Paused bool
	// Peers is SyncStatus for the project.
	Peers []PeerSync
}

// FolderSyncStatus reports OptedOut and SyncStatus for every project of
// a parent folder, and FolderReady for the folder, in a handful of
// queries however many projects there are. It is what status reports are
// made of. Unlike SyncStatus it only reads: it does not stamp the
// projects' local changes or wake the streams, which the engine does by
// itself within the poll interval, so asking for it often costs the
// daemon nothing else. Stamping does not change what it reports.
func (e *Engine) FolderSyncStatus(ctx context.Context, folderID string) (FolderSync, error) {
	f, ok, err := e.folder(ctx, folderID)
	if err != nil {
		return FolderSync{}, err
	}

	if !ok {
		return FolderSync{}, fmt.Errorf("parent folder %q: %w", folderID, index.ErrNotFound)
	}

	ready, err := e.ready(ctx, f.ID)
	if err != nil {
		return FolderSync{}, err
	}

	projects, err := e.st.folderProjects(ctx, f.ID)
	if err != nil {
		return FolderSync{}, err
	}

	peers, err := e.peers.Store().List(ctx)
	if err != nil {
		return FolderSync{}, err //nolint:wrapcheck // already descriptive
	}

	out := FolderSync{Ready: ready, Projects: make(map[string]ProjectSync, len(projects))}

	for name, fp := range projects {
		ref := projectRef{Folder: f, Project: index.Project{ID: fp.ID, Folder: f.ID, Name: name}}

		out.Projects[name] = ProjectSync{
			OptedOut: fp.OptedOut,
			Paused:   fp.Paused,
			Peers:    e.peerSyncs(peers, ref, ready, fp.Paused, fp.MaxSeq, fp.Peers),
		}
	}

	return out, nil
}

// WaitReceived waits until this machine has applied a peer's index of a
// project up to the peer's sequence number seq, and committed it: the
// peer's working-tree files up to there are in place. It returns ctx's
// error if that does not happen in time, as when no stream with the peer
// is open. Git sync uses it to move a checked-out branch only after the
// files the new commit belongs to have arrived.
func (e *Engine) WaitReceived(ctx context.Context, peer, folderID, project string, seq int64) error {
	for {
		ref, ok, err := e.lookup(ctx, folderID, project)
		if err != nil {
			return err
		}

		if ok {
			pp, known, err := e.st.peerProject(ctx, peer, ref.Project.ID)
			if err != nil {
				return err
			}

			if known && pp.RecvSeq >= seq {
				return nil
			}
		}

		select {
		case <-time.After(25 * time.Millisecond):
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s's files of %s: %w", peer, project, ctx.Err())
		}
	}
}

// WaitInSync waits until every connected peer has the local versions of
// a project in place, or ctx ends. Peers that are not connected are not
// waited for, with one exception: a peer seen in a first scan during the
// wait is waited for while it is not connected, and like any other peer
// once it is connected again. The end of a first scan, on either side,
// reopens the streams, so such a peer is expected back at once; one that
// stays away keeps the wait going until ctx ends.
//
// While this machine's first scan of the project's parent folder is
// running, it waits for that too, peers or not.
func (e *Engine) WaitInSync(ctx context.Context, folderID, project string) ([]PeerSync, error) {
	// The peers seen in a first scan.
	firstScan := make(map[string]bool)

	for {
		e.mu.Lock()
		changed := e.progress
		e.mu.Unlock()

		status, err := e.SyncStatus(ctx, folderID, project)
		if err != nil {
			return nil, err
		}

		ready, err := e.FolderReady(ctx, folderID)
		if err != nil {
			return nil, err
		}

		done := ready

		for _, ps := range status {
			if ps.FirstScan {
				firstScan[ps.Peer] = true
			}

			if (ps.Connected && ps.Shares && !ps.InSync) ||
				(!ps.Connected && firstScan[ps.Peer]) {
				done = false
			}
		}

		if done {
			return status, nil
		}

		select {
		case <-changed:
		case <-time.After(e.opts.PollInterval):
		case <-ctx.Done():
			return status, ctx.Err()
		}
	}
}

// Connected reports whether a sync stream with the peer is open.
func (e *Engine) Connected(peer string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	s := e.sessions[peer]

	return s != nil && s.established.Load()
}

// Members lists the peers connected now that take part in the project
// named by its parent folder's shared ID and its name, and reports whether
// this machine has the project at all. It is a room's membership (decision
// BK): the machines that sync the project.
func (e *Engine) Members(ctx context.Context, folderID, name string) ([]string, bool, error) {
	ref, ok, err := e.lookup(ctx, folderID, name)
	if err != nil || !ok {
		return nil, false, err
	}

	e.mu.Lock()
	peers := make([]string, 0, len(e.sessions))

	for id := range e.sessions {
		peers = append(peers, id)
	}
	e.mu.Unlock()

	slices.Sort(peers)

	out := peers[:0]

	for _, id := range peers {
		if _, shares, _, _ := e.peerShares(id, ref); shares {
			out = append(out, id)
		}
	}

	return out, true, nil
}

// Shares reports whether the peer takes part, now, in a project this
// machine has.
func (e *Engine) Shares(ctx context.Context, peer, folderID, name string) (bool, error) {
	ref, ok, err := e.lookup(ctx, folderID, name)
	if err != nil || !ok {
		return false, err
	}

	_, shares, _, _ := e.peerShares(peer, ref)

	return shares, nil
}
