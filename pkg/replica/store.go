package replica

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"

	// The pure-Go SQLite, which builds for android and ios without cgo.
	_ "modernc.org/sqlite"
)

// schemaVersion is the replica database's layout. The database is a cache of
// what a source has: one with another version is dropped and made again, and
// the next stream fetches what changed, since content that is already on disk
// with the announced hash is not fetched again.
const schemaVersion = 1

const schema = `
CREATE TABLE meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE folder (
	folder_id TEXT PRIMARY KEY,
	label     TEXT NOT NULL DEFAULT ''
);

CREATE TABLE project (
	folder_id       TEXT NOT NULL,
	name            TEXT NOT NULL,
	full            INTEGER NOT NULL DEFAULT 0,
	resume_index_id TEXT NOT NULL DEFAULT '',
	resume_seq      INTEGER NOT NULL DEFAULT 0,
	resume_full     INTEGER NOT NULL DEFAULT 0,
	synced_ns       INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (folder_id, name)
);

CREATE TABLE file (
	folder_id TEXT NOT NULL,
	project   TEXT NOT NULL,
	path      TEXT NOT NULL,
	hash      BLOB NOT NULL,
	size      INTEGER NOT NULL,
	mtime_ns  INTEGER NOT NULL,
	PRIMARY KEY (folder_id, project, path)
);
`

var drop = []string{"meta", "folder", "project", "file"}

// store is the replica's index: the projects it has, where it is with its
// source's index of each, and the files it holds.
type store struct {
	db      *sql.DB
	indexID string
}

func openStore(ctx context.Context, file string) (*store, error) {
	db, err := sql.Open("sqlite", "file:"+file+
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, fmt.Errorf("replica: open database: %w", err)
	}

	// One connection: the replica is written by one stream at a time,
	// and SQLite serializes writers anyway.
	db.SetMaxOpenConns(1)

	s := &store{db: db}

	err = s.prepare(ctx)
	if err != nil {
		_ = db.Close()

		return nil, err
	}

	return s, nil
}

// prepare makes the schema when the database is new or of another version,
// and reads or makes the replica's index ID.
func (s *store) prepare(ctx context.Context) error {
	var version int

	err := s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version)
	if err != nil {
		return fmt.Errorf("replica: read schema version: %w", err)
	}

	if version != schemaVersion {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("replica: begin: %w", err)
		}

		defer func() { _ = tx.Rollback() }()

		for _, table := range drop {
			_, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS `+table)
			if err != nil {
				return fmt.Errorf("replica: drop %s: %w", table, err)
			}
		}

		_, err = tx.ExecContext(ctx, schema)
		if err != nil {
			return fmt.Errorf("replica: create schema: %w", err)
		}

		_, err = tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion))
		if err != nil {
			return fmt.Errorf("replica: set schema version: %w", err)
		}

		err = tx.Commit()
		if err != nil {
			return fmt.Errorf("replica: commit schema: %w", err)
		}
	}

	err = s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'index_id'`).Scan(&s.indexID)
	if err == nil {
		return nil
	}

	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("replica: read index ID: %w", err)
	}

	id := make([]byte, 16)

	_, err = rand.Read(id)
	if err != nil {
		return fmt.Errorf("replica: make index ID: %w", err)
	}

	s.indexID = hex.EncodeToString(id)

	_, err = s.db.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES ('index_id', ?)`, s.indexID)
	if err != nil {
		return fmt.Errorf("replica: write index ID: %w", err)
	}

	return nil
}

func (s *store) Close() error {
	err := s.db.Close()
	if err != nil {
		return fmt.Errorf("replica: close database: %w", err)
	}

	return nil
}

// projectRow is a project as the store has it.
type projectRow struct {
	FolderID      string
	Label         string
	Name          string
	Full          bool
	ResumeIndexID string
	ResumeSeq     uint64
	ResumeFull    bool
	SyncedNS      int64
}

func (s *store) projects(ctx context.Context) ([]projectRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT p.folder_id, COALESCE(f.label, ''), p.name, p.full,
		       p.resume_index_id, p.resume_seq, p.resume_full, p.synced_ns
		FROM project p LEFT JOIN folder f ON f.folder_id = p.folder_id
		ORDER BY f.label, p.folder_id, p.name`)
	if err != nil {
		return nil, fmt.Errorf("replica: list projects: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []projectRow

	for rows.Next() {
		var p projectRow

		err := rows.Scan(&p.FolderID, &p.Label, &p.Name, &p.Full,
			&p.ResumeIndexID, &p.ResumeSeq, &p.ResumeFull, &p.SyncedNS)
		if err != nil {
			return nil, fmt.Errorf("replica: read project: %w", err)
		}

		out = append(out, p)
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("replica: list projects: %w", err)
	}

	return out, nil
}

func (s *store) setFolder(ctx context.Context, folderID, label string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO folder (folder_id, label) VALUES (?, ?)
		ON CONFLICT (folder_id) DO UPDATE SET label = excluded.label`, folderID, label)
	if err != nil {
		return fmt.Errorf("replica: write folder: %w", err)
	}

	return nil
}

func (s *store) setFull(ctx context.Context, folderID, name string, full bool) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO project (folder_id, name, full) VALUES (?, ?, ?)
		ON CONFLICT (folder_id, name) DO UPDATE SET full = excluded.full`,
		folderID, name, full)
	if err != nil {
		return fmt.Errorf("replica: write project: %w", err)
	}

	return nil
}

// fileRow is a file the replica holds.
type fileRow struct {
	Path    string
	Hash    []byte
	Size    int64
	MtimeNS int64
}

func (s *store) files(ctx context.Context, folderID, project string) ([]fileRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT path, hash, size, mtime_ns FROM file
		WHERE folder_id = ? AND project = ? ORDER BY path`, folderID, project)
	if err != nil {
		return nil, fmt.Errorf("replica: list files: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []fileRow

	for rows.Next() {
		var f fileRow

		err := rows.Scan(&f.Path, &f.Hash, &f.Size, &f.MtimeNS)
		if err != nil {
			return nil, fmt.Errorf("replica: read file: %w", err)
		}

		out = append(out, f)
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("replica: list files: %w", err)
	}

	return out, nil
}

func (s *store) file(ctx context.Context, folderID, project, p string) (fileRow, bool, error) {
	f := fileRow{Path: p}

	err := s.db.QueryRowContext(ctx, `
		SELECT hash, size, mtime_ns FROM file
		WHERE folder_id = ? AND project = ? AND path = ?`, folderID, project, p).Scan(
		&f.Hash, &f.Size, &f.MtimeNS)
	if errors.Is(err, sql.ErrNoRows) {
		return f, false, nil
	}

	if err != nil {
		return f, false, fmt.Errorf("replica: read file: %w", err)
	}

	return f, true, nil
}

// applied is what one index update changed, written in one transaction with
// the resume point it reached, so that what the source is told is durable is.
type applied struct {
	FolderID  string
	Project   string
	Put       []fileRow
	Removed   []string
	IndexID   string
	UpToSeq   uint64
	Full      bool
	SyncedNS  int64
	DropFiles bool
}

func (s *store) apply(ctx context.Context, a applied) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("replica: begin: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if a.DropFiles {
		_, err := tx.ExecContext(ctx, `DELETE FROM file WHERE folder_id = ? AND project = ?`,
			a.FolderID, a.Project)
		if err != nil {
			return fmt.Errorf("replica: drop files: %w", err)
		}
	}

	for _, f := range a.Put {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO file (folder_id, project, path, hash, size, mtime_ns)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (folder_id, project, path) DO UPDATE SET
				hash = excluded.hash, size = excluded.size, mtime_ns = excluded.mtime_ns`,
			a.FolderID, a.Project, f.Path, f.Hash, f.Size, f.MtimeNS)
		if err != nil {
			return fmt.Errorf("replica: write file: %w", err)
		}
	}

	for _, p := range a.Removed {
		_, err := tx.ExecContext(ctx, `
			DELETE FROM file WHERE folder_id = ? AND project = ? AND path = ?`,
			a.FolderID, a.Project, p)
		if err != nil {
			return fmt.Errorf("replica: remove file: %w", err)
		}
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO project (folder_id, name, resume_index_id, resume_seq, resume_full, synced_ns)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (folder_id, name) DO UPDATE SET
			resume_index_id = excluded.resume_index_id,
			resume_seq = excluded.resume_seq,
			resume_full = excluded.resume_full,
			synced_ns = excluded.synced_ns`,
		a.FolderID, a.Project, a.IndexID, a.UpToSeq, a.Full, a.SyncedNS)
	if err != nil {
		return fmt.Errorf("replica: write resume point: %w", err)
	}

	err = tx.Commit()
	if err != nil {
		return fmt.Errorf("replica: commit: %w", err)
	}

	return nil
}

// forgetResume makes the next stream send a project from the start.
func (s *store) forgetResume(ctx context.Context, folderID, name string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE project SET resume_index_id = '', resume_seq = 0
		WHERE folder_id = ? AND name = ?`, folderID, name)
	if err != nil {
		return fmt.Errorf("replica: forget resume point: %w", err)
	}

	return nil
}

// removeFiles forgets files without touching the project's resume point, for
// a prune.
func (s *store) removeFiles(ctx context.Context, folderID, project string, paths []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("replica: begin: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	for _, p := range paths {
		_, err := tx.ExecContext(ctx, `
			DELETE FROM file WHERE folder_id = ? AND project = ? AND path = ?`,
			folderID, project, p)
		if err != nil {
			return fmt.Errorf("replica: remove file: %w", err)
		}
	}

	err = tx.Commit()
	if err != nil {
		return fmt.Errorf("replica: commit: %w", err)
	}

	return nil
}
