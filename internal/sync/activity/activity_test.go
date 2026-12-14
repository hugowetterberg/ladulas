package activity_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/activity"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/db"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/rules"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
	"github.com/hugowetterberg/ladulas/internal/sync/watch"
	"github.com/hugowetterberg/ladulas/internal/sync/watch/watchtest"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

type env struct {
	t      *testing.T
	conn   *sql.DB
	ix     *index.Index
	store  *rules.Store
	folder index.Folder
	parent string
	fw     *watchtest.Faulty
	m      *activity.Manager
	clock  *fakeClock

	mu    sync.Mutex
	scans []activity.ScanEvent
}

// newEnv sets up a parent folder holding the given projects, each with a
// file, and runs a manager on it with a fake clock. Every project starts
// inactive and gets its first, scheduled, scan before newEnv returns.
func newEnv(t *testing.T, tune func(*activity.Options), projects ...string) *env {
	t.Helper()

	return newEnvWithFiles(t, tune, nil, projects...)
}

// newEnvWithFiles is newEnv with more files written, relative to the
// parent folder, before the manager starts.
func newEnvWithFiles(
	t *testing.T, tune func(*activity.Options), files []string, projects ...string,
) *env {
	t.Helper()

	ctx := t.Context()

	conn, _, err := db.Open(ctx, filepath.Join(t.TempDir(), "sync.db"), db.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	parent := t.TempDir()

	err = scanner.PrepareFolder(parent)
	if err != nil {
		t.Fatal(err)
	}

	for _, p := range projects {
		writeFile(t, filepath.Join(parent, p, "README"), p)
	}

	for _, f := range files {
		writeFile(t, filepath.Join(parent, filepath.FromSlash(f)), f)
	}

	// FSEvents hands a new stream writes it had not yet delivered when the
	// stream started, so the setup above would arrive as events and wake
	// projects the tests expect to start at rest. inotify has no such
	// backlog. Waiting it out is the test's business: a project woken by a
	// write made just before the daemon started is harmless.
	if runtime.GOOS == "darwin" {
		time.Sleep(time.Second)
	}

	ix := index.New(conn)

	f, err := ix.AddFolder(ctx, "folder-1", parent)
	if err != nil {
		t.Fatal(err)
	}

	store := rules.NewStore(conn)
	sc := scanner.New(ix, store, scanner.WithByteRate(0), scanner.WithFileRate(0),
		scanner.WithIdleIO(false))

	inner, err := watch.New()
	if err != nil {
		t.Fatal(err)
	}

	e := env{
		t:      t,
		conn:   conn,
		ix:     ix,
		store:  store,
		folder: f,
		parent: parent,
		fw:     watchtest.New(inner),
		clock:  &fakeClock{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)},
	}

	opts := activity.Options{
		Logger:  daemontest.Logger(t, "activity", -4),
		Watcher: e.fw,
		Now:     e.clock.Now,
		Jitter:  func(time.Duration) time.Duration { return 0 },
		// Never tick on its own: the tests call Evaluate.
		TickInterval: 24 * 365 * time.Hour,
		ScanGap:      time.Nanosecond,
		Settle:       10 * time.Millisecond,
		OnScan: func(ev activity.ScanEvent) {
			e.mu.Lock()
			defer e.mu.Unlock()

			e.scans = append(e.scans, ev)
		},
	}

	if tune != nil {
		tune(&opts)
	}

	e.m, err = activity.New(conn, ix, sc, store, opts)
	if err != nil {
		t.Fatal(err)
	}

	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	go func() { done <- e.m.Run(runCtx) }()

	t.Cleanup(func() {
		cancel()

		err := <-done
		if err != nil {
			t.Errorf("run: %v", err)
		}

		_ = e.m.Close()
	})

	// Run evaluates once on start; the first scheduled scans follow one
	// at a time.
	for _, p := range projects {
		e.eventually("first scan of "+p, func() bool {
			// Past the gap between scheduled scans.
			e.clock.Advance(time.Millisecond)
			e.m.Evaluate(ctx)

			return e.scheduledScans(p) > 0
		})
	}

	return &e
}

func writeFile(t *testing.T, p, content string) {
	t.Helper()

	err := os.MkdirAll(filepath.Dir(p), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(p, []byte(content), 0o644)
	if err != nil {
		t.Fatal(err)
	}
}

func (e *env) eventually(what string, cond func() bool) {
	e.t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for !cond() {
		if time.Now().After(deadline) {
			e.t.Fatalf("timed out waiting for %s", what)
		}

		time.Sleep(5 * time.Millisecond)
	}
}

// scheduledScans counts the scheduled scans of project.
func (e *env) scheduledScans(project string) int {
	e.mu.Lock()
	defer e.mu.Unlock()

	n := 0

	for _, s := range e.scans {
		if s.Project == project && s.Scheduled {
			n++
		}
	}

	return n
}

func (e *env) scannedDirs(project string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()

	var out []string

	for _, s := range e.scans {
		if s.Project == project {
			out = append(out, s.Dirs...)
		}
	}

	return out
}

func (e *env) status(project string) activity.ProjectStatus {
	e.t.Helper()

	st, ok := e.m.Project(e.folder.ID, project)
	if !ok {
		e.t.Fatalf("project %s unknown", project)
	}

	return st
}

func (e *env) waitActive(project string) {
	e.t.Helper()

	e.eventually(project+" active", func() bool {
		return e.status(project).State == activity.Active
	})
}

func (e *env) indexed(project, p string) bool {
	e.t.Helper()

	proj, err := e.ix.Project(e.t.Context(), e.folder.ID, project)
	if err != nil {
		e.t.Fatal(err)
	}

	ent, err := e.ix.Entry(e.t.Context(), proj.ID, p)
	if errors.Is(err, index.ErrNotFound) {
		return false
	}

	if err != nil {
		e.t.Fatal(err)
	}

	return !ent.Deleted
}

func (e *env) waitIndexed(project, p string) {
	e.t.Helper()

	e.eventually(project+"/"+p+" indexed", func() bool { return e.indexed(project, p) })
}

func (e *env) waitGone(project, p string) {
	e.t.Helper()

	e.eventually(project+"/"+p+" tombstoned", func() bool { return !e.indexed(project, p) })
}

// activate makes a project active and waits for the scan that follows.
func (e *env) activate(project string) {
	e.t.Helper()

	// Counted before the state is read: a project that something else
	// (a sentinel event from setting up the test) activates after this
	// point is seen as not active yet, and its activation scan is counted
	// as the one to wait for.
	before := e.wholeScans(project)
	wasActive := e.status(project).State == activity.Active

	err := e.m.MarkActive(e.t.Context(), e.folder.ID, project, activity.ReasonRequest)
	if err != nil {
		e.t.Fatal(err)
	}

	e.waitActive(project)

	if !wasActive && e.status(project).Since.Equal(e.clock.Now()) {
		e.eventually(project+" scanned on activation", func() bool {
			return e.wholeScans(project) > before
		})
	}

	e.quiesce()
}

// quiesce waits until no scan has run for a while, so that the events of
// earlier writes are all handled.
func (e *env) quiesce() {
	e.t.Helper()

	count := func() int {
		e.mu.Lock()
		defer e.mu.Unlock()

		return len(e.scans)
	}

	for {
		n := count()

		time.Sleep(100 * time.Millisecond)

		if count() == n && e.fw.SinceLast() > backendLatency {
			return
		}
	}
}

// backendLatency is how long the watcher may hold an event back. inotify
// delivers at once; FSEvents batches and, under load, delays by more, so a
// test that wants everything said waits this long after the last event.
var backendLatency = func() time.Duration {
	if runtime.GOOS == "darwin" {
		return 2 * time.Second
	}

	return 0
}()

func (e *env) wholeScans(project string) int {
	e.mu.Lock()
	defer e.mu.Unlock()

	n := 0

	for _, s := range e.scans {
		if s.Project == project && !s.Scheduled && slices.Equal(s.Dirs, []string{""}) {
			n++
		}
	}

	return n
}

// rest lets project p go inactive by advancing the clock past the active
// timeout.
func (e *env) rest() {
	e.t.Helper()

	const project = "p"

	e.quiesce()

	e.clock.Advance(activity.DefaultActiveTimeout)
	e.m.Evaluate(e.t.Context())

	if got := e.status(project).State; got != activity.Inactive {
		e.t.Fatalf("%s is %s after the active timeout, want inactive", project, got)
	}
}

func (e *env) path(parts ...string) string {
	return filepath.Join(append([]string{e.parent}, parts...)...)
}

// A project goes from active to inactive to dormant on the documented
// timeouts, is scanned on the documented schedule while resting, and comes
// back when a scan finds a local change.
func TestStateTransitions(t *testing.T) {
	e := newEnv(t, nil, "p")
	ctx := t.Context()

	// The first scan indexed everything as new, which is not activity.
	if got := e.status("p").State; got != activity.Inactive {
		t.Fatalf("new project is %s, want inactive", got)
	}

	writeFile(t, e.path("p", "sub", "deep", "f"), "x")
	mkdir(t, e.path("p", ".git"))

	e.activate("p")

	dirs := e.m.WatchedDirs(e.folder.ID, "p")
	if !slices.Equal(dirs, []string{"", ".git", "sub", "sub/deep"}) {
		t.Errorf("active project watches %q", dirs)
	}

	// Activity within the timeout keeps it active.
	e.clock.Advance(23 * time.Hour)
	writeFile(t, e.path("p", "sub", "g"), "y")
	e.waitIndexed("p", "sub/g")
	e.quiesce()

	e.clock.Advance(23 * time.Hour)
	e.m.Evaluate(ctx)

	if got := e.status("p").State; got != activity.Active {
		t.Fatalf("project with recent activity is %s", got)
	}

	// 24h without activity: inactive, with only the sentinels watched.
	e.rest()

	if dirs := e.m.WatchedDirs(e.folder.ID, "p"); !slices.Equal(dirs, []string{"", ".git"}) {
		t.Errorf("inactive project watches %q, want the sentinels", dirs)
	}

	// Hourly scans for the first 3 days.
	since := e.status("p").Since
	before := e.scheduledScans("p")

	e.m.Evaluate(ctx)
	e.eventually("hourly scan", func() bool { return e.scheduledScans("p") > before })

	if got := e.status("p").NextScan.Sub(e.clock.Now()); got != time.Hour {
		t.Errorf("inactive project's next scan in %v, want 1h", got)
	}

	// Not due yet: nothing happens.
	before = e.scheduledScans("p")

	e.clock.Advance(30 * time.Minute)
	e.m.Evaluate(ctx)
	e.clock.Advance(30 * time.Minute)
	e.m.Evaluate(ctx)
	e.eventually("next hourly scan", func() bool { return e.scheduledScans("p") == before+1 })

	// Daily after 3 days.
	e.clock.Advance(3*24*time.Hour - e.clock.Now().Sub(since))
	e.m.Evaluate(ctx)
	e.eventually("scan on day 3", func() bool { return e.scheduledScans("p") > before+1 })

	if got := e.status("p").NextScan.Sub(e.clock.Now()); got != 24*time.Hour {
		t.Errorf("project inactive for 3 days next scanned in %v, want 24h", got)
	}

	// A week in the inactive state: dormant, scanned weekly.
	e.clock.Advance(7*24*time.Hour - e.clock.Now().Sub(since))
	e.m.Evaluate(ctx)

	st := e.status("p")
	if st.State != activity.Dormant {
		t.Fatalf("project inactive for a week is %s, want dormant", st.State)
	}

	if dirs := e.m.WatchedDirs(e.folder.ID, "p"); !slices.Equal(dirs, []string{"", ".git"}) {
		t.Errorf("dormant project watches %q, want the sentinels", dirs)
	}

	before = e.scheduledScans("p")

	e.m.Evaluate(ctx)
	e.eventually("dormant scan", func() bool { return e.scheduledScans("p") > before })

	if got := e.status("p").NextScan.Sub(e.clock.Now()); got != 7*24*time.Hour {
		t.Errorf("dormant project next scanned in %v, want a week", got)
	}

	// An edit the sentinels cannot see is found by the next scan, which
	// makes the project active.
	writeFile(t, e.path("p", "sub", "deep", "f"), "edited")
	time.Sleep(50 * time.Millisecond)

	if got := e.status("p").State; got != activity.Dormant {
		t.Fatalf("an edit below the root woke the project: %s", got)
	}

	e.clock.Advance(7 * 24 * time.Hour)
	e.m.Evaluate(ctx)
	e.waitActive("p")

	// The state survives in the database.
	var state string

	err := e.conn.QueryRowContext(ctx, `
SELECT a.state FROM project_activity AS a JOIN project AS p ON p.id = a.project
WHERE p.name = 'p'`).Scan(&state)
	if err != nil {
		t.Fatal(err)
	}

	if state != string(activity.Active) {
		t.Errorf("stored state %q", state)
	}
}

// Scheduled scans of resting projects run one at a time, ScanGap apart.
func TestScheduledScansAreSpreadOut(t *testing.T) {
	e := newEnv(t, func(o *activity.Options) { o.ScanGap = time.Minute }, "a")
	ctx := t.Context()

	for _, p := range []string{"b", "c"} {
		writeFile(t, e.path(p, "f"), p)

		err := e.m.MarkActive(ctx, e.folder.ID, p, activity.ReasonRequest)
		if err != nil {
			t.Fatal(err)
		}
	}

	// The writes' events must be handled before the projects rest, or
	// they wake them again afterwards.
	e.quiesce()

	e.clock.Advance(activity.DefaultActiveTimeout)
	e.m.Evaluate(ctx)

	// That evaluation may itself have started a scheduled scan of a; it
	// has to be counted before the gap is measured.
	e.quiesce()

	// Every project is due now; only one scan starts per gap.
	total := func() int { return e.scheduledScans("a") + e.scheduledScans("b") + e.scheduledScans("c") }
	start := total()

	e.clock.Advance(time.Hour)

	for range 5 {
		e.m.Evaluate(ctx)
	}

	e.eventually("one scan", func() bool { return total() == start+1 })
	time.Sleep(50 * time.Millisecond)
	e.m.Evaluate(ctx)

	if got := total(); got != start+1 {
		t.Fatalf("%d scans started within one gap", got-start)
	}

	e.clock.Advance(time.Minute)
	e.m.Evaluate(ctx)
	e.eventually("second scan", func() bool { return total() == start+2 })
}

// git status in a resting project wakes it through the .git sentinel.
func TestGitStatusWakesRestingProject(t *testing.T) {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}

	e := newEnv(t, nil, "p", "q")

	git := func(args ...string) {
		t.Helper()

		cmd := exec.Command(gitPath, append([]string{
			"-c", "user.name=test", "-c", "user.email=test@example.com",
		}, args...)...)
		cmd.Dir = e.path("p")

		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_CONFIG_NOSYSTEM=1")

		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	git("init", "-q")
	git("add", "README")
	git("commit", "-q", "-m", "initial")

	e.activate("p")
	e.rest()

	if dirs := e.m.WatchedDirs(e.folder.ID, "p"); !slices.Equal(dirs, []string{"", ".git"}) {
		t.Fatalf("resting project watches %q", dirs)
	}

	// git log touches nothing in .git, and does not wake it.
	git("log", "-q")

	// q's root sentinel fires after git log, so once q is awake, the
	// events from git log have been handled.
	writeFile(t, e.path("q", "new"), "x")
	e.waitActive("q")

	if got := e.status("p").State; got != activity.Inactive {
		t.Fatalf("git log woke the project: %s", got)
	}

	git("status")
	e.waitActive("p")
}

// Top-level changes wake a resting project through the root sentinel,
// except in ignored entries.
func TestRootSentinel(t *testing.T) {
	e := newEnv(t, nil, "p", "q")

	e.activate("p")
	e.activate("q")
	e.rest()

	if e.status("q").State != activity.Inactive {
		t.Fatal("q not resting")
	}

	// node_modules is ignored by default.
	mkdir(t, e.path("p", "node_modules", "dep"))
	writeFile(t, e.path("q", "new"), "x")
	e.waitActive("q")

	if got := e.status("p").State; got != activity.Inactive {
		t.Fatalf("an ignored directory woke the project: %s", got)
	}

	writeFile(t, e.path("p", "notes.txt"), "x")
	e.waitActive("p")
	e.waitIndexed("p", "notes.txt")
}

func mkdir(t *testing.T, p string) {
	t.Helper()

	err := os.MkdirAll(p, 0o755)
	if err != nil {
		t.Fatal(err)
	}
}

// In an active project, a new directory is watched and then scanned, a
// directory moved in is scanned, and a renamed directory is watched again
// under its new name.
func TestWatchingActiveProject(t *testing.T) {
	e := newEnv(t, nil, "p")

	writeFile(t, e.path("p", "sub", "f"), "x")
	e.activate("p")
	e.waitIndexed("p", "sub/f")

	// Created all at once: the subdirectories exist before any watch
	// does, and are found by the scan.
	writeFile(t, e.path("p", "a", "b", "c", "f"), "x")
	e.waitIndexed("p", "a/b/c/f")
	e.eventually("a/b/c watched", func() bool {
		return slices.Contains(e.m.WatchedDirs(e.folder.ID, "p"), "a/b/c")
	})

	// A file written in the new directory afterwards is seen through its
	// watch.
	writeFile(t, e.path("p", "a", "b", "c", "g"), "y")
	e.waitIndexed("p", "a/b/c/g")

	// Moved in from outside the tree.
	outside := filepath.Join(t.TempDir(), "moved")
	writeFile(t, filepath.Join(outside, "deep", "h"), "z")

	err := os.Rename(outside, e.path("p", "moved"))
	if err != nil {
		t.Fatal(err)
	}

	e.waitIndexed("p", "moved/deep/h")
	e.eventually("moved/deep watched", func() bool {
		return slices.Contains(e.m.WatchedDirs(e.folder.ID, "p"), "moved/deep")
	})

	// A watched directory renamed: the old paths go, the new ones are
	// watched.
	err = os.Rename(e.path("p", "a"), e.path("p", "renamed"))
	if err != nil {
		t.Fatal(err)
	}

	e.waitIndexed("p", "renamed/b/c/f")
	e.waitGone("p", "a/b/c/f")
	e.eventually("renamed watched", func() bool {
		dirs := e.m.WatchedDirs(e.folder.ID, "p")

		return slices.Contains(dirs, "renamed/b/c") && !slices.Contains(dirs, "a/b/c")
	})

	writeFile(t, e.path("p", "renamed", "b", "c", "after"), "w")
	e.waitIndexed("p", "renamed/b/c/after")

	// Removed.
	err = os.RemoveAll(e.path("p", "moved"))
	if err != nil {
		t.Fatal(err)
	}

	e.waitGone("p", "moved/deep/h")
	e.eventually("moved unwatched", func() bool {
		return !slices.Contains(e.m.WatchedDirs(e.folder.ID, "p"), "moved")
	})
}

// A project directory created in the parent folder is a new, active
// project; one removed is tombstoned.
func TestProjectsComeAndGo(t *testing.T) {
	e := newEnv(t, nil, "p")

	writeFile(t, e.path("fresh", "f"), "x")
	e.eventually("fresh registered", func() bool {
		_, ok := e.m.Project(e.folder.ID, "fresh")

		return ok
	})
	e.waitActive("fresh")
	e.waitIndexed("fresh", "f")

	err := os.RemoveAll(e.path("fresh"))
	if err != nil {
		t.Fatal(err)
	}

	e.waitGone("fresh", "f")

	// .ladulas-sync is not a project.
	writeFile(t, e.path(".ladulas-sync", "tmp"), "x")
	time.Sleep(50 * time.Millisecond)

	if _, ok := e.m.Project(e.folder.ID, ".ladulas-sync"); ok {
		t.Error(".ladulas-sync registered as a project")
	}
}

// Events lost to an overflow are made up for by rescanning, and
// rewatching, every active project.
func TestOverflowRescansActiveProjects(t *testing.T) {
	e := newEnv(t, nil, "p", "q")

	e.activate("p")

	// Lost: the kernel queue overflowed while these happened.
	e.fw.Drop(true)
	writeFile(t, e.path("p", "lost", "f"), "x")
	writeFile(t, e.path("q", "lost"), "x")
	// Longer than any backend holds events back: an event delivered after
	// the drop ends is not lost.
	time.Sleep(50*time.Millisecond + backendLatency)
	e.fw.Drop(false)

	if e.indexed("p", "lost/f") {
		t.Fatal("dropped event was seen")
	}

	before := len(e.scannedDirs("q"))

	e.fw.Inject(watch.ErrOverflow)

	e.waitIndexed("p", "lost/f")
	e.eventually("lost watched", func() bool {
		return slices.Contains(e.m.WatchedDirs(e.folder.ID, "p"), "lost")
	})

	writeFile(t, e.path("p", "lost", "g"), "y")
	e.waitIndexed("p", "lost/g")

	// Only active projects are rescanned.
	if got := len(e.scannedDirs("q")); got != before {
		t.Errorf("resting project scanned on overflow")
	}
}

// Running out of watches demotes the rest of the project, which is then
// polled.
func TestWatchLimitDemotesRestOfProject(t *testing.T) {
	e := newEnvWithFiles(t, nil, []string{"p/a/x/f", "p/b/x/f", "p/c/x/f", "p/d/x/f"}, "p")
	ctx := t.Context()

	// Room for the root and two more directories.
	e.fw.SetLimit(e.fw.Watched() + 2)
	e.activate("p")

	st := e.status("p")

	var limited []string

	for _, d := range st.Demoted {
		if d.Reason == activity.DemotedByWatchLimit {
			limited = append(limited, d.Path)
		}
	}

	dirs := e.m.WatchedDirs(e.folder.ID, "p")
	if len(dirs) != 3 || len(limited) == 0 {
		t.Fatalf("watched %q, demoted %+v", dirs, st.Demoted)
	}

	// Every directory is either watched or under a demoted one.
	for _, d := range []string{"", "a", "a/x", "b", "b/x", "c", "c/x", "d", "d/x"} {
		covered := slices.Contains(dirs, d) || slices.ContainsFunc(limited, func(l string) bool {
			return d == l || len(d) > len(l) && d[:len(l)+1] == l+"/"
		})
		if !covered {
			t.Errorf("%q neither watched nor demoted", d)
		}
	}

	// A change in a demoted directory is found by the poll.
	polled := limited[len(limited)-1] + "/polled"

	writeFile(t, e.path("p", polled), "x")
	time.Sleep(50 * time.Millisecond)

	if e.indexed("p", polled) {
		t.Fatal("change in a demoted directory seen before the poll")
	}

	e.clock.Advance(activity.DefaultPollInterval)
	e.m.Evaluate(ctx)
	e.waitIndexed("p", polled)
}

// The manager's own budget behaves like ENOSPC.
func TestWatchBudget(t *testing.T) {
	e := newEnvWithFiles(t, func(o *activity.Options) { o.MaxWatches = 1 }, []string{"p/a/f"}, "p")

	e.activate("p")

	st := e.status("p")
	if dirs := e.m.WatchedDirs(e.folder.ID, "p"); !slices.Equal(dirs, []string{""}) {
		t.Errorf("watched %q", dirs)
	}

	if len(st.Demoted) != 1 || st.Demoted[0].Path != "a" ||
		st.Demoted[0].Reason != activity.DemotedByWatchLimit {
		t.Errorf("demoted %+v", st.Demoted)
	}
}

// Directories matched by a demotion rule or holding many data files are
// polled, not watched.
func TestDemotedDirectoriesArePolled(t *testing.T) {
	e := newEnvWithFiles(t, func(o *activity.Options) { o.DataFileThreshold = 3 }, []string{
		"p/vendor/lib/f.go",
		"p/data/1.json", "p/data/2.json", "p/data/3.json", "p/data/4.json",
		"p/few/1.json",
	}, "p")
	ctx := t.Context()

	e.activate("p")

	st := e.status("p")
	reasons := map[string]scanner.DemotionReason{}

	for _, d := range st.Demoted {
		reasons[d.Path] = d.Reason
	}

	if reasons["vendor"] != scanner.DemotedByRule || reasons["data"] != scanner.DemotedByDataFiles ||
		len(reasons) != 2 {
		t.Fatalf("demoted %+v", st.Demoted)
	}

	dirs := e.m.WatchedDirs(e.folder.ID, "p")
	if !slices.Equal(dirs, []string{"", "few"}) {
		t.Errorf("watched %q", dirs)
	}

	e.waitIndexed("p", "vendor/lib/f.go")

	writeFile(t, e.path("p", "vendor", "lib", "g.go"), "x")
	writeFile(t, e.path("p", "data", "5.json"), "{}")
	time.Sleep(50 * time.Millisecond)

	if e.indexed("p", "vendor/lib/g.go") || e.indexed("p", "data/5.json") {
		t.Fatalf("change in a demoted directory seen before the poll: %+v", e.scans)
	}

	e.clock.Advance(activity.DefaultPollInterval)
	e.m.Evaluate(ctx)
	e.waitIndexed("p", "vendor/lib/g.go")
	e.waitIndexed("p", "data/5.json")

	// Resting projects are not polled.
	e.rest()
	writeFile(t, e.path("p", "vendor", "lib", "h.go"), "x")
	e.clock.Advance(activity.DefaultPollInterval)

	before := len(e.scannedDirs("p"))

	e.m.Evaluate(ctx)
	time.Sleep(50 * time.Millisecond)

	for _, d := range e.scannedDirs("p")[before:] {
		if d == "vendor" {
			t.Error("resting project polled")
		}
	}
}

// writeAsSync writes a file the way ladulas-sync applies one: to a temporary
// file in .ladulas-sync, renamed into place, with the write announced first.
func (e *env) writeAsSync(dst, content string) {
	e.t.Helper()

	tmp := e.path(".ladulas-sync", "apply.tmp")

	err := os.WriteFile(tmp, []byte(content), 0o644)
	if err != nil {
		e.t.Fatal(err)
	}

	done := e.m.ExpectWrite(dst)

	err = os.Rename(tmp, dst)
	if err != nil {
		e.t.Fatal(err)
	}

	done()
}

// ladulas-sync's own writes cause no activity, in resting and active projects
// alike; a later edit of the same file does.
func TestEchoSuppression(t *testing.T) {
	e := newEnv(t, nil, "p", "q", "r")

	e.activate("p")
	e.activate("q")
	e.activate("r")
	e.rest()
	e.activate("q")

	// Resting: a write at the root would fire the sentinel.
	e.writeAsSync(e.path("p", "applied"), "from a peer")

	// Active: a write would be scanned.
	e.writeAsSync(e.path("q", "applied"), "from a peer")

	// Events are handled in order, so once r has woken up, the echoes
	// have been handled too.
	writeFile(t, e.path("r", "edit"), "x")
	e.waitActive("r")
	time.Sleep(50 * time.Millisecond)

	if got := e.status("p").State; got != activity.Inactive {
		t.Errorf("ladulas-sync's own write woke a resting project: %s", got)
	}

	if slices.Contains(e.scannedDirs("q"), "applied") {
		t.Errorf("ladulas-sync's own write was scanned in an active project")
	}

	if e.indexed("q", "applied") {
		t.Errorf("ladulas-sync's own write was indexed by a scan")
	}

	// An edit afterwards is the user's.
	writeFile(t, e.path("q", "applied"), "edited by the user")
	e.waitIndexed("q", "applied")

	writeFile(t, e.path("p", "applied"), "edited by the user")
	e.waitActive("p")
}
