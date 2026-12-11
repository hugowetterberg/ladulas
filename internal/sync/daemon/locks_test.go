package daemon_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/hugowetterberg/ladulas/internal/sync/config"
	"github.com/hugowetterberg/ladulas/internal/sync/daemon"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/db"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
)

// peerListener is where ladulasd would hand in peers' calls; here nothing
// does.
func peerListener(t *testing.T) net.Listener {
	t.Helper()

	var lc net.ListenConfig

	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = l.Close()
	})

	return l
}

// TestNoMigrationAtStartUp: the daemon refuses a database that needs
// migrating, a new one included, and opens once the deliberate step ran.
func TestNoMigrationAtStartUp(t *testing.T) {
	cfg, err := daemontest.NewConfig(t).Resolve()
	if err != nil {
		t.Fatal(err)
	}

	opts := daemon.Options{
		Config:       cfg,
		Route:        stillRoute{},
		Self:         peering.Machine{ID: "SHA256:self", Name: "self"},
		PeerListener: peerListener(t),
	}

	_, err = daemon.Open(t.Context(), opts)
	if !errors.Is(err, db.ErrMigrationsPending) {
		t.Fatalf("open before migrating: %v, want ErrMigrationsPending", err)
	}

	res, err := daemon.Migrate(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Applied) == 0 {
		t.Fatal("migrate applied nothing to a new database")
	}

	d, err := daemon.Open(t.Context(), opts)
	if err != nil {
		t.Fatalf("open after migrating: %v", err)
	}

	// Migrating under a daemon that holds the locks is refused.
	_, err = daemon.Migrate(t.Context(), opts)
	if !errors.Is(err, daemon.ErrAlreadyRunning) {
		t.Errorf("migrate under a running daemon: %v, want ErrAlreadyRunning", err)
	}

	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestPsyncKeptOut: with psync's lock held, as by a psync daemon still
// running, ladulas-sync does not start; and while ladulas-sync runs, psync's
// lock is taken, so a psync starting later finds it held.
func TestPsyncKeptOut(t *testing.T) {
	cfg, err := daemontest.NewConfig(t).Resolve()
	if err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(cfg.PsyncStateDir, 0o700); err != nil {
		t.Fatal(err)
	}

	opts := daemon.Options{Config: cfg}

	held := lock(t, cfg.PsyncLockPath())

	_, err = daemon.Migrate(t.Context(), opts)
	if !errors.Is(err, daemon.ErrPsyncRunning) {
		t.Fatalf("migrate beside psync: %v, want ErrPsyncRunning", err)
	}

	if err := held.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := daemon.Migrate(t.Context(), opts); err != nil {
		t.Fatal(err)
	}

	opts.Route = stillRoute{}
	opts.Self = peering.Machine{ID: "SHA256:self", Name: "self"}
	opts.PeerListener = peerListener(t)

	d, err := daemon.Open(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = d.Close() }()

	f, err := os.OpenFile(cfg.PsyncLockPath(), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = f.Close() }()

	err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if !errors.Is(err, unix.EWOULDBLOCK) {
		t.Errorf("psync's lock while ladulas-sync runs: %v, want it held", err)
	}

	if _, err := os.Stat(filepath.Join(cfg.StateDir, config.LockName)); err != nil {
		t.Errorf("own lock file: %v", err)
	}
}

func lock(t *testing.T, path string) *os.File {
	t.Helper()

	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}

	return f
}

// stillRoute is a route that never says anything: a daemon opened but not
// served needs no peers.
type stillRoute struct{}

func (stillRoute) Watch(ctx context.Context, _ func(peering.View)) error {
	<-ctx.Done()

	return nil
}

func (stillRoute) Transport(string) http.RoundTripper {
	return http.DefaultTransport
}

// TestMigrateRenamesStateDir: migrate gives every parent folder's psync
// directory Ladulås's name, and leaves a folder whose disk is not there,
// and one already renamed, as they are, saying so of the first
// (decision BN).
func TestMigrateRenamesStateDir(t *testing.T) {
	cfg, err := daemontest.NewConfig(t).Resolve()
	if err != nil {
		t.Fatal(err)
	}

	opts := daemon.Options{Config: cfg}

	_, err = daemon.Migrate(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}

	old, current, missing := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "unmounted")

	must := func(err error) {
		t.Helper()

		if err != nil {
			t.Fatal(err)
		}
	}

	must(os.Mkdir(filepath.Join(old, pathsafe.LegacyStateDir), 0o700))
	must(os.WriteFile(filepath.Join(old, pathsafe.LegacyStateDir, "clock"), nil, 0o600))
	must(os.Mkdir(filepath.Join(current, pathsafe.StateDir), 0o700))

	conn, _, err := db.Open(t.Context(), cfg.DatabasePath(), db.OpenOptions{})
	must(err)

	ix := index.New(conn)

	for i, p := range []string{old, current, missing} {
		_, err := ix.AddFolder(t.Context(), fmt.Sprintf("folder-%d", i), p)
		must(err)
	}

	must(conn.Close())

	res, err := daemon.Migrate(t.Context(), opts)
	must(err)

	// The renamed folder and the one whose disk is not there are
	// reported; the one already renamed is not.
	want := map[string]scanner.StateDirMove{old: scanner.StateDirMoved, missing: scanner.StateDirAbsent}

	if len(res.StateDirs) != len(want) {
		t.Errorf("state directories: %+v", res.StateDirs)
	}

	for _, d := range res.StateDirs {
		if move, ok := want[d.Path]; !ok || d.Move != move || d.Err != nil {
			t.Errorf("state directory of %s: %+v", d.Path, d)
		}
	}

	_, err = os.Stat(filepath.Join(old, pathsafe.StateDir, "clock"))
	if err != nil {
		t.Errorf("not renamed: %v", err)
	}

	res, err = daemon.Migrate(t.Context(), opts)
	must(err)

	if len(res.StateDirs) != 1 || res.StateDirs[0].Path != missing {
		t.Errorf("second migrate: %+v", res.StateDirs)
	}
}
