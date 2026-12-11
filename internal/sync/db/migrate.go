package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// ErrSchemaTooNew is returned when the database has migrations applied that
// this binary does not know about: it was written by a newer ladulas-sync. The
// daemon refuses to open it rather than risk misreading it.
var ErrSchemaTooNew = errors.New("database schema is newer than this build of Ladulås knows")

// ErrMigrationsPending is returned by a check-only Migrate when the database
// lacks migrations this binary has: the daemon does not migrate its own
// schema, and `ladulasd sync migrate` is the step that does.
var ErrMigrationsPending = errors.New(
	"the sync database needs migrating: run 'ladulasd sync migrate', then 'ladulas child start sync'")

// migrationName matches a migration file name: a UTC timestamp, an
// underscore and a lowercase slug, as in 20261206141500_initial.sql.
var migrationName = regexp.MustCompile(`^([0-9]{14})_([a-z0-9_]+)\.sql$`)

// Migration is one embedded schema migration.
type Migration struct {
	// ID is the file name without its .sql extension. IDs sort in the
	// order the migrations are applied.
	ID  string
	SQL string
}

// LoadMigrations reads every *.sql file in the root of fsys. A file whose
// name does not follow the naming scheme is an error, so that a typo cannot
// make a migration silently disappear.
func LoadMigrations(fsys fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("list migrations: %w", err)
	}

	var migrations []Migration

	for _, e := range entries {
		if e.IsDir() || path.Ext(e.Name()) != ".sql" {
			continue
		}

		if !migrationName.MatchString(e.Name()) {
			return nil, fmt.Errorf(
				"migration %q is not named YYYYMMDDHHMMSS_slug.sql",
				e.Name())
		}

		data, err := fs.ReadFile(fsys, e.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration %q: %w", e.Name(), err)
		}

		migrations = append(migrations, Migration{
			ID:  strings.TrimSuffix(e.Name(), ".sql"),
			SQL: string(data),
		})
	}

	sort.Slice(migrations, func(i, j int) bool {
		return migrations[i].ID < migrations[j].ID
	})

	return migrations, nil
}

// MigrateResult describes what Migrate did.
type MigrateResult struct {
	// Applied lists the IDs of the migrations applied, in order.
	Applied []string
	// BackupPath is the VACUUM INTO backup taken before migrating, empty
	// when no backup was needed.
	BackupPath string
	// SchemaVersion is the ID of the newest migration now applied.
	SchemaVersion string
}

// MigrateOptions controls Migrate.
type MigrateOptions struct {
	// BackupDir receives the pre-migration backup.
	BackupDir string
	// KeepBackups is the number of backups to keep in BackupDir, oldest
	// removed first. Zero means DefaultKeepBackups.
	KeepBackups int
	Logger      *slog.Logger
	// Now is used for backup names. Defaults to time.Now.
	Now func() time.Time
	// CheckOnly changes nothing: a database with pending migrations, a new
	// one included, fails with ErrMigrationsPending. It is what the daemon
	// opens with, since migrating is a deliberate step and never start-up.
	CheckOnly bool
}

// DefaultKeepBackups is the number of pre-migration backups kept.
const DefaultKeepBackups = 5

// Migrate applies every migration in migrations that the database has not
// seen yet.
//
// Applied migrations are tracked by ID in schema_migrations, as a set rather
// than a single version number, so that migrations written on parallel
// branches merge without renumbering: each one is applied if it is missing.
// The database is refused with ErrSchemaTooNew if it holds an applied ID
// that migrations does not contain.
//
// Before applying anything to an existing database, Migrate takes a backup
// with VACUUM INTO. A freshly created database has nothing to lose and is not
// backed up. Each migration runs in its own transaction together with its
// schema_migrations row.
func Migrate(
	ctx context.Context, db *sql.DB, migrations []Migration, opts MigrateOptions,
) (*MigrateResult, error) {
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	now := opts.Now
	if now == nil {
		now = time.Now
	}

	keep := opts.KeepBackups
	if keep == 0 {
		keep = DefaultKeepBackups
	}

	existing, err := hasUserTables(ctx, db)
	if err != nil {
		return nil, err
	}

	if opts.CheckOnly && !existing {
		return nil, fmt.Errorf("%w (the database is new)", ErrMigrationsPending)
	}

	_, err = db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS schema_migrations(
       id TEXT PRIMARY KEY,
       applied_at INTEGER NOT NULL
) STRICT`)
	if err != nil {
		return nil, fmt.Errorf("create schema_migrations: %w", err)
	}

	applied, err := appliedMigrations(ctx, db)
	if err != nil {
		return nil, err
	}

	known := make(map[string]bool, len(migrations))
	for _, m := range migrations {
		known[m.ID] = true
	}

	var unknown []string

	for id := range applied {
		if !known[id] {
			unknown = append(unknown, id)
		}
	}

	if len(unknown) > 0 {
		slices.Sort(unknown)

		return nil, fmt.Errorf("%w: unknown migrations %s",
			ErrSchemaTooNew, strings.Join(unknown, ", "))
	}

	var (
		pending []Migration
		newest  string
	)

	for _, m := range migrations {
		if applied[m.ID] {
			newest = m.ID

			continue
		}

		pending = append(pending, m)
	}

	res := MigrateResult{SchemaVersion: newest}

	if len(pending) == 0 {
		return &res, nil
	}

	if opts.CheckOnly {
		return nil, fmt.Errorf("%w (%d pending, from %s)",
			ErrMigrationsPending, len(pending), pending[0].ID)
	}

	if existing {
		res.BackupPath, err = backup(ctx, db, opts.BackupDir, pending[0].ID, now())
		if err != nil {
			return nil, err
		}

		logger.InfoContext(ctx, "backed up database before migrating",
			"backup", res.BackupPath, "pending", len(pending))

		err = pruneBackups(opts.BackupDir, keep)
		if err != nil {
			logger.WarnContext(ctx, "could not prune old backups",
				"err", err)
		}
	}

	for _, m := range pending {
		if newest != "" && m.ID < newest {
			// Expected when branches developed in parallel are merged:
			// the migrations must not depend on each other.
			logger.InfoContext(ctx, "applying migration out of order",
				"migration", m.ID, "after", newest)
		}

		err := applyMigration(ctx, db, m, now())
		if err != nil {
			return nil, err
		}

		logger.InfoContext(ctx, "applied migration", "migration", m.ID)

		res.Applied = append(res.Applied, m.ID)

		newest = max(newest, m.ID)
	}

	res.SchemaVersion = newest

	return &res, nil
}

func hasUserTables(ctx context.Context, db *sql.DB) (bool, error) {
	var n int

	err := db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM sqlite_schema
WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("inspect schema: %w", err)
	}

	return n > 0, nil
}

func appliedMigrations(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT id FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("read schema_migrations: %w", err)
	}

	defer func() { _ = rows.Close() }()

	applied := make(map[string]bool)

	for rows.Next() {
		var id string

		err := rows.Scan(&id)
		if err != nil {
			return nil, fmt.Errorf("read schema_migrations: %w", err)
		}

		applied[id] = true
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("read schema_migrations: %w", err)
	}

	return applied, nil
}

func applyMigration(
	ctx context.Context, db *sql.DB, m Migration, now time.Time,
) (outErr error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin migration %s: %w", m.ID, err)
	}

	defer func() {
		if outErr != nil {
			_ = tx.Rollback()
		}
	}()

	_, err = tx.ExecContext(ctx, m.SQL)
	if err != nil {
		return fmt.Errorf("apply migration %s: %w", m.ID, err)
	}

	_, err = tx.ExecContext(ctx,
		`INSERT INTO schema_migrations(id, applied_at) VALUES (?, ?)`,
		m.ID, now.UnixMilli())
	if err != nil {
		return fmt.Errorf("record migration %s: %w", m.ID, err)
	}

	err = tx.Commit()
	if err != nil {
		return fmt.Errorf("commit migration %s: %w", m.ID, err)
	}

	return nil
}

// backupPrefix starts a backup's name; legacyBackupPrefix is the one psync
// gave its backups, which are counted and pruned alongside.
const (
	backupPrefix       = "sync-"
	legacyBackupPrefix = "psync-"
)

func backup(
	ctx context.Context, db *sql.DB, dir string, before string, now time.Time,
) (string, error) {
	if dir == "" {
		return "", errors.New("no backup directory configured")
	}

	err := os.MkdirAll(dir, 0o700)
	if err != nil {
		return "", fmt.Errorf("create backup directory: %w", err)
	}

	name := fmt.Sprintf("%s%s-before-%s.db",
		backupPrefix, now.UTC().Format("20060102T150405.000Z"), before)
	dst := filepath.Join(dir, name)

	// VACUUM INTO refuses to overwrite, which is what we want: a name
	// collision is a bug, not something to paper over.
	_, err = db.ExecContext(ctx, `VACUUM INTO ?`, dst)
	if err != nil {
		return "", fmt.Errorf("back up database to %q: %w", dst, err)
	}

	return dst, nil
}

// pruneBackups keeps the newest keep backups. A backup's name is a prefix
// and a sortable timestamp, so timestamp order is age order.
func pruneBackups(dir string, keep int) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("list backups: %w", err)
	}

	var names []string

	// What follows the prefix is the timestamp, so it is the sort key
	// whichever prefix a backup has.
	stamp := func(name string) string {
		for _, prefix := range []string{backupPrefix, legacyBackupPrefix} {
			if rest, ok := strings.CutPrefix(name, prefix); ok {
				return rest
			}
		}

		return ""
	}

	for _, e := range entries {
		if !e.IsDir() && stamp(e.Name()) != "" && strings.HasSuffix(e.Name(), ".db") {
			names = append(names, e.Name())
		}
	}

	if len(names) <= keep {
		return nil
	}

	slices.SortFunc(names, func(a, b string) int {
		return strings.Compare(stamp(a), stamp(b))
	})

	var errs []error

	for _, name := range names[:len(names)-keep] {
		err := os.Remove(filepath.Join(dir, name))
		if err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}
