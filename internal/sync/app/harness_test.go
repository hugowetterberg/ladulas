package app_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/activity"
	"github.com/hugowetterberg/ladulas/internal/sync/app"
	"github.com/hugowetterberg/ladulas/internal/sync/config"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
	"github.com/hugowetterberg/ladulas/internal/sync/status"
)

const (
	folderID = "shared"
	project  = "proj"
	// largeLimit stands in for the 100 MB limit.
	largeLimit = 1024
	// staleAge stands in for the stale lock age.
	staleAge = time.Minute
)

// peer is a daemon with one parent folder holding one project, shared
// with the other peers of a test by its folder ID.
type peer struct {
	*daemontest.Instance

	t      *testing.T
	name   string
	root   string
	folder index.Folder
	sync   filesync.Options
}

func startPeer(t *testing.T, name string) *peer {
	t.Helper()

	return startPeerWith(t, name, filesync.Options{})
}

func startPeerWith(t *testing.T, name string, sync filesync.Options) *peer {
	t.Helper()

	p := peer{t: t, name: name, root: filepath.Join(t.TempDir(), "tree-"+name), sync: sync}

	must(t, os.MkdirAll(filepath.Join(p.root, project), 0o755))

	p.start(daemontest.NewConfig(t))

	return &p
}

func logLevel() slog.Level {
	if os.Getenv("PSYNC_TEST_DEBUG") != "" {
		return slog.LevelDebug
	}

	return slog.LevelWarn
}

func (p *peer) start(cfg config.Config) {
	p.t.Helper()

	p.Instance = daemontest.Start(p.t, p.name,
		daemontest.WithConfig(cfg),
		daemontest.WithLargeFileLimit(largeLimit),
		daemontest.WithStatus(status.Options{StaleLockAge: staleAge}),
		daemontest.WithSync(p.sync),
		daemontest.WithLogLevel(logLevel()))

	// The other peers know this one by its address.
	p.Config.PeerAddr = p.PeerAddr()

	must(p.t, scanner.PrepareFolder(p.root))

	ctx := p.t.Context()

	folders, err := p.Daemon.Index().Folders(ctx)
	must(p.t, err)

	if len(folders) == 1 {
		p.folder = folders[0]
	} else {
		p.folder, err = p.Daemon.Index().AddFolder(ctx, folderID, p.root)
		must(p.t, err)
	}

	must(p.t, p.Daemon.Activity().SyncFolders(ctx))
	p.Daemon.Sync().Wake()

	eventually(p.t, p.name+"'s folder is ready", func() bool {
		ready, err := p.Daemon.Sync().FolderReady(ctx, folderID)
		must(p.t, err)

		return ready
	})
}

func (p *peer) stop() {
	p.t.Helper()

	must(p.t, p.Stop())
}

func (p *peer) resume() {
	p.t.Helper()

	p.start(p.Config)
}

// path is the absolute path of a slash-separated path in the project.
func (p *peer) path(rel string) string {
	return filepath.Join(p.root, project, filepath.FromSlash(rel))
}

func (p *peer) write(rel, content string) {
	p.t.Helper()

	must(p.t, os.MkdirAll(filepath.Dir(p.path(rel)), 0o755))
	must(p.t, os.WriteFile(p.path(rel), []byte(content), 0o644))
}

func (p *peer) read(rel string) (string, bool) {
	data, err := os.ReadFile(p.path(rel))
	if err != nil {
		return "", false
	}

	return string(data), true
}

// scan scans the project, as a watcher or an agent would have it.
func (p *peer) scan() {
	p.t.Helper()

	_, err := p.Daemon.Scanner().ScanDir(p.t.Context(), p.folder, project, "")
	must(p.t, err)

	p.Daemon.Sync().Notify()
}

// settle scans and waits until every connected peer has the project.
func (p *peer) settle() {
	p.t.Helper()

	p.scan()

	ctx, cancel := context.WithTimeout(p.t.Context(), 20*time.Second)
	defer cancel()

	_, err := p.Daemon.Sync().WaitInSync(ctx, folderID, project)
	must(p.t, err)
}

func (p *peer) markActive() {
	p.t.Helper()

	must(p.t, p.Daemon.Activity().MarkActive(p.t.Context(), p.folder.ID, project, activity.ReasonRequest))
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(20 * time.Second)

	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}

		time.Sleep(50 * time.Millisecond)
	}
}

func hasContent(p *peer, rel, want string) func() bool {
	return func() bool {
		got, ok := p.read(rel)

		return ok && got == want
	}
}

func must(tb testing.TB, err error) {
	tb.Helper()

	if err != nil {
		tb.Fatal(err)
	}
}

// connected waits until the peers have their sync streams open.
func connected(t *testing.T, a, b *peer) {
	t.Helper()

	eventually(t, "the peers connect", func() bool {
		return a.Daemon.Sync().Connected(b.ID()) && b.Daemon.Sync().Connected(a.ID())
	})
}

// desk is a workstation running the app, and a headless peer that
// granted it admin.
type desk struct {
	workstation *peer
	headless    *peer
	backend     *app.Backend
}

func newDesk(t *testing.T) *desk {
	t.Helper()

	return newDeskWith(t, filesync.Options{})
}

// newDeskWith starts a desk whose headless peer has the file sync
// options hsync.
func newDeskWith(t *testing.T, hsync filesync.Options) *desk {
	t.Helper()

	w := startPeer(t, "workstation")
	h := startPeerWith(t, "headless", hsync)

	daemontest.Pair(t, w.Instance, h.Instance)
	connected(t, w, h)

	_, err := h.Client.Admin.GrantAdmin(t.Context(), &localv1.GrantAdminRequest{Id: w.ID()})
	must(t, err)

	return &desk{workstation: w, headless: h, backend: app.NewBackend(w.Config.SocketPath)}
}

// machine is one side of a desk test: the machine the app operates on,
// the session it does so with, and the other machine.
type machine struct {
	*peer

	session *app.Session
	other   *peer
}

// targets runs a test once against the workstation itself and once
// against the headless peer through remote admin.
func targets(t *testing.T, test func(t *testing.T, d *desk, m machine)) {
	t.Helper()

	t.Run("local", func(t *testing.T) {
		d := newDesk(t)
		test(t, d, machine{peer: d.workstation, session: d.backend.Session(app.Local), other: d.headless})
	})

	t.Run("headless", func(t *testing.T) {
		d := newDesk(t)
		test(t, d, machine{
			peer: d.headless, session: d.backend.Session(app.Target(d.headless.ID())), other: d.workstation,
		})
	})
}

// yes and no answer confirmations as a click would, and record that
// they were asked.
type answers struct {
	asked []app.Confirmation
}

func (a *answers) yes(_ context.Context, c app.Confirmation) bool {
	a.asked = append(a.asked, c)

	return true
}

func (a *answers) no(_ context.Context, c app.Confirmation) bool {
	a.asked = append(a.asked, c)

	return false
}
