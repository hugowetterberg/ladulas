package db_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/db"
)

func migFS(files map[string]string) fstest.MapFS {
	m := fstest.MapFS{}
	for name, body := range files {
		m[name] = &fstest.MapFile{Data: []byte(body)}
	}

	return m
}

var (
	v1 = map[string]string{
		"20260101000000_first.sql": `CREATE TABLE a(x INTEGER) STRICT;`,
	}
	v2 = map[string]string{
		"20260101000000_first.sql":  `CREATE TABLE a(x INTEGER) STRICT;`,
		"20260201000000_second.sql": `CREATE TABLE b(y INTEGER) STRICT;`,
	}
)

func open(
	t *testing.T, dir string, files map[string]string,
) (*sql.DB, *db.MigrateResult, error) {
	t.Helper()

	conn, res, err := db.Open(t.Context(),
		filepath.Join(dir, "psync.db"),
		db.OpenOptions{
			Migrations: migFS(files),
			MigrateOptions: db.MigrateOptions{
				BackupDir: filepath.Join(dir, "backups"),
			},
		})
	if err == nil {
		t.Cleanup(func() { _ = conn.Close() })
	}

	return conn, res, err
}

func backups(t *testing.T, dir string) []string {
	t.Helper()

	entries, err := os.ReadDir(filepath.Join(dir, "backups"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		t.Fatal(err)
	}

	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}

	return names
}

// hasTableB reports whether the database holds table b, the one the second
// migration creates.
func hasTableB(t *testing.T, conn *sql.DB) bool {
	t.Helper()

	var n int

	err := conn.QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM sqlite_schema WHERE type='table' AND name='b'`).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}

	return n == 1
}

func TestEmbeddedMigrationsCreateDatabase(t *testing.T) {
	dir := t.TempDir()

	conn, res, err := db.Open(t.Context(), filepath.Join(dir, "psync.db"),
		db.OpenOptions{MigrateOptions: db.MigrateOptions{
			BackupDir: filepath.Join(dir, "backups"),
		}})
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	defer func() { _ = conn.Close() }()

	if len(res.Applied) == 0 || res.SchemaVersion == "" {
		t.Fatalf("expected migrations to be applied, got %+v", res)
	}

	if res.BackupPath != "" {
		t.Errorf("a new database should not be backed up, got %q", res.BackupPath)
	}

	var created string

	err = conn.QueryRowContext(t.Context(),
		`SELECT value FROM meta WHERE key = 'created_at'`).Scan(&created)
	if err != nil {
		t.Fatalf("read meta: %v", err)
	}

	var mode string

	err = conn.QueryRowContext(t.Context(), `PRAGMA journal_mode`).Scan(&mode)
	if err != nil || mode != "wal" {
		t.Errorf("journal mode = %q, %v; want wal", mode, err)
	}
}

func TestUpgradeBacksUpFirst(t *testing.T) {
	dir := t.TempDir()

	conn, res, err := open(t, dir, v1)
	if err != nil {
		t.Fatal(err)
	}

	_, err = conn.ExecContext(t.Context(), `INSERT INTO a(x) VALUES (42)`)
	if err != nil {
		t.Fatal(err)
	}

	if res.SchemaVersion != "20260101000000_first" {
		t.Fatalf("schema version = %q", res.SchemaVersion)
	}

	_ = conn.Close()

	// Reopening with nothing new neither migrates nor backs up.
	conn, res, err = open(t, dir, v1)
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Applied) != 0 || res.BackupPath != "" {
		t.Fatalf("unexpected work on reopen: %+v", res)
	}

	_ = conn.Close()

	conn, res, err = open(t, dir, v2)
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(res.Applied, []string{"20260201000000_second"}) {
		t.Fatalf("applied = %v", res.Applied)
	}

	if res.BackupPath == "" {
		t.Fatal("expected a backup before migrating")
	}

	if !hasTableB(t, conn) {
		t.Fatal("table b missing after migration")
	}

	// The backup holds the data as it was before the migration.
	bk, err := sql.Open("sqlite", res.BackupPath)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = bk.Close() }()

	var x int

	err = bk.QueryRowContext(t.Context(), `SELECT x FROM a`).Scan(&x)
	if err != nil || x != 42 {
		t.Fatalf("backup row = %d, %v", x, err)
	}

	if hasTableB(t, bk) {
		t.Fatal("backup should predate the migration")
	}

	if got := backups(t, dir); len(got) != 1 {
		t.Fatalf("backups = %v", got)
	}
}

func TestNewerSchemaRefused(t *testing.T) {
	dir := t.TempDir()

	conn, _, err := open(t, dir, v2)
	if err != nil {
		t.Fatal(err)
	}

	_ = conn.Close()

	before, err := os.ReadFile(filepath.Join(dir, "psync.db"))
	if err != nil {
		t.Fatal(err)
	}

	_, _, err = open(t, dir, v1)
	if !errors.Is(err, db.ErrSchemaTooNew) {
		t.Fatalf("err = %v, want ErrSchemaTooNew", err)
	}

	if got := backups(t, dir); len(got) != 0 {
		t.Errorf("refusal should not back up, got %v", got)
	}

	after, err := os.ReadFile(filepath.Join(dir, "psync.db"))
	if err != nil {
		t.Fatal(err)
	}

	if string(before) != string(after) {
		t.Error("refused database was modified")
	}
}

// A migration merged in from a parallel branch can sort before one that is
// already applied. It is applied anyway.
func TestOutOfOrderMigrationApplied(t *testing.T) {
	dir := t.TempDir()

	conn, _, err := open(t, dir, map[string]string{
		"20260101000000_first.sql": `CREATE TABLE a(x INTEGER) STRICT;`,
		"20260301000000_third.sql": `CREATE TABLE c(z INTEGER) STRICT;`,
	})
	if err != nil {
		t.Fatal(err)
	}

	_ = conn.Close()

	conn, res, err := open(t, dir, map[string]string{
		"20260101000000_first.sql":  `CREATE TABLE a(x INTEGER) STRICT;`,
		"20260201000000_second.sql": `CREATE TABLE b(y INTEGER) STRICT;`,
		"20260301000000_third.sql":  `CREATE TABLE c(z INTEGER) STRICT;`,
	})
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(res.Applied, []string{"20260201000000_second"}) {
		t.Fatalf("applied = %v", res.Applied)
	}

	if res.SchemaVersion != "20260301000000_third" {
		t.Fatalf("schema version = %q", res.SchemaVersion)
	}

	if !hasTableB(t, conn) {
		t.Fatal("table b missing")
	}
}

func TestFailedMigrationRollsBack(t *testing.T) {
	dir := t.TempDir()

	conn, _, err := open(t, dir, v1)
	if err != nil {
		t.Fatal(err)
	}

	_ = conn.Close()

	_, _, err = open(t, dir, map[string]string{
		"20260101000000_first.sql": `CREATE TABLE a(x INTEGER) STRICT;`,
		"20260201000000_broken.sql": `CREATE TABLE b(y INTEGER) STRICT;
SELECT * FROM no_such_table;`,
	})
	if err == nil {
		t.Fatal("expected the broken migration to fail")
	}

	conn, res, err := open(t, dir, v1)
	if err != nil {
		t.Fatalf("reopen after failure: %v", err)
	}

	if res.SchemaVersion != "20260101000000_first" {
		t.Fatalf("schema version = %q", res.SchemaVersion)
	}

	if hasTableB(t, conn) {
		t.Fatal("failed migration left table b behind")
	}
}

func TestBadMigrationName(t *testing.T) {
	_, err := db.LoadMigrations(migFS(map[string]string{
		"0002_second.sql": `SELECT 1;`,
	}))
	if err == nil {
		t.Fatal("expected a naming error")
	}
}

func TestEmbeddedMigrationNames(t *testing.T) {
	_, err := db.LoadMigrations(db.Migrations())
	if err != nil {
		t.Fatal(err)
	}
}

func TestBackupsPruned(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{}

	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	for i := range 5 {
		name := time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC).
			Format("20060102150405") + "_m.sql"
		files[name] = `SELECT 1;`

		conn, _, err := db.Open(context.Background(),
			filepath.Join(dir, "psync.db"),
			db.OpenOptions{
				Migrations: migFS(files),
				MigrateOptions: db.MigrateOptions{
					BackupDir:   filepath.Join(dir, "backups"),
					KeepBackups: 2,
					Now: func() time.Time {
						clock = clock.Add(time.Second)

						return clock
					},
				},
			})
		if err != nil {
			t.Fatal(err)
		}

		_ = conn.Close()
	}

	// The first open created the database, the other four backed it up,
	// and only the newest two are kept.
	got := backups(t, dir)
	if len(got) != 2 {
		t.Fatalf("backups = %v", got)
	}

	if !slices.IsSorted(got) || got[1] < got[0] {
		t.Fatalf("unexpected backups %v", got)
	}

	if want := "before-20260101000004_m.db"; got[1][len(got[1])-len(want):] != want {
		t.Errorf("newest backup = %q", got[1])
	}
}
