package daemon_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/hugowetterberg/ladulas/internal/sync/config"
	"github.com/hugowetterberg/ladulas/internal/sync/daemon"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/db"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
)

// TestNoMigrationAtStartUp: the daemon refuses a database that needs
// migrating, a new one included, and opens once the deliberate step ran.
func TestNoMigrationAtStartUp(t *testing.T) {
	cfg, err := daemontest.NewConfig(t).Resolve()
	if err != nil {
		t.Fatal(err)
	}

	opts := daemon.Options{
		Config: cfg,
		Route:  stillRoute{},
		Self:   peering.Machine{ID: "SHA256:self", Name: "self"},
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
