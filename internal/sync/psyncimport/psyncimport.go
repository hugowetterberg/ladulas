// Package psyncimport brings psync's configuration into ladulas-sync's
// database, once, as `ladulasd sync migrate` creates it.
//
// What comes across is what somebody chose: the parent folders, the rules
// (ignore, demote, approve) as they stand, and the projects this machine
// opted out of or paused. psync's history does not: the index, version
// vectors, change and rule history, peer table and identity start over,
// since sync's trust is now the Ladulås pairing and a first scan on every
// machine establishes the index, which psync's "losing the database is a
// first sync, not data loss" says is safe. Unresolved conflicts and the
// trash stay on disk in each folder's .psync, readable and not managed.
//
// psync's database is read and never written, and the import records that
// it ran, so a second migrate is a no-op and psync can be put back if the
// move goes badly. Running for real, it also disables psync.service and
// docat.service, since the old daemons must never run beside the new ones;
// that is behind Units, and the tests use a fake.
package psyncimport

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

// DatabaseName is psync's database file in its state directory.
const DatabaseName = "psync.db"

// MarkerKey is the meta row that records the import ran.
const MarkerKey = "psync_import"

// UnitsToDisable are the old daemons' user units. docat's is here because
// the importer is the one step every migrating machine runs, and docat's
// daemon is the other one the merge replaces.
var UnitsToDisable = []string{"psync.service", "docat.service"}

// Units disables a user unit, stopping it if it runs. Disabled reports
// whether there was anything to disable.
type Units interface {
	Disable(ctx context.Context, unit string) (disabled bool, err error)
}

// Options says where psync's state is and how to disable units.
type Options struct {
	// PsyncStateDir is psync's state directory, holding psync.db.
	PsyncStateDir string
	// Units disables the old daemons' units. Nil disables nothing.
	Units Units
	// Now is the clock, for tests.
	Now func() time.Time
}

// Outcome says what an import did.
type Outcome string

// The outcomes.
const (
	// Imported: psync's configuration was copied.
	Imported Outcome = "imported"
	// AlreadyDone: an earlier run recorded itself.
	AlreadyDone Outcome = "already done"
	// NoPsync: there is no psync database here.
	NoPsync Outcome = "no psync"
	// NotEmpty: the sync database already had parent folders, so this is
	// not a first run and nothing was copied over them.
	NotEmpty Outcome = "not empty"
)

// OldPeer is a pairing psync had, listed so that nothing is forgotten when
// the machines are re-paired in Ladulås.
type OldPeer struct {
	ID   string
	Name string
}

// Result is what an import did.
type Result struct {
	Outcome   Outcome
	Folders   []string
	Rules     int
	OptedOut  []string
	Paused    []string
	OldPeers  []OldPeer
	Disabled  []string
	MarkerSet bool
}

// Import copies psync's configuration into conn, a migrated ladulas-sync
// database, unless it has done so before.
func Import(ctx context.Context, conn *sql.DB, opts Options) (Result, error) {
	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}

	var done string

	err := conn.QueryRowContext(ctx,
		`SELECT value FROM meta WHERE key = ?`, MarkerKey).Scan(&done)

	switch {
	case err == nil:
		return Result{Outcome: AlreadyDone}, nil
	case !errors.Is(err, sql.ErrNoRows):
		return Result{}, fmt.Errorf("read the import marker: %w", err)
	}

	path := filepath.Join(opts.PsyncStateDir, DatabaseName)

	_, err = os.Stat(path)

	switch {
	case errors.Is(err, os.ErrNotExist):
		return Result{Outcome: NoPsync}, nil
	case err != nil:
		return Result{}, fmt.Errorf("look for psync's database: %w", err)
	}

	var folders int

	err = conn.QueryRowContext(ctx, `SELECT count(*) FROM parent_folder`).Scan(&folders)
	if err != nil {
		return Result{}, fmt.Errorf("count parent folders: %w", err)
	}

	res := Result{Outcome: Imported}

	if folders > 0 {
		res.Outcome = NotEmpty
	} else {
		src, err := read(ctx, path)
		if err != nil {
			return Result{}, err
		}

		err = write(ctx, conn, src)
		if err != nil {
			return Result{}, err
		}

		res.Rules = len(src.rules)
		res.OldPeers = src.peers

		for _, f := range src.folders {
			res.Folders = append(res.Folders, f.path)
		}

		for _, p := range src.projects {
			name := filepath.Join(p.folderPath, p.name)
			if p.optedOutNS != 0 {
				res.OptedOut = append(res.OptedOut, name)
			}

			if p.pausedNS != 0 {
				res.Paused = append(res.Paused, name)
			}
		}
	}

	// psync ran here, so its daemon must not come back at the next boot,
	// and neither must docat's, which the merge replaces too.
	if opts.Units != nil {
		for _, unit := range UnitsToDisable {
			disabled, err := opts.Units.Disable(ctx, unit)
			if err != nil {
				return res, fmt.Errorf("disable %s: %w", unit, err)
			}

			if disabled {
				res.Disabled = append(res.Disabled, unit)
			}
		}
	}

	_, err = conn.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?)`,
		MarkerKey, now().UTC().Format(time.RFC3339)+" "+string(res.Outcome))
	if err != nil {
		return res, fmt.Errorf("record the import: %w", err)
	}

	res.MarkerSet = true

	return res, nil
}

type folder struct {
	folderID string
	path     string
	created  string
}

type project struct {
	folderID   string
	folderPath string
	name       string
	optedOutNS int64
	pausedNS   int64
}

type rule struct {
	id         string
	kind       string
	tier       string
	folderID   sql.NullString
	project    sql.NullString
	position   int64
	pattern    string
	created    string
	modifiedNS int64
}

type source struct {
	folders  []folder
	projects []project
	rules    []rule
	peers    []OldPeer
}

// read takes what is imported out of psync's database, opened read-only so
// that nothing here can change it.
func read(ctx context.Context, path string) (*source, error) {
	q := url.Values{}
	q.Add("mode", "ro")
	q.Add("_pragma", "busy_timeout(10000)")

	conn, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: q.Encode()}).String())
	if err != nil {
		return nil, fmt.Errorf("open psync's database: %w", err)
	}

	defer func() { _ = conn.Close() }()

	var src source

	err = queryEach(ctx, conn, `SELECT folder_id, path, created_at FROM parent_folder ORDER BY id`,
		func(rows *sql.Rows) error {
			var f folder

			err := rows.Scan(&f.folderID, &f.path, &f.created)
			src.folders = append(src.folders, f)

			return err //nolint:wrapcheck // queryEach says what it was reading
		})
	if err != nil {
		return nil, err
	}

	err = queryEach(ctx, conn, `
SELECT f.folder_id, f.path, p.name,
       coalesce(o.opted_out_ns, 0), coalesce(z.paused_ns, 0)
FROM project p
JOIN parent_folder f ON f.id = p.folder
LEFT JOIN project_optout o ON o.project = p.id
LEFT JOIN project_pause z ON z.project = p.id
WHERE o.project IS NOT NULL OR z.project IS NOT NULL
ORDER BY f.id, p.name`,
		func(rows *sql.Rows) error {
			var p project

			err := rows.Scan(&p.folderID, &p.folderPath, &p.name, &p.optedOutNS, &p.pausedNS)
			src.projects = append(src.projects, p)

			return err //nolint:wrapcheck // queryEach says what it was reading
		})
	if err != nil {
		return nil, err
	}

	err = queryEach(ctx, conn, `
SELECT id, kind, tier, folder_id, project, position, pattern, created_at, modified_ns
FROM rule WHERE deleted = 0 ORDER BY kind, tier, position`,
		func(rows *sql.Rows) error {
			var r rule

			err := rows.Scan(&r.id, &r.kind, &r.tier, &r.folderID, &r.project,
				&r.position, &r.pattern, &r.created, &r.modifiedNS)
			src.rules = append(src.rules, r)

			return err //nolint:wrapcheck // queryEach says what it was reading
		})
	if err != nil {
		return nil, err
	}

	err = queryEach(ctx, conn, `SELECT id, name FROM peer WHERE approved = 1 ORDER BY name, id`,
		func(rows *sql.Rows) error {
			var p OldPeer

			err := rows.Scan(&p.ID, &p.Name)
			src.peers = append(src.peers, p)

			return err //nolint:wrapcheck // queryEach says what it was reading
		})
	if err != nil {
		return nil, err
	}

	return &src, nil
}

func queryEach(ctx context.Context, conn *sql.DB, query string, row func(*sql.Rows) error) error {
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("read psync's database: %w", err)
	}

	defer func() { _ = rows.Close() }()

	for rows.Next() {
		err = row(rows)
		if err != nil {
			return fmt.Errorf("read psync's database: %w", err)
		}
	}

	err = rows.Err()
	if err != nil {
		return fmt.Errorf("read psync's database: %w", err)
	}

	return nil
}

// write puts the configuration into the new database in one transaction.
//
// Rules keep psync's IDs and their modification time, with no version and
// sequence number 0, which is what a row from before rule replication
// looked like: the daemon stamps such rows at start-up with this machine's
// identity. Every machine imports the same rows from its own psync, so they
// meet as one rule rather than as copies.
func write(ctx context.Context, conn *sql.DB, src *source) (outErr error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin the import: %w", err)
	}

	defer func() {
		if outErr != nil {
			_ = tx.Rollback()
		}
	}()

	folderRow := map[string]int64{}

	for _, f := range src.folders {
		var id int64

		err = tx.QueryRowContext(ctx, `
INSERT INTO parent_folder(folder_id, path, created_at) VALUES (?, ?, ?) RETURNING id`,
			f.folderID, f.path, f.created).Scan(&id)
		if err != nil {
			return fmt.Errorf("import parent folder %s: %w", f.path, err)
		}

		folderRow[f.folderID] = id
	}

	for _, p := range src.projects {
		var id int64

		err = tx.QueryRowContext(ctx, `
INSERT INTO project(folder, name) VALUES (?, ?) RETURNING id`,
			folderRow[p.folderID], p.name).Scan(&id)
		if err != nil {
			return fmt.Errorf("import project %s: %w", p.name, err)
		}

		if p.optedOutNS != 0 {
			// The trash item that held psync's copy is psync's; it
			// stays on disk and is not this index's to expire.
			_, err = tx.ExecContext(ctx, `
INSERT INTO project_optout(project, trash_id, opted_out_ns) VALUES (?, '', ?)`,
				id, p.optedOutNS)
			if err != nil {
				return fmt.Errorf("import the opt-out of %s: %w", p.name, err)
			}
		}

		if p.pausedNS != 0 {
			_, err = tx.ExecContext(ctx, `
INSERT INTO project_pause(project, paused_ns) VALUES (?, ?)`, id, p.pausedNS)
			if err != nil {
				return fmt.Errorf("import the pause of %s: %w", p.name, err)
			}
		}
	}

	for _, r := range src.rules {
		_, err = tx.ExecContext(ctx, `
INSERT INTO rule(id, kind, tier, folder_id, project, position, pattern, created_at,
                 deleted, version, modified_ns, modified_by, seq)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, '{}', ?, '', 0)`,
			r.id, r.kind, r.tier, r.folderID, r.project, r.position, r.pattern,
			r.created, r.modifiedNS)
		if err != nil {
			return fmt.Errorf("import rule %s: %w", r.id, err)
		}
	}

	err = tx.Commit()
	if err != nil {
		return fmt.Errorf("commit the import: %w", err)
	}

	return nil
}
