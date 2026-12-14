// Package activity keeps track of which projects are being worked on, and
// picks the way their changes are detected accordingly.
//
// A project is in one of three states:
//
//   - active: entered on activity. Its tree is watched, directory by
//     directory, and every event leads to a scan of the path it names.
//   - inactive: entered after ActiveTimeout (24h) without activity. It is
//     scanned every FastInterval (hourly) for its first FastPeriod (3 days)
//     in the state, then every SlowInterval (daily).
//   - dormant: entered after DormantAfter (one week) in the inactive state.
//     It is scanned every DormantInterval (weekly).
//
// Inactive and dormant projects are resting. A resting project keeps two
// sentinel watches, on its root and on its .git directory, and any event on
// them makes it active. Activity is also a scan that finds a local change,
// a watch event in an active project, and MarkActive (a peer sending a
// change, an agent asking over MCP).
//
// Scheduled scans of resting projects run one at a time, at least ScanGap
// apart, and each project's schedule starts at a random offset, so they are
// spread out over time rather than run all at once.
//
// Watching an active project: a new directory gets a watch and is then
// scanned, since files can land in it before the watch exists; a directory
// moved in arrives as a single event, and is watched and scanned the same
// way; a watched directory that is moved away loses its watches, which are
// added again under its new name. An overflowing event queue rescans every
// active project. Running out of watches (ENOSPC, or the manager's own
// budget, which keeps headroom for other programs) demotes the rest of the
// project.
//
// Demoted directories get no watches, even in an active project, and are
// polled every PollInterval instead. A directory is demoted by a demotion
// rule, by directly holding more than the data-file threshold of JSON, XML,
// YAML or CSV files, or by the watch limit.
//
// Echo suppression: ladulas-sync's own writes into a tree fire events too. Whoever
// writes calls ExpectWrite with the path before the write, and the function
// it returns once the write is in place (or RecordWrite then, where the
// event cannot race it). Events on that path are dropped while the write is
// under way, and afterwards for as long as its stat still matches what the
// write left, within EchoTTL.
package activity

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/rules"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
	"github.com/hugowetterberg/ladulas/internal/sync/watch"
)

// State is a project's activity state.
type State string

const (
	Active   State = "active"
	Inactive State = "inactive"
	Dormant  State = "dormant"
)

// Resting reports whether s is inactive or dormant.
func (s State) Resting() bool {
	return s == Inactive || s == Dormant
}

// Reason is what made a project active.
type Reason string

const (
	// ReasonLocalChange is a scan of a resting project that found a
	// local change.
	ReasonLocalChange Reason = "local-change"
	// ReasonEvent is a watch event in an active project, or a project
	// directory that appeared in a parent folder.
	ReasonEvent Reason = "event"
	// ReasonSentinel is an event on a resting project's root or .git.
	ReasonSentinel Reason = "sentinel"
	// ReasonPeer is a peer sending a change.
	ReasonPeer Reason = "peer"
	// ReasonRequest is an agent or user asking for the project.
	ReasonRequest Reason = "request"
)

// DemotedByWatchLimit is a directory left unwatched because adding watches
// for its project hit the watch limit.
const DemotedByWatchLimit scanner.DemotionReason = "watch-limit"

// Defaults for Options.
const (
	DefaultActiveTimeout   = 24 * time.Hour
	DefaultDormantAfter    = 7 * 24 * time.Hour
	DefaultFastPeriod      = 3 * 24 * time.Hour
	DefaultFastInterval    = time.Hour
	DefaultSlowInterval    = 24 * time.Hour
	DefaultDormantInterval = 7 * 24 * time.Hour
	DefaultPollInterval    = 5 * time.Minute
	DefaultTickInterval    = time.Minute
	DefaultScanGap         = 10 * time.Second
	DefaultSettle          = 250 * time.Millisecond
	DefaultEchoTTL         = time.Minute
	// DefaultWatchShare is the share of fs.inotify.max_user_watches
	// ladulas-sync allows itself when Options.MaxWatches is zero. The limit is
	// per user and shared with every other program, so ladulas-sync keeps the
	// rest as headroom.
	DefaultWatchShare = 0.5
	// FallbackMaxWatches is the budget when the system limit cannot be
	// read.
	FallbackMaxWatches = 8192

	// maxScanDirs is how many separate paths of one project are scanned
	// one by one before the whole project is scanned instead.
	maxScanDirs = 64
	// activitySaveInterval is how stale the stored last activity of an
	// active project may get; it only has to be accurate to well within
	// ActiveTimeout.
	activitySaveInterval = time.Minute
)

// Options configure a Manager. Zero values get the defaults.
type Options struct {
	Logger *slog.Logger
	// Watcher replaces the platform watcher (watch.New), for tests. The
	// manager closes it.
	Watcher watch.Watcher
	// Now replaces the clock that drives the state machine and the scan
	// schedule, for tests. Settling of events uses the real clock.
	Now func() time.Time
	// Jitter returns a random duration in [0, d), the offset a resting
	// project's schedule starts at. Defaults to a uniform random one.
	Jitter func(d time.Duration) time.Duration

	ActiveTimeout   time.Duration
	DormantAfter    time.Duration
	FastPeriod      time.Duration
	FastInterval    time.Duration
	SlowInterval    time.Duration
	DormantInterval time.Duration
	PollInterval    time.Duration
	// TickInterval is how often states and schedules are evaluated.
	TickInterval time.Duration
	// ScanGap is the least time between two scheduled scans.
	ScanGap time.Duration
	// Settle is how long events for a project are collected before
	// they are scanned.
	Settle time.Duration
	// EchoTTL is how long a write recorded with RecordWrite suppresses
	// events.
	EchoTTL time.Duration
	// MaxWatches is the most directories watched in active projects;
	// past it, the rest of a project is demoted as on ENOSPC. Zero means
	// DefaultWatchShare of the system limit.
	MaxWatches int
	// DataFileThreshold is how many data files a directory may hold
	// directly before it is demoted. Defaults to
	// scanner.DefaultDataFileThreshold.
	DataFileThreshold int
	// OnScan is called after every scan the manager runs.
	OnScan func(ScanEvent)
}

func (o *Options) fill() {
	def := func(d *time.Duration, v time.Duration) {
		if *d == 0 {
			*d = v
		}
	}

	def(&o.ActiveTimeout, DefaultActiveTimeout)
	def(&o.DormantAfter, DefaultDormantAfter)
	def(&o.FastPeriod, DefaultFastPeriod)
	def(&o.FastInterval, DefaultFastInterval)
	def(&o.SlowInterval, DefaultSlowInterval)
	def(&o.DormantInterval, DefaultDormantInterval)
	def(&o.PollInterval, DefaultPollInterval)
	def(&o.TickInterval, DefaultTickInterval)
	def(&o.ScanGap, DefaultScanGap)
	def(&o.Settle, DefaultSettle)
	def(&o.EchoTTL, DefaultEchoTTL)

	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}

	if o.Now == nil {
		o.Now = time.Now
	}

	if o.Jitter == nil {
		o.Jitter = func(d time.Duration) time.Duration {
			if d <= 0 {
				return 0
			}

			return rand.N(d) //nolint:gosec // Scan jitter only spreads load; it needs no secure randomness.
		}
	}

	if o.MaxWatches == 0 {
		o.MaxWatches = systemWatchBudget()
	}

	if o.DataFileThreshold == 0 {
		o.DataFileThreshold = scanner.DefaultDataFileThreshold
	}
}

// systemWatchBudget is DefaultWatchShare of fs.inotify.max_user_watches,
// and unbounded for a backend with no per-directory budget (FSEvents).
func systemWatchBudget() int {
	if watch.Unlimited {
		return math.MaxInt32
	}

	b, err := os.ReadFile("/proc/sys/fs/inotify/max_user_watches")
	if err != nil {
		return FallbackMaxWatches
	}

	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || n <= 0 {
		return FallbackMaxWatches
	}

	return max(1, int(float64(n)*DefaultWatchShare))
}

// ScanEvent describes a scan the manager ran.
type ScanEvent struct {
	FolderID string
	Project  string
	// Dirs are the paths scanned, "" being the whole project.
	Dirs []string
	// Scheduled is true for a scheduled scan of a resting project.
	Scheduled bool
	// Changes counts the changes of content, kind or existence found.
	Changes int
	Err     error
}

// ProjectStatus describes a project's activity.
type ProjectStatus struct {
	Folder   int64
	FolderID string
	ID       int64
	Name     string
	State    State
	// Since is when the project entered its state.
	Since        time.Time
	LastActivity time.Time
	// NextScan is when a resting project is next scanned.
	NextScan time.Time
	// Demoted lists the directories of an active project that are
	// polled rather than watched, and why.
	Demoted []scanner.Demotion
	// Watches counts the directories watched for the project, sentinels
	// included.
	Watches int
}

type watchKind int

const (
	parentWatch watchKind = iota
	sentinelWatch
	treeWatch
)

type watchRef struct {
	kind    watchKind
	folder  *folder
	project *project
	// rel is the watched directory relative to the project root.
	rel string
}

type folder struct {
	f      index.Folder
	byName map[string]*project
}

type project struct {
	id     int64
	folder *folder
	name   string

	state         State
	since         time.Time
	lastActivity  time.Time
	savedActivity time.Time
	nextScan      time.Time
	// scanned is set once the project has had a complete scan; the
	// changes found by its first scan are not activity.
	scanned bool

	engine   *rules.Engine
	demoted  []scanner.Demotion
	limited  bool
	nextPoll time.Time
	// watches are the absolute paths watched for the project.
	watches map[string]bool
}

func (p *project) root() string {
	return filepath.Join(p.folder.f.Path, p.name)
}

func (p *project) abs(rel string) string {
	if rel == "" {
		return p.root()
	}

	return filepath.Join(p.root(), filepath.FromSlash(rel))
}

type echoRecord struct {
	stat echoStat
	// pending is a write that has not finished: every event on the
	// path is ladulas-sync's own until it has.
	pending bool
	expires time.Time
}

type pendingScan struct {
	dirs      map[string]bool
	whole     bool
	scheduled bool
	queued    bool
	timer     *time.Timer
}

// Manager runs the activity states of every project in every parent
// folder.
type Manager struct {
	opts   Options
	logger *slog.Logger
	db     *sql.DB
	ix     *index.Index
	sc     *scanner.Scanner
	rules  *rules.Store
	w      watch.Watcher

	mu          sync.Mutex
	folders     map[int64]*folder
	projects    map[int64]*project
	watches     map[string]*watchRef
	treeWatches int
	echo        map[string]echoRecord
	pending     map[*project]*pendingScan
	ready       []*project
	readyCh     chan struct{}

	scheduledInFlight bool
	lastScheduled     time.Time

	closeOnce sync.Once
	closeErr  error
}

// New returns a manager for the parent folders in ix. It creates the
// watcher but watches nothing until Run.
func New(
	conn *sql.DB, ix *index.Index, sc *scanner.Scanner, store *rules.Store,
	opts Options,
) (*Manager, error) {
	opts.fill()

	w := opts.Watcher
	if w == nil {
		var err error

		w, err = watch.New()
		if err != nil {
			return nil, fmt.Errorf("create watcher: %w", err)
		}
	}

	return &Manager{
		opts:     opts,
		logger:   opts.Logger,
		db:       conn,
		ix:       ix,
		sc:       sc,
		rules:    store,
		w:        w,
		folders:  make(map[int64]*folder),
		projects: make(map[int64]*project),
		watches:  make(map[string]*watchRef),
		echo:     make(map[string]echoRecord),
		pending:  make(map[*project]*pendingScan),
		readyCh:  make(chan struct{}, 1),
	}, nil
}

// Run sets up every registered parent folder and runs the watcher, the
// scan worker and the schedule until ctx is cancelled.
func (m *Manager) Run(ctx context.Context) error {
	var wg sync.WaitGroup

	defer wg.Wait()

	workerCtx, stopWorker := context.WithCancel(ctx)
	defer stopWorker()

	wg.Go(func() { m.worker(workerCtx) })

	m.Evaluate(ctx)

	ticker := time.NewTicker(m.opts.TickInterval)
	defer ticker.Stop()

	events, errs := m.w.Events(), m.w.Errors()

	for {
		select {
		case <-ctx.Done():
			m.stopTimers()

			return nil
		case ev, ok := <-events:
			if !ok {
				events = nil

				continue
			}

			m.handleEvent(ctx, ev)
		case err, ok := <-errs:
			if !ok {
				errs = nil

				continue
			}

			m.handleError(ctx, err)
		case <-ticker.C:
			m.Evaluate(ctx)
		}
	}
}

// Close closes the watcher. Run must have returned, or never been called.
func (m *Manager) Close() error {
	m.closeOnce.Do(func() {
		m.stopTimers()
		m.closeErr = m.w.Close()
	})

	return m.closeErr
}

func (m *Manager) stopTimers() {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, ps := range m.pending {
		if ps.timer != nil {
			ps.timer.Stop()
		}
	}
}

// Evaluate picks up newly registered parent folders, moves projects
// between states, polls demoted directories that are due, and starts a
// scheduled scan if one is due. Run calls it every TickInterval; tests
// with a fake clock call it directly.
func (m *Manager) Evaluate(ctx context.Context) {
	err := m.SyncFolders(ctx)
	if err != nil && ctx.Err() == nil {
		m.logger.WarnContext(ctx, "could not load parent folders", "err", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.opts.Now()

	for abs, rec := range m.echo {
		if now.After(rec.expires) {
			delete(m.echo, abs)
		}
	}

	for _, p := range m.sortedProjects() {
		switch p.state {
		case Active:
			if now.Sub(p.lastActivity) >= m.opts.ActiveTimeout {
				m.rest(ctx, p, Inactive)

				continue
			}

			if len(p.demoted) > 0 && !now.Before(p.nextPoll) {
				p.nextPoll = now.Add(m.opts.PollInterval)

				for _, d := range p.demoted {
					m.enqueue(p, d.Path, 0)
				}
			}
		case Inactive:
			if now.Sub(p.since) >= m.opts.DormantAfter {
				m.rest(ctx, p, Dormant)
			}
		case Dormant:
			// A dormant project stays dormant until activity wakes it.
		}
	}

	if m.scheduledInFlight || now.Sub(m.lastScheduled) < m.opts.ScanGap {
		return
	}

	var due *project

	for _, p := range m.sortedProjects() {
		if !p.state.Resting() || now.Before(p.nextScan) || pathsafe.IsRoot(p.name) {
			continue
		}

		if due == nil || p.nextScan.Before(due.nextScan) {
			due = p
		}
	}

	if due == nil {
		return
	}

	due.nextScan = now.Add(m.interval(due, now))
	m.save(ctx, due)

	m.scheduledInFlight = true
	m.lastScheduled = now

	m.enqueue(due, "", 0)
	m.pending[due].scheduled = true
}

func (m *Manager) sortedProjects() []*project {
	out := make([]*project, 0, len(m.projects))

	for _, p := range m.projects {
		out = append(out, p)
	}

	slices.SortFunc(out, func(a, b *project) int {
		return int(a.id - b.id)
	})

	return out
}

// interval is how long a resting project waits between scheduled scans.
func (m *Manager) interval(p *project, now time.Time) time.Duration {
	switch {
	case p.state == Dormant:
		return m.opts.DormantInterval
	case now.Sub(p.since) < m.opts.FastPeriod:
		return m.opts.FastInterval
	default:
		return m.opts.SlowInterval
	}
}

// SyncFolders sets up parent folders registered since the last call. Run
// calls it on every tick; call it after registering a folder to start
// watching it right away.
func (m *Manager) SyncFolders(ctx context.Context) error {
	folders, err := m.ix.Folders(ctx)
	if err != nil {
		return fmt.Errorf("list folders: %w", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	for _, f := range folders {
		if _, ok := m.folders[f.ID]; ok {
			continue
		}

		err := m.setupFolder(ctx, f)
		if err != nil {
			m.logger.WarnContext(ctx, "parent folder not watched",
				"folder_id", f.FolderID, "path", f.Path, "err", err)
		}
	}

	return nil
}

// setupFolder watches a parent folder for projects coming and going, and
// sets up each of its projects in its stored state.
func (m *Manager) setupFolder(ctx context.Context, f index.Folder) error {
	if !pathsafe.FolderPresent(f.Path) {
		return scanner.ErrFolderNotPrepared
	}

	fo := &folder{f: f, byName: make(map[string]*project)}
	m.folders[f.ID] = fo

	err := m.addWatch(f.Path, &watchRef{kind: parentWatch, folder: fo})
	if err != nil {
		m.logger.WarnContext(ctx, "could not watch parent folder",
			"folder_id", f.FolderID, "err", err)
	}

	// The root project, the folder's loose files, is always there. It has
	// no watches of its own: the parent folder's watch reports its events.
	for _, name := range append(projectDirs(f.Path), pathsafe.RootProject) {
		_, err := m.ix.Project(ctx, f.ID, name)
		if err != nil {
			return fmt.Errorf("register project %q: %w", name, err)
		}
	}

	stored, err := m.load(ctx, f.ID)
	if err != nil {
		return err
	}

	now := m.opts.Now()

	for _, st := range stored {
		p := m.newProject(ctx, fo, st.id, st.name)
		p.scanned = st.scanned

		if st.state == "" {
			// Never seen by this manager: start resting, and leave
			// the first scan to the schedule, which spreads them out.
			p.state = Inactive
			p.since = now
			p.nextScan = now.Add(m.opts.Jitter(m.opts.FastInterval))
			m.save(ctx, p)
		} else {
			p.state = st.state
			p.since = st.since
			p.lastActivity = st.lastActivity
			p.savedActivity = st.lastActivity
			p.nextScan = st.nextScan
		}

		if p.state == Active {
			// Events were missed while the daemon was down.
			p.nextPoll = now.Add(m.opts.PollInterval)
			m.rewatch(ctx, p)
			m.enqueue(p, "", m.opts.Settle)
		} else {
			m.setSentinels(ctx, p)
		}

		// The root project is scanned at every start, for what happened
		// while the daemon was down, and never on a schedule: the parent
		// folder's watch sees every change to a flat tree, resting or
		// not. On a folder scanned before the root project existed this
		// is also its first scan, which its loose files wait for to take
		// part in sync (filesync's hello lists the root project only then).
		if pathsafe.IsRoot(p.name) {
			m.enqueue(p, "", 0)
		}
	}

	m.logger.InfoContext(ctx, "watching parent folder",
		"folder_id", f.FolderID, "path", f.Path, "projects", len(stored))

	return nil
}

func (m *Manager) newProject(ctx context.Context, fo *folder, id int64, name string) *project {
	p := &project{
		id:      id,
		folder:  fo,
		name:    name,
		watches: make(map[string]bool),
	}

	m.loadEngine(ctx, p)

	fo.byName[name] = p
	m.projects[id] = p

	return p
}

func (m *Manager) loadEngine(ctx context.Context, p *project) {
	e, err := m.rules.Engine(ctx, p.folder.f.FolderID, p.name)
	if err != nil {
		m.logger.WarnContext(ctx, "could not load rules", "project", p.name, "err", err)

		e = &rules.Engine{
			Ignore: rules.NewMatcher(rules.Defaults(rules.Ignore)),
			Demote: rules.NewMatcher(rules.Defaults(rules.Demote)),
		}
	}

	p.engine = e
}

// RulesChanged reloads the ignore and demotion rules of every project the
// scope covers, and has each of them scanned: the scan stops tracking what
// a new rule ignores, leaving the files where they are, and picks up what
// a removed rule no longer ignores. An active project is watched again
// according to the new rules.
func (m *Manager) RulesChanged(ctx context.Context, scope rules.Scope) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, p := range m.sortedProjects() {
		if !scope.Covers(p.folder.f.FolderID, p.name) {
			continue
		}

		m.loadEngine(ctx, p)

		if p.state == Active {
			m.rewatch(ctx, p)
		}

		m.enqueue(p, "", 0)
	}
}

// projectDirs lists the directories in a parent folder that are projects.
func projectDirs(parent string) []string {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return nil
	}

	var out []string

	for _, de := range entries {
		if de.IsDir() && checkProjectName(de.Name()) {
			out = append(out, de.Name())
		}
	}

	return out
}

// MarkActive makes a project active, or counts as activity for one that
// already is: a peer sent a change, or an agent asked for it. A project
// directory not seen before is registered.
func (m *Manager) MarkActive(ctx context.Context, folderID int64, name string, reason Reason) error {
	if pathsafe.CheckProjectRef(name) != nil {
		return fmt.Errorf("invalid project name %q", name)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	fo, ok := m.folders[folderID]
	if !ok {
		return fmt.Errorf("%w: parent folder %d is not watched", index.ErrNotFound, folderID)
	}

	p, err := m.projectFor(ctx, fo, name)
	if err != nil {
		return err
	}

	m.touch(ctx, p, reason)

	return nil
}

// projectFor returns a folder's project, registering it if it is new.
func (m *Manager) projectFor(ctx context.Context, fo *folder, name string) (*project, error) {
	if p, ok := fo.byName[name]; ok {
		return p, nil
	}

	row, err := m.ix.Project(ctx, fo.f.ID, name)
	if err != nil {
		return nil, fmt.Errorf("register project %q: %w", name, err)
	}

	now := m.opts.Now()

	p := m.newProject(ctx, fo, row.ID, name)
	p.scanned = !row.Scanned.IsZero()
	p.state = Inactive
	p.since = now
	p.nextScan = now.Add(m.opts.Jitter(m.opts.FastInterval))

	return p, nil
}

// touch records activity: a resting project becomes active.
func (m *Manager) touch(ctx context.Context, p *project, reason Reason) {
	if p.state.Resting() {
		m.activate(ctx, p, reason)

		return
	}

	now := m.opts.Now()
	p.lastActivity = now

	if now.Sub(p.savedActivity) >= activitySaveInterval {
		m.save(ctx, p)
	}
}

// activate moves a project to the active state: its tree is watched in
// place of the sentinels, and scanned for what happened while it rested.
func (m *Manager) activate(ctx context.Context, p *project, reason Reason) {
	now := m.opts.Now()

	m.logger.InfoContext(ctx, "project active",
		"folder_id", p.folder.f.FolderID, "project", p.name,
		"reason", string(reason), "was", string(p.state))

	p.state = Active
	p.since = now
	p.lastActivity = now
	p.nextPoll = now.Add(m.opts.PollInterval)
	m.save(ctx, p)

	m.loadEngine(ctx, p)
	m.rewatch(ctx, p)
	m.enqueue(p, "", m.opts.Settle)
}

// rest moves a project to a resting state: inactive or dormant.
func (m *Manager) rest(ctx context.Context, p *project, state State) {
	now := m.opts.Now()

	m.logger.InfoContext(ctx, "project resting",
		"folder_id", p.folder.f.FolderID, "project", p.name,
		"state", string(state), "was", string(p.state))

	p.state = state
	p.since = now
	p.demoted = nil
	p.limited = false
	p.nextScan = now.Add(m.opts.Jitter(m.interval(p, now)))
	m.save(ctx, p)

	m.setSentinels(ctx, p)
}

// ExpectWrite marks the absolute path abs as about to be written by ladulas-sync
// itself, and returns the function to call once the write is in place
// (after the rename), which records it as RecordWrite does. Events on abs
// in between are dropped: without this, the watcher could see the rename
// before the stat that identifies it is recorded.
func (m *Manager) ExpectWrite(abs string) (done func()) {
	abs = filepath.Clean(abs)

	m.mu.Lock()
	defer m.mu.Unlock()

	m.echo[abs] = echoRecord{pending: true, expires: m.opts.Now().Add(m.opts.EchoTTL)}

	return func() { m.RecordWrite(abs) }
}

// RecordWrite records that ladulas-sync itself has just written, renamed into
// place or removed the file or directory at the absolute path abs. Events
// on it are dropped for as long as its stat still matches what it is now,
// within EchoTTL.
func (m *Manager) RecordWrite(abs string) {
	abs = filepath.Clean(abs)
	st := lstatEcho(abs)

	m.mu.Lock()
	defer m.mu.Unlock()

	m.echo[abs] = echoRecord{stat: st, expires: m.opts.Now().Add(m.opts.EchoTTL)}
}

// isEcho reports whether an event on abs is ladulas-sync's own write.
func (m *Manager) isEcho(abs string) bool {
	rec, ok := m.echo[abs]
	if !ok {
		return false
	}

	if m.opts.Now().After(rec.expires) {
		delete(m.echo, abs)

		return false
	}

	return rec.pending || lstatEcho(abs) == rec.stat
}

// Projects describes every project's activity.
func (m *Manager) Projects() []ProjectStatus {
	m.mu.Lock()
	defer m.mu.Unlock()

	out := make([]ProjectStatus, 0, len(m.projects))

	for _, p := range m.sortedProjects() {
		out = append(out, m.status(p))
	}

	return out
}

// Project describes one project's activity.
func (m *Manager) Project(folderID int64, name string) (ProjectStatus, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	fo, ok := m.folders[folderID]
	if !ok {
		return ProjectStatus{}, false
	}

	p, ok := fo.byName[name]
	if !ok {
		return ProjectStatus{}, false
	}

	return m.status(p), true
}

func (m *Manager) status(p *project) ProjectStatus {
	return ProjectStatus{
		Folder:       p.folder.f.ID,
		FolderID:     p.folder.f.FolderID,
		ID:           p.id,
		Name:         p.name,
		State:        p.state,
		Since:        p.since,
		LastActivity: p.lastActivity,
		NextScan:     p.nextScan,
		Demoted:      slices.Clone(p.demoted),
		Watches:      len(p.watches),
	}
}

// WatchedDirs lists the directories watched for a project, relative to its
// root ("" is the root), sorted.
func (m *Manager) WatchedDirs(folderID int64, name string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	fo, ok := m.folders[folderID]
	if !ok {
		return nil
	}

	p, ok := fo.byName[name]
	if !ok {
		return nil
	}

	out := make([]string, 0, len(p.watches))

	for abs := range p.watches {
		out = append(out, m.watches[abs].rel)
	}

	slices.Sort(out)

	return out
}

func isUnder(p, dir string) bool {
	return dir == "" || p == dir || strings.HasPrefix(p, dir+"/")
}

func joinRel(dir, name string) string {
	if dir == "" {
		return name
	}

	return path.Join(dir, name)
}
