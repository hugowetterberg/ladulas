// Package scanner is sync's cheap scan: a stat walk of a project that keeps
// the local index up to date.
//
// A file is hashed with BLAKE3 only when its size, mtime, inode or ctime
// differs from the index, or when the racy-timestamp rule says its stat
// cannot be trusted: a file whose mtime is at or after the time its index row
// was written may have been edited again within the same timestamp tick, so
// it is hashed again. The time a row is written is read from the
// filesystem's own clock (see fsClock), as git uses the index file's mtime.
//
// The scan is rate limited, in bytes hashed and in entries visited, and
// that limit is the throttle that can be relied on. It also runs on a locked
// OS thread in the idle I/O scheduling class, which only some schedulers
// honour.
//
// All tree I/O goes through os.Root, and every name read from the tree is
// validated with pathsafe before it is indexed. Rejected names, sockets and
// FIFOs are reported, not indexed. Paths ignored by the rules are not walked;
// indexed paths that a rule now ignores are untracked, left on disk with no
// tombstone. A directory that cannot be read is reported, and nothing under
// it is turned into a tombstone.
package scanner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/rules"
	"golang.org/x/time/rate"
	"lukechampine.com/blake3"
)

const (
	// DefaultByteRate is how many bytes per second a scan hashes.
	DefaultByteRate = 64 << 20
	// DefaultFileRate is how many directory entries per second a scan
	// visits.
	DefaultFileRate = 20000
	// DefaultFirstScanByteRate and DefaultFirstScanFileRate limit the
	// first scan of a parent folder: zero, unlimited. Nothing of the
	// folder syncs until that scan is done, so the throttle would only
	// make the wait longer. The idle I/O class still applies.
	DefaultFirstScanByteRate = 0
	DefaultFirstScanFileRate = 0
	// DefaultDataFileThreshold is how many data files (JSON, XML, YAML,
	// CSV) a directory may hold directly before it is reported as demoted.
	DefaultDataFileThreshold = 2000
	// HashSize is the length of a content hash in bytes.
	HashSize = 32

	hashChunk       = 256 << 10
	batchSize       = 1000
	maxHashAttempts = 3
)

// ErrNotProject is returned when the path given as a project is not a
// directory.
var ErrNotProject = errors.New("not a project directory")

// errUnstable is returned when a file kept changing while it was hashed.
var errUnstable = errors.New("file changed while it was hashed")

// Option configures a Scanner.
type Option func(*Scanner)

// WithByteRate sets how many bytes per second are hashed; zero or less
// means unlimited. Defaults to DefaultByteRate.
func WithByteRate(bytesPerSecond int) Option {
	return func(s *Scanner) { s.bytes = newLimiter(bytesPerSecond, hashChunk) }
}

// WithFileRate sets how many directory entries per second are visited;
// zero or less means unlimited. Defaults to DefaultFileRate.
func WithFileRate(perSecond int) Option {
	return func(s *Scanner) { s.files = newLimiter(perSecond, max(1, perSecond/10)) }
}

// WithFirstScanByteRate sets how many bytes per second the first scan of
// a parent folder hashes; zero or less means unlimited. Defaults to
// DefaultFirstScanByteRate.
func WithFirstScanByteRate(bytesPerSecond int) Option {
	return func(s *Scanner) { s.first.bytes = newLimiter(bytesPerSecond, hashChunk) }
}

// WithFirstScanFileRate sets how many directory entries per second the
// first scan of a parent folder visits; zero or less means unlimited.
// Defaults to DefaultFirstScanFileRate.
func WithFirstScanFileRate(perSecond int) Option {
	return func(s *Scanner) { s.first.files = newLimiter(perSecond, max(1, perSecond/10)) }
}

// WithIdleIO sets whether scans ask for the idle I/O class. Defaults to
// true.
func WithIdleIO(enabled bool) Option {
	return func(s *Scanner) { s.idleIO = enabled }
}

// WithDataFileThreshold sets the number of data files a directory may hold
// directly before it is reported as demoted. Defaults to
// DefaultDataFileThreshold.
func WithDataFileThreshold(n int) Option {
	return func(s *Scanner) { s.dataThreshold = n }
}

// WithLogger sets the logger.
func WithLogger(l *slog.Logger) Option {
	return func(s *Scanner) { s.logger = l }
}

func newLimiter(perSecond, minBurst int) *rate.Limiter {
	if perSecond <= 0 {
		return rate.NewLimiter(rate.Inf, math.MaxInt)
	}

	return rate.NewLimiter(rate.Limit(perSecond), max(perSecond, minBurst))
}

// limits are the rate limits a scan is held to, shared by every scan
// that uses them.
type limits struct {
	bytes *rate.Limiter
	files *rate.Limiter
}

// Scanner scans projects into the index. Scans run one at a time, so the
// rate limit holds across all of them, and so do not interleave writes to
// the same project.
type Scanner struct {
	ix     *index.Index
	rules  *rules.Store
	logger *slog.Logger
	limits
	// first are the limits of a parent folder's first scan.
	first         limits
	idleIO        bool
	dataThreshold int

	sem chan struct{}
}

// New returns a scanner writing to ix, with rules from store.
func New(ix *index.Index, store *rules.Store, opts ...Option) *Scanner {
	s := Scanner{
		ix:     ix,
		rules:  store,
		logger: slog.New(slog.DiscardHandler),
		limits: limits{
			bytes: newLimiter(DefaultByteRate, hashChunk),
			files: newLimiter(DefaultFileRate, DefaultFileRate/10),
		},
		first: limits{
			bytes: newLimiter(DefaultFirstScanByteRate, hashChunk),
			files: newLimiter(DefaultFirstScanFileRate, max(1, DefaultFirstScanFileRate/10)),
		},
		idleIO:        true,
		dataThreshold: DefaultDataFileThreshold,
		sem:           make(chan struct{}, 1),
	}

	for _, o := range opts {
		o(&s)
	}

	return &s
}

// Op is what a scan found happened to a path.
type Op string

const (
	Created  Op = "created"
	Modified Op = "modified"
	Deleted  Op = "deleted"
)

// Change is a change of content, kind or existence the scan recorded.
type Change struct {
	Path string
	Kind index.Kind
	Op   Op
}

// Problem is a path the scan could not index.
type Problem struct {
	Path string
	Err  error
}

// DemotionReason says why a directory is demoted.
type DemotionReason string

const (
	// DemotedByRule is a directory matched by a demotion rule.
	DemotedByRule DemotionReason = "rule"
	// DemotedByDataFiles is a directory directly holding more data files
	// than the threshold.
	DemotedByDataFiles DemotionReason = "data-files"
)

// Demotion is a directory the scan found should not be watched. Only the
// topmost demoted directory of a subtree is listed.
type Demotion struct {
	Path   string
	Reason DemotionReason
	// Rule describes the rule, for DemotedByRule.
	Rule string
	// DataFiles is the count, for DemotedByDataFiles.
	DataFiles int
}

// Result describes one scan of a project or of a directory in it.
type Result struct {
	Project string
	// Dir is the directory scanned, "" for the whole project.
	Dir      string
	Started  time.Time
	Finished time.Time

	// Visited counts the entries visited.
	Visited int
	// Hashed and HashedBytes count the files hashed.
	Hashed      int
	HashedBytes int64

	// Changes lists every change of content, kind or existence, in the
	// order recorded.
	Changes []Change
	// Untracked lists indexed paths that a rule now ignores; their rows
	// were removed and the files left alone.
	Untracked []string
	// Rejected lists paths refused by pathsafe: unsafe names, and file
	// types ladulas-sync does not sync.
	Rejected []Problem
	// Errors lists paths that could not be read. Their index entries,
	// and those of everything under them, were left as they were.
	Errors []Problem
	// Unstable lists files that kept changing while they were hashed.
	// The next scan picks them up.
	Unstable []string
	// Demoted lists directories that should be polled, not watched.
	Demoted []Demotion
	// Collisions lists groups of live paths in the project that differ
	// only by case or Unicode normalisation.
	Collisions [][]string
}

// FolderResult describes a scan of every project in a parent folder.
type FolderResult struct {
	Projects []*Result
	// Rejected lists directories in the parent folder whose names cannot
	// be project names.
	Rejected []Problem
	// Errors lists projects whose scan failed.
	Errors []Problem
}

// FolderScan tunes ScanFolderWith.
type FolderScan struct {
	// First marks the first scan of a parent folder, which is held to
	// the first-scan rate limits (by default none) rather than the
	// scanner's.
	First bool
	// OnStart, if set, is called with the number of projects about to be
	// scanned.
	OnStart func(projects int)
	// OnProject, if set, is called after each project, with its result
	// or the error that stopped it.
	OnProject func(name string, r *Result, err error)
	// Hashed, if set, is added the bytes hashed as they are read, so
	// that progress can be followed while a project is scanned.
	Hashed *atomic.Int64
}

// ScanFolder scans every project of a parent folder: every immediate child
// directory, except the reserved ones (pathsafe.ReservedProjectNames), every
// indexed project that has since disappeared, and the root project, which
// holds the files and symlinks lying directly in the parent folder.
func (s *Scanner) ScanFolder(ctx context.Context, f index.Folder) (*FolderResult, error) {
	return s.ScanFolderWith(ctx, f, FolderScan{})
}

// ScanFolderWith is ScanFolder, tuned by opts.
func (s *Scanner) ScanFolderWith(ctx context.Context, f index.Folder, opts FolderScan) (*FolderResult, error) {
	parent, err := os.OpenRoot(f.Path)
	if err != nil {
		return nil, fmt.Errorf("open parent folder: %w", err)
	}

	defer func() { _ = parent.Close() }()

	_, err = checkPrepared(parent)
	if err != nil {
		return nil, err
	}

	entries, err := readDir(parent, ".")
	if err != nil {
		return nil, fmt.Errorf("list parent folder: %w", err)
	}

	var (
		res   FolderResult
		names []string
	)

	for _, de := range entries {
		if !de.IsDir() {
			continue
		}

		err := pathsafe.CheckProjectName(de.Name())

		switch {
		case errors.Is(err, pathsafe.ErrReserved):
			continue
		case err != nil:
			res.Rejected = append(res.Rejected, Problem{Path: de.Name(), Err: err})

			continue
		}

		names = append(names, de.Name())
	}

	known, err := s.ix.Projects(ctx, f.ID)
	if err != nil {
		return nil, fmt.Errorf("list known projects: %w", err)
	}

	names = append(names, pathsafe.RootProject)

	for _, p := range known {
		if !slices.Contains(names, p.Name) {
			names = append(names, p.Name)
		}
	}

	slices.Sort(names)

	if opts.OnStart != nil {
		opts.OnStart(len(names))
	}

	lim := s.limits
	if opts.First {
		lim = s.first
	}

	for _, name := range names {
		r, err := s.scanDir(ctx, f, name, "", lim, opts.Hashed)
		if ctx.Err() != nil {
			return &res, ctx.Err()
		}

		if opts.OnProject != nil {
			opts.OnProject(name, r, err)
		}

		if err != nil {
			res.Errors = append(res.Errors, Problem{Path: name, Err: err})

			continue
		}

		res.Projects = append(res.Projects, r)
	}

	return &res, nil
}

// ScanProject scans a whole project. A project directory that no longer
// exists turns every indexed path into a tombstone.
func (s *Scanner) ScanProject(ctx context.Context, f index.Folder, name string) (*Result, error) {
	return s.ScanDir(ctx, f, name, "")
}

// ScanDir scans one directory of a project and everything below it, ""
// being the whole project. Only entries at and under dir are changed, so a
// watcher can scan a subtree that was created or moved in, and a poller a
// demoted directory, without walking the rest of the project.
func (s *Scanner) ScanDir(ctx context.Context, f index.Folder, name, dir string) (*Result, error) {
	return s.scanDir(ctx, f, name, dir, s.limits, nil)
}

func (s *Scanner) scanDir(
	ctx context.Context, f index.Folder, name, dir string, lim limits, hashed *atomic.Int64,
) (_ *Result, outErr error) {
	err := pathsafe.CheckProjectRef(name)
	if err != nil {
		return nil, fmt.Errorf("check project name: %w", err)
	}

	// The root project is one level deep: a directory under it names a
	// file in it at most, and the whole of it is as cheap to scan.
	if pathsafe.IsRoot(name) {
		dir = ""
	}

	if dir != "" {
		err := pathsafe.CheckPath(dir)
		if err != nil {
			return nil, fmt.Errorf("check directory: %w", err)
		}
	}

	select {
	case s.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	defer func() { <-s.sem }()

	// A peer's change applied while the scan ran wins over what the scan
	// saw before it, and the scan is made again to look at those paths
	// against the index as it now is. Each attempt narrows the window.
	var out *Result

	for attempt := 1; ; attempt++ {
		res, stale, err := s.scanOnce(ctx, f, name, dir, lim, hashed)
		if err != nil {
			return nil, err
		}

		out = mergeResults(out, res)

		if !stale || attempt == maxScanAttempts {
			return out, nil
		}
	}
}

// maxScanAttempts bounds how often a scan is made again because the index
// changed under it.
const maxScanAttempts = 3

// mergeResults combines the attempts of one scan: the changes written by
// each, the work all of them did, and the latest view of everything else.
func mergeResults(prev, next *Result) *Result {
	if prev == nil {
		return next
	}

	next.Started = prev.Started
	next.Visited += prev.Visited
	next.Hashed += prev.Hashed
	next.HashedBytes += prev.HashedBytes
	next.Changes = append(prev.Changes, next.Changes...)
	next.Untracked = append(prev.Untracked, next.Untracked...)

	return next
}

// scanOnce is one attempt of scanDir. stale reports that some of what it
// found was not written, because the index changed under it.
func (s *Scanner) scanOnce(
	ctx context.Context, f index.Folder, name, dir string, lim limits, hashed *atomic.Int64,
) (_ *Result, stale bool, _ error) {
	parent, err := os.OpenRoot(f.Path)
	if err != nil {
		return nil, false, fmt.Errorf("open parent folder: %w", err)
	}

	defer func() { _ = parent.Close() }()

	stateDir, err := checkPrepared(parent)
	if err != nil {
		return nil, false, err
	}

	project, err := s.ix.Project(ctx, f.ID, name)
	if err != nil {
		return nil, false, fmt.Errorf("look up project: %w", err)
	}

	engine, err := s.rules.Engine(ctx, f.FolderID, name)
	if err != nil {
		return nil, false, fmt.Errorf("load rules: %w", err)
	}

	old, err := s.ix.EntriesUnder(ctx, project.ID, dir)
	if err != nil {
		return nil, false, fmt.Errorf("load indexed entries: %w", err)
	}

	w := walker{
		s:       s,
		lim:     lim,
		hashed:  hashed,
		ctx:     ctx,
		flat:    pathsafe.IsRoot(name),
		project: project.ID,
		engine:  engine,
		old:     old,
		seen:    make(map[string]bool),
		buf:     make([]byte, hashChunk),
		res: &Result{
			Project: name,
			Dir:     dir,
			Started: time.Now(),
		},
	}

	root, err := openProject(parent, name)

	switch {
	case errors.Is(err, errProjectGone):
		// A nil root walks nothing, so every entry becomes a tombstone.
	case err != nil:
		return nil, false, err
	default:
		defer func() { _ = root.Close() }()
	}

	w.root = root

	// Taken before anything is stat'd: a file written after this moment
	// has an mtime at or after it, however coarse the clock.
	w.clock = fsClock(parent, stateDir).UnixNano()

	err = s.onScanThread(w.walk(dir))
	if err != nil {
		return nil, false, err
	}

	err = w.finish()
	if err != nil {
		return nil, false, err
	}

	if dir == "" {
		err := s.ix.SetScanned(ctx, project.ID, time.Now())
		if err != nil {
			return nil, false, fmt.Errorf("record scan time: %w", err)
		}
	}

	w.res.Collisions, err = s.ix.Collisions(ctx, project.ID)
	if err != nil {
		return nil, false, fmt.Errorf("find collisions: %w", err)
	}

	w.res.Finished = time.Now()

	s.logger.DebugContext(ctx, "scanned project",
		"folder_id", f.FolderID,
		"project", name,
		"dir", dir,
		"visited", w.res.Visited,
		"hashed", w.res.Hashed,
		"hashed_bytes", w.res.HashedBytes,
		"changes", len(w.res.Changes),
		"untracked", len(w.res.Untracked),
		"rejected", len(w.res.Rejected),
		"errors", len(w.res.Errors),
		"duration", w.res.Finished.Sub(w.res.Started))

	// What was not written is not reported: the next attempt looks again.
	if len(w.stale) > 0 {
		w.res.Changes = slices.DeleteFunc(w.res.Changes, func(c Change) bool {
			return w.stale[c.Path]
		})
		w.res.Untracked = slices.DeleteFunc(w.res.Untracked, func(p string) bool {
			return w.stale[p]
		})
	}

	return w.res, len(w.stale) > 0, nil
}

// errProjectGone is returned by openProject when the project no longer
// exists.
var errProjectGone = errors.New("project no longer exists")

// openProject opens a project's directory. It returns errProjectGone when
// the project no longer exists.
func openProject(parent *os.Root, name string) (*os.Root, error) {
	info, err := parent.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errProjectGone
	}

	if err != nil {
		return nil, fmt.Errorf("inspect project: %w", err)
	}

	if !info.IsDir() {
		return nil, fmt.Errorf("%w: %s is a %v", ErrNotProject, name, info.Mode().Type())
	}

	root, err := parent.OpenRoot(name)
	if err != nil {
		return nil, fmt.Errorf("open project: %w", err)
	}

	return root, nil
}

// onScanThread runs fn on an OS thread of its own, locked to its goroutine
// and put in the idle I/O class. If the thread's priority cannot be
// restored afterwards, the thread is left locked so that the runtime
// discards it when the goroutine exits.
func (s *Scanner) onScanThread(fn func() error) error {
	if !s.idleIO {
		return fn()
	}

	done := make(chan error, 1)

	go func() {
		runtime.LockOSThread()

		restore, err := setIdleIO()
		if err != nil {
			s.logger.Warn("could not use the idle I/O class for scanning",
				"err", err)
		}

		done <- fn()

		if restore == nil || restore() == nil {
			runtime.UnlockOSThread()
		}
	}()

	return <-done
}

// offScanThread runs fn on another goroutine, and so on another OS thread,
// so that database I/O does not run in the idle I/O class while holding
// the database's write lock.
func offScanThread(fn func() error) error {
	done := make(chan error, 1)

	go func() { done <- fn() }()

	return <-done
}

func readDir(root *os.Root, name string) ([]fs.DirEntry, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, fmt.Errorf("open directory: %w", err)
	}

	defer func() { _ = f.Close() }()

	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, fmt.Errorf("read directory: %w", err)
	}

	slices.SortFunc(entries, func(a, b fs.DirEntry) int {
		return strings.Compare(a.Name(), b.Name())
	})

	return entries, nil
}

// fileStat is the part of a stat the cheap scan compares.
type fileStat struct {
	size    int64
	mtimeNS int64
	ctimeNS int64
	inode   uint64
	dev     uint64
	mode    fs.FileMode
}

// sameStat reports whether a file's stat matches what the index recorded:
// size, mtime, inode and ctime. The device number is not compared, since
// some filesystems renumber it across mounts.
func sameStat(e index.Entry, st fileStat) bool {
	return e.Size == st.size &&
		e.MtimeNS == st.mtimeNS &&
		e.CtimeNS == st.ctimeNS &&
		e.Inode == st.inode
}

// isRacy reports whether an index row's stat cannot be trusted: the file's
// mtime is at or after the time the row was written, so a second write in
// the same timestamp tick would have left the stat unchanged.
func isRacy(e index.Entry) bool {
	return e.MtimeNS >= e.IndexedNS
}

// trustStat reports whether a file can be taken as unchanged without
// hashing it.
func trustStat(e index.Entry, st fileStat) bool {
	return !e.Deleted &&
		e.Kind == index.File &&
		e.Exec == isExec(st.mode) &&
		sameStat(e, st) &&
		!isRacy(e)
}

// isExec reports the exec bit ladulas-sync syncs: the owner's, as git tracks it.
func isExec(mode fs.FileMode) bool {
	return mode&0o100 != 0
}

// dataExtensions are the file types that make a directory demoted when it
// holds more than the threshold of them.
var dataExtensions = []string{".json", ".xml", ".yaml", ".yml", ".csv"}

// IsDataFile reports whether a file name counts towards the data-file
// threshold that demotes a directory.
func IsDataFile(name string) bool {
	return slices.Contains(dataExtensions, strings.ToLower(path.Ext(name)))
}

type walker struct {
	s   *Scanner
	lim limits
	// hashed, if set, is added the bytes hashed as they are read.
	hashed  *atomic.Int64
	ctx     context.Context
	root    *os.Root
	project int64
	engine  *rules.Engine
	clock   int64
	// flat: the root project, whose directory is the parent folder.
	// Every directory there is a project of its own and is skipped, and
	// so are the reserved names.
	flat bool

	old  map[string]index.Entry
	seen map[string]bool
	// unknown are paths that could not be read: nothing at or under
	// them is turned into a tombstone.
	unknown []string
	pending []index.Change
	// stale holds the paths whose changes were dropped because the index
	// changed under the scan; the scan is made again.
	stale map[string]bool
	// flushErr is the first error writing a batch during the walk, which
	// stops the walk.
	flushErr error
	buf      []byte

	res *Result
}

func (w *walker) walk(dir string) func() error {
	return func() error {
		if w.root == nil {
			return nil
		}

		if dir == "" {
			return w.visitDir("", false)
		}

		parentDir := path.Dir(dir)
		if parentDir != "." && w.engine.Ignore.Path(parentDir, true).Matched {
			return nil
		}

		// os.Root would follow a symlink among the ancestors as long as
		// it stays in the tree, but the scan never follows symlinks: if
		// an ancestor is not a real directory, nothing under it exists
		// as far as the index is concerned.
		for i := range len(dir) {
			if dir[i] != '/' {
				continue
			}

			info, err := w.root.Lstat(dir[:i])

			switch {
			case errors.Is(err, fs.ErrNotExist):
				return nil
			case err != nil:
				w.problem(dir[:i], err)

				return nil
			case !info.IsDir():
				return nil
			}
		}

		demoted := parentDir != "." && w.engine.Demote.Path(parentDir, true).Matched

		return w.visit(dir, demoted)
	}
}

func (w *walker) visitDir(rel string, demoted bool) error {
	name := rel
	if name == "" {
		name = "."
	}

	entries, err := readDir(w.root, name)
	if errors.Is(err, fs.ErrNotExist) {
		// Removed while we were looking; its entries become tombstones.
		return nil
	}

	if err != nil {
		w.problem(rel, err)

		return nil
	}

	dataFiles := 0

	for _, de := range entries {
		if w.flushErr != nil {
			return w.flushErr
		}

		err := w.ctx.Err()
		if err != nil {
			return err
		}

		p := path.Join(rel, de.Name())

		// The root project's directories are projects, reported by the
		// folder scan if anything is wrong with them.
		if w.flat && de.IsDir() {
			continue
		}

		err = pathsafe.CheckName(de.Name())
		if err != nil {
			w.res.Rejected = append(w.res.Rejected, Problem{Path: p, Err: err})

			continue
		}

		if de.Type().IsRegular() && IsDataFile(de.Name()) {
			dataFiles++
		}

		err = w.visit(p, demoted)
		if err != nil {
			return err
		}
	}

	if !demoted && !w.flat && dataFiles > w.s.dataThreshold {
		w.res.Demoted = append(w.res.Demoted, Demotion{
			Path:      rel,
			Reason:    DemotedByDataFiles,
			DataFiles: dataFiles,
		})
	}

	return nil
}

// visit indexes one path whose ancestors are known to be neither ignored
// nor unsafe.
func (w *walker) visit(p string, demoted bool) error {
	err := w.lim.files.Wait(w.ctx)
	if err != nil {
		return fmt.Errorf("wait for the file rate limit: %w", err)
	}

	w.res.Visited++

	info, err := w.root.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		w.problem(p, err)

		return nil
	}

	err = pathsafe.CheckMode(p, info.Mode())
	if err != nil {
		w.res.Rejected = append(w.res.Rejected, Problem{Path: p, Err: err})

		return nil //nolint:nilerr // recorded as rejected, and the walk goes on
	}

	isDir := info.IsDir()

	if w.flat && (isDir || pathsafe.IsReservedName(p)) {
		return nil
	}

	if w.engine.Ignore.Self(p, isDir).Matched {
		return nil
	}

	if old, known := w.old[p]; (!known || old.Deleted) && !norm.NFC.IsNormalString(path.Base(p)) {
		p = w.compose(p, info)
	}

	w.seen[p] = true

	old, hasOld := w.old[p]
	st := statOf(info)

	switch {
	case isDir:
		w.dir(p, old, hasOld, st)

		m := w.engine.Demote.Self(p, true)
		if !demoted && m.Matched {
			demoted = true

			w.res.Demoted = append(w.res.Demoted, Demotion{
				Path:   p,
				Reason: DemotedByRule,
				Rule:   m.String(),
			})
		}

		return w.visitDir(p, demoted)
	case info.Mode().Type() == fs.ModeSymlink:
		return w.symlink(p, old, hasOld, st)
	default:
		return w.file(p, old, hasOld, st)
	}
}

// compose renames an entry whose name is spelled in decomposed Unicode to
// the composed spelling, on a Mac whose volume holds the two as one name
// (decision BZ), and returns the path it is indexed under. Composed is what
// Linux, git and the web write; Finder and some Mac applications still write
// decomposed, and a peer would take that spelling for a second file. There
// the rename is invisible: the entry, its inode and every open handle stay
// what they were, and either spelling still finds it.
//
// Only a name the index has not seen live is renamed: one written on this
// machine since the last scan. A decomposed name that came from a peer, or
// was here before, is that peer's spelling and stays — renaming it here
// would send a rename back to a Linux peer, where a name is what it was
// written as.
//
// It is the entry itself only when the composed name finds the same entry.
// A volume that keeps names as bytes — any Linux filesystem, and a foreign
// one mounted on a Mac — would make the rename a change every program sees,
// or put it on top of a different file, so the name is left alone there:
// the bytes are the name.
func (w *walker) compose(p string, info fs.FileInfo) string {
	if runtime.GOOS != "darwin" {
		return p
	}

	composed := path.Join(path.Dir(p), norm.NFC.String(path.Base(p)))

	other, err := w.root.Lstat(composed)
	if err != nil || !os.SameFile(info, other) {
		return p
	}

	err = w.root.Rename(p, composed)
	if err != nil {
		w.s.logger.WarnContext(w.ctx, "could not give an entry the composed spelling of its name",
			"path", p, "error", err.Error())

		return p
	}

	w.s.logger.InfoContext(w.ctx, "gave an entry the composed spelling of its name", "path", composed)

	return composed
}

func (w *walker) dir(p string, old index.Entry, hasOld bool, st fileStat) {
	if hasOld && !old.Deleted && old.Kind == index.Dir {
		// A directory's content is its entries, which are indexed
		// on their own; its stat changing is not a change.
		return
	}

	w.put(index.Entry{
		Path:      p,
		Kind:      index.Dir,
		Size:      0,
		MtimeNS:   st.mtimeNS,
		CtimeNS:   st.ctimeNS,
		Inode:     st.inode,
		Dev:       st.dev,
		IndexedNS: w.clock,
	}, old, hasOld)
}

func (w *walker) symlink(p string, old index.Entry, hasOld bool, st fileStat) error {
	target, err := w.root.Readlink(p)
	if errors.Is(err, fs.ErrNotExist) {
		delete(w.seen, p)

		return nil
	}

	if err != nil {
		w.problem(p, err)

		return nil
	}

	e := index.Entry{
		Path:      p,
		Kind:      index.Symlink,
		Target:    target,
		Size:      st.size,
		MtimeNS:   st.mtimeNS,
		CtimeNS:   st.ctimeNS,
		Inode:     st.inode,
		Dev:       st.dev,
		IndexedNS: w.clock,
	}

	if hasOld && e.SameContent(old) && sameStat(old, st) {
		return nil
	}

	w.put(e, old, hasOld)

	return nil
}

func (w *walker) file(p string, old index.Entry, hasOld bool, st fileStat) error {
	if hasOld && trustStat(old, st) {
		return nil
	}

	hash, st, err := w.hash(p, st)

	switch {
	case errors.Is(err, fs.ErrNotExist):
		delete(w.seen, p)

		return nil
	case errors.Is(err, errUnstable):
		w.res.Unstable = append(w.res.Unstable, p)

		return nil
	case w.ctx.Err() != nil:
		return w.ctx.Err()
	case err != nil:
		w.problem(p, err)

		return nil
	}

	w.put(index.Entry{
		Path:      p,
		Kind:      index.File,
		Hash:      hash,
		Exec:      isExec(st.mode),
		Size:      st.size,
		MtimeNS:   st.mtimeNS,
		CtimeNS:   st.ctimeNS,
		Inode:     st.inode,
		Dev:       st.dev,
		IndexedNS: w.clock,
	}, old, hasOld)

	return nil
}

// hash hashes a file, making sure that what was hashed is the file that was
// stat'd and that it did not change while it was read. It returns the stat
// the hash belongs to.
func (w *walker) hash(p string, st fileStat) ([]byte, fileStat, error) {
	for range maxHashAttempts {
		sum, post, err := w.hashOnce(p, st)
		if !errors.Is(err, errUnstable) {
			return sum, post, err
		}

		info, err := w.root.Lstat(p)
		if err != nil {
			return nil, st, fmt.Errorf("inspect file: %w", err)
		}

		if !info.Mode().IsRegular() {
			return nil, st, errUnstable
		}

		st = statOf(info)
	}

	return nil, st, errUnstable
}

func (w *walker) hashOnce(p string, pre fileStat) ([]byte, fileStat, error) {
	f, err := w.root.OpenFile(p, openFlags, 0)
	if err != nil {
		return nil, pre, fmt.Errorf("open file: %w", err)
	}

	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, pre, fmt.Errorf("inspect open file: %w", err)
	}

	if !info.Mode().IsRegular() || !sameFile(pre, statOf(info)) {
		return nil, pre, errUnstable
	}

	h := blake3.New(HashSize, nil)

	var n int64

	for {
		got, err := f.Read(w.buf)
		if got > 0 {
			werr := w.lim.bytes.WaitN(w.ctx, got)
			if werr != nil {
				return nil, pre, fmt.Errorf("wait for the byte rate limit: %w", werr)
			}

			if w.hashed != nil {
				w.hashed.Add(int64(got))
			}

			_, _ = h.Write(w.buf[:got])
			n += int64(got)
		}

		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return nil, pre, fmt.Errorf("read file: %w", err)
		}
	}

	info, err = f.Stat()
	if err != nil {
		return nil, pre, fmt.Errorf("inspect read file: %w", err)
	}

	post := statOf(info)
	if !sameFile(pre, post) || n != post.size {
		return nil, pre, errUnstable
	}

	w.res.Hashed++
	w.res.HashedBytes += n

	return h.Sum(nil), post, nil
}

// sameFile reports whether two stats are of the same, unchanged file.
func sameFile(a, b fileStat) bool {
	return a.size == b.size && a.mtimeNS == b.mtimeNS &&
		a.ctimeNS == b.ctimeNS && a.inode == b.inode && a.mode == b.mode
}

func (w *walker) problem(p string, err error) {
	w.res.Errors = append(w.res.Errors, Problem{Path: p, Err: err})
	w.unknown = append(w.unknown, p)
	w.seen[p] = true
}

func (w *walker) isUnknown(p string) bool {
	for _, u := range w.unknown {
		if u == "" || p == u || strings.HasPrefix(p, u+"/") {
			return true
		}
	}

	return false
}

// put records a new or changed entry. Only a change of content, kind or
// existence gets a new sequence number and is reported; a stat-only change
// keeps the old one.
func (w *walker) put(e, old index.Entry, hasOld bool) {
	changed := !hasOld || !e.SameContent(old)
	if !changed {
		e.Seq = old.Seq
	}

	if changed {
		op := Modified
		if !hasOld || old.Deleted {
			op = Created
		}

		w.res.Changes = append(w.res.Changes, Change{Path: e.Path, Kind: e.Kind, Op: op})
	}

	w.pending = append(w.pending, w.guarded(index.Change{Entry: e, ContentChanged: changed}, old, hasOld))

	if len(w.pending) >= batchSize {
		err := w.flush()
		if err != nil && w.flushErr == nil {
			w.flushErr = err
		}
	}
}

// guarded makes a change conditional on the entry still being the one
// the scan compared with: a peer's change applied since the scan read the
// index is not overwritten with what the scan saw before it.
func (w *walker) guarded(c index.Change, old index.Entry, hasOld bool) index.Change {
	c.Guarded = true

	if hasOld {
		c.ExpectSeq = old.Seq
	}

	return c
}

// flush writes the pending changes in one transaction, and notes the
// paths that changed in the index meanwhile, whose changes were dropped.
func (w *walker) flush() error {
	if len(w.pending) == 0 {
		return nil
	}

	batch := w.pending
	w.pending = nil

	err := offScanThread(func() error {
		return w.s.ix.Apply(w.ctx, w.project, batch)
	})
	if err != nil {
		return err
	}

	for _, c := range batch {
		if c.Skipped {
			if w.stale == nil {
				w.stale = make(map[string]bool)
			}

			w.stale[c.Entry.Path] = true
		}
	}

	return nil
}

// finish turns every indexed path the walk did not see into a tombstone, or
// untracks it if a rule now ignores it, and writes the remaining changes.
func (w *walker) finish() error {
	if w.flushErr != nil {
		return w.flushErr
	}

	paths := make([]string, 0, len(w.old))

	for p := range w.old {
		paths = append(paths, p)
	}

	// Children before their parents: the tombstones get sequence numbers
	// in this order and are announced in it, so a peer that applies a
	// directory's deletion has already applied the deletion of what was
	// in it, even when the two arrive in different batches.
	slices.Sort(paths)
	slices.Reverse(paths)

	for _, p := range paths {
		e := w.old[p]

		if e.Deleted || w.seen[p] || w.isUnknown(p) {
			continue
		}

		if w.engine.Ignore.Path(p, e.Kind == index.Dir).Matched {
			w.res.Untracked = append(w.res.Untracked, p)
			w.pending = append(w.pending, w.guarded(index.Change{Entry: e, Untrack: true}, e, true))

			continue
		}

		old := e
		e.Deleted = true
		e.Hash = nil
		e.Target = ""
		e.Exec = false
		e.IndexedNS = w.clock

		w.res.Changes = append(w.res.Changes, Change{Path: p, Kind: e.Kind, Op: Deleted})
		w.pending = append(w.pending, w.guarded(index.Change{Entry: e, ContentChanged: true}, old, true))
	}

	return w.flush()
}
