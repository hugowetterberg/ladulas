// Package db opens ladulas-sync's SQLite state database and keeps its schema up to
// date.
//
// The driver is modernc.org/sqlite, which is pure Go, so the daemon builds
// with CGO_ENABLED=0. Schema migrations are embedded SQL files in
// migrations/, applied at startup after a VACUUM INTO backup; see Migrate and
// docs/development.md.
package db

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"net/url"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

//go:embed migrations/*.sql
var embedded embed.FS

// Migrations returns the migrations embedded in the binary.
func Migrations() fs.FS {
	sub, err := fs.Sub(embedded, "migrations")
	if err != nil {
		panic(fmt.Errorf("embedded migrations: %w", err))
	}

	return sub
}

// OpenOptions controls Open.
type OpenOptions struct {
	MigrateOptions

	// Migrations replaces the embedded migrations. Tests use it to
	// simulate upgrades.
	Migrations fs.FS
}

// Open opens, and creates if necessary, the database at path and migrates
// it to the schema this binary knows. It fails with ErrSchemaTooNew,
// without touching the database, if the schema is newer than that.
func Open(
	ctx context.Context, path string, opts OpenOptions,
) (*sql.DB, *MigrateResult, error) {
	migFS := opts.Migrations
	if migFS == nil {
		migFS = Migrations()
	}

	migrations, err := LoadMigrations(migFS)
	if err != nil {
		return nil, nil, err
	}

	q := url.Values{}
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "busy_timeout(10000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Set("_txlock", "immediate")

	dsn := (&url.URL{Scheme: "file", OmitHost: true, Path: path, RawQuery: q.Encode()}).String()

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, nil, fmt.Errorf("open database %q: %w", path, err)
	}

	err = db.PingContext(ctx)
	if err != nil {
		_ = db.Close()

		return nil, nil, fmt.Errorf("open database %q: %w", path, err)
	}

	res, err := Migrate(ctx, db, migrations, opts.MigrateOptions)
	if err != nil {
		_ = db.Close()

		return nil, nil, err
	}

	return db, res, nil
}
