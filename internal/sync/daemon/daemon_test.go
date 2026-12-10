package daemon_test

import (
	"errors"
	"os"
	"testing"
	"testing/fstest"

	"github.com/hugowetterberg/ladulas/internal/sync/config"
	"github.com/hugowetterberg/ladulas/internal/sync/daemon"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/db"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

func TestTwoDaemonsSideBySide(t *testing.T) {
	a := daemontest.Start(t, "a")
	b := daemontest.Start(t, "b")

	for _, inst := range []*daemontest.Instance{a, b} {
		info, err := inst.Client.Daemon.GetInfo(t.Context(), &localv1.GetInfoRequest{})
		if err != nil {
			t.Fatalf("%s: GetInfo: %v", inst.Name, err)
		}

		if info.GetStateDir() != inst.Config.StateDir {
			t.Errorf("%s: state dir = %q, want %q",
				inst.Name, info.GetStateDir(), inst.Config.StateDir)
		}

		if info.GetSchemaVersion() == "" {
			t.Errorf("%s: no schema version", inst.Name)
		}

		if int(info.GetPid()) != os.Getpid() {
			t.Errorf("%s: pid = %d", inst.Name, info.GetPid())
		}

		st, err := os.Stat(inst.Config.DatabasePath())
		if err != nil {
			t.Fatalf("%s: database: %v", inst.Name, err)
		}

		if st.Size() == 0 {
			t.Errorf("%s: empty database", inst.Name)
		}

		for _, dir := range []string{inst.Config.StateDir, inst.Config.ConfigDir} {
			st, err := os.Stat(dir)
			if err != nil {
				t.Fatal(err)
			}

			if st.Mode().Perm() != 0o700 {
				t.Errorf("%s: %s has mode %v", inst.Name, dir, st.Mode().Perm())
			}
		}
	}
}

func TestStateDirLocked(t *testing.T) {
	a := daemontest.Start(t, "a")

	_, _, err := daemontest.Open(t, "a2", daemontest.WithConfig(config.Config{
		StateDir: a.Config.StateDir,
	}))
	if !errors.Is(err, daemon.ErrAlreadyRunning) {
		t.Fatalf("err = %v, want ErrAlreadyRunning", err)
	}
}

func TestSocketInUse(t *testing.T) {
	a := daemontest.Start(t, "a")

	_, _, err := daemontest.Open(t, "b", daemontest.WithConfig(config.Config{
		SocketPath: a.Config.SocketPath,
	}))
	if !errors.Is(err, daemon.ErrAlreadyRunning) {
		t.Fatalf("err = %v, want ErrAlreadyRunning", err)
	}

	// The refused daemon must not have removed a's socket.
	_, err = a.Client.Daemon.GetInfo(t.Context(), &localv1.GetInfoRequest{})
	if err != nil {
		t.Fatalf("a no longer answers: %v", err)
	}
}

func TestStaleSocketReplaced(t *testing.T) {
	cfg := daemontest.NewConfig(t)

	err := os.WriteFile(cfg.SocketPath, nil, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	a := daemontest.Start(t, "a", daemontest.WithConfig(cfg))

	_, err = a.Client.Daemon.GetInfo(t.Context(), &localv1.GetInfoRequest{})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRestartKeepsState(t *testing.T) {
	a := daemontest.Start(t, "a")

	err := a.Stop()
	if err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(a.Config.SocketPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("socket left behind after stop: %v", err)
	}

	again := daemontest.Start(t, "a", daemontest.WithConfig(a.Config))

	_, err = again.Client.Daemon.GetInfo(t.Context(), &localv1.GetInfoRequest{})
	if err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeTakesBackup(t *testing.T) {
	// The daemon needs its real schema to start, so the two releases are
	// today's migrations plus one, and plus two.
	v1 := fstest.MapFS{
		"29990101000000_a.sql": {Data: []byte(`CREATE TABLE a(x INTEGER) STRICT;`)},
	}
	v2 := fstest.MapFS{
		"29990101000000_a.sql": v1["29990101000000_a.sql"],
		"29990201000000_b.sql": {Data: []byte(`CREATE TABLE b(x INTEGER) STRICT;`)},
	}

	current, err := db.LoadMigrations(db.Migrations())
	if err != nil {
		t.Fatal(err)
	}

	for _, m := range current {
		v1[m.ID+".sql"] = &fstest.MapFile{Data: []byte(m.SQL)}
		v2[m.ID+".sql"] = &fstest.MapFile{Data: []byte(m.SQL)}
	}

	a := daemontest.Start(t, "a", daemontest.WithMigrations(v1))

	err = a.Stop()
	if err != nil {
		t.Fatal(err)
	}

	again := daemontest.Start(t, "a",
		daemontest.WithConfig(a.Config), daemontest.WithMigrations(v2))

	if v := again.Daemon.Info().SchemaVersion; v != "29990201000000_b" {
		t.Fatalf("schema version = %q", v)
	}

	entries, err := os.ReadDir(a.Config.BackupDir())
	if err != nil {
		t.Fatal(err)
	}

	if len(entries) != 1 {
		t.Fatalf("backups = %v", entries)
	}
}

func TestNewerSchemaRefused(t *testing.T) {
	// What a newer release would embed: today's migrations plus one more.
	newer := fstest.MapFS{
		"29990101000000_new.sql": {Data: []byte(`CREATE TABLE b(x INTEGER) STRICT;`)},
	}

	current, err := db.LoadMigrations(db.Migrations())
	if err != nil {
		t.Fatal(err)
	}

	for _, m := range current {
		newer[m.ID+".sql"] = &fstest.MapFile{Data: []byte(m.SQL)}
	}

	a := daemontest.Start(t, "a", daemontest.WithMigrations(newer))

	err = a.Stop()
	if err != nil {
		t.Fatal(err)
	}

	// The binary's own embedded migrations don't know the newer one.
	_, _, err = daemontest.Open(t, "a", daemontest.WithConfig(a.Config))
	if !errors.Is(err, db.ErrSchemaTooNew) {
		t.Fatalf("err = %v, want ErrSchemaTooNew", err)
	}

	if _, err := os.Stat(a.Config.SocketPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("refused daemon left a socket: %v", err)
	}
}
