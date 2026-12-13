// Package index is sync's local index of parent folders, projects and the
// files, directories and symlinks in them, kept in the state database.
//
// The scanner (internal/scanner) keeps it up to date. Every entry records
// its content (a BLAKE3 hash for a file, the target for a symlink, the exec
// bit), the stat the content was read with, and a local sequence number that
// is bumped whenever the content, kind or existence of the entry changes. A
// path that goes away leaves a tombstone. A path that becomes ignored is
// untracked instead: its row is removed, and the file stays on disk.
package index

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
)

// ErrNotFound is returned for a parent folder or project that does not
// exist.
var ErrNotFound = errors.New("not found")

// Kind is the type of an entry.
type Kind string

const (
	File    Kind = "file"
	Dir     Kind = "dir"
	Symlink Kind = "symlink"
)

// Folder is a registered parent folder.
type Folder struct {
	ID int64
	// FolderID is the ID the parent folder shares with peers.
	FolderID string
	// Path is the absolute local path.
	Path string
}

// Project is a project within a parent folder.
type Project struct {
	ID     int64
	Folder int64
	Name   string
	// Scanned is when the last complete scan finished; zero if never.
	Scanned time.Time
}

// Entry is one indexed path.
type Entry struct {
	// Path is slash-separated, relative to the project root.
	Path    string
	FoldKey string
	Kind    Kind
	Deleted bool

	Hash   []byte
	Target string
	Exec   bool

	Size    int64
	MtimeNS int64
	CtimeNS int64
	Inode   uint64
	Dev     uint64
	// IndexedNS is when the stat was recorded, in Unix nanoseconds.
	IndexedNS int64

	Seq int64
}

// SameContent reports whether two entries describe the same content: the
// same kind, existence, hash, symlink target and exec bit. Stat data is
// not compared.
func (e Entry) SameContent(o Entry) bool {
	return e.Kind == o.Kind &&
		e.Deleted == o.Deleted &&
		string(e.Hash) == string(o.Hash) &&
		e.Target == o.Target &&
		e.Exec == o.Exec
}

// Index is the local index in the state database.
type Index struct {
	db *sql.DB
}

// New returns the index kept in db.
func New(db *sql.DB) *Index {
	return &Index{db: db}
}

// AddFolder registers a parent folder, or returns the existing one with the
// same shared ID and path.
func (ix *Index) AddFolder(ctx context.Context, folderID, path string) (Folder, error) {
	_, err := ix.db.ExecContext(ctx, `
INSERT INTO parent_folder(folder_id, path, created_at) VALUES (?, ?, ?)
ON CONFLICT DO NOTHING`,
		folderID, path, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return Folder{}, fmt.Errorf("add parent folder: %w", err)
	}

	f := Folder{FolderID: folderID}

	err = ix.db.QueryRowContext(ctx, `
SELECT id, path FROM parent_folder WHERE folder_id = ?`, folderID,
	).Scan(&f.ID, &f.Path)
	if err != nil {
		return Folder{}, fmt.Errorf("read parent folder: %w", err)
	}

	if f.Path != path {
		return Folder{}, fmt.Errorf("parent folder %s is already at %q",
			folderID, f.Path)
	}

	return f, nil
}

// Folders lists the registered parent folders.
func (ix *Index) Folders(ctx context.Context) ([]Folder, error) {
	rows, err := ix.db.QueryContext(ctx, `
SELECT id, folder_id, path FROM parent_folder ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list parent folders: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []Folder

	for rows.Next() {
		var f Folder

		err := rows.Scan(&f.ID, &f.FolderID, &f.Path)
		if err != nil {
			return nil, fmt.Errorf("read parent folder: %w", err)
		}

		out = append(out, f)
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("list parent folders: %w", err)
	}

	return out, nil
}

// Project returns a project, creating it if it does not exist yet. The
// root project (pathsafe.RootProject) is a project like any other here.
func (ix *Index) Project(ctx context.Context, folder int64, name string) (Project, error) {
	err := pathsafe.CheckProjectRef(name)
	if err != nil {
		return Project{}, fmt.Errorf("add project: %w", err)
	}

	_, err = ix.db.ExecContext(ctx, `
INSERT INTO project(folder, name) VALUES (?, ?) ON CONFLICT DO NOTHING`,
		folder, name)
	if err != nil {
		return Project{}, fmt.Errorf("add project: %w", err)
	}

	p := Project{Folder: folder, Name: name}

	var scanned sql.NullInt64

	err = ix.db.QueryRowContext(ctx, `
SELECT id, scanned_ns FROM project WHERE folder = ? AND name = ?`,
		folder, name).Scan(&p.ID, &scanned)
	if err != nil {
		return Project{}, fmt.Errorf("read project: %w", err)
	}

	if scanned.Valid {
		p.Scanned = time.Unix(0, scanned.Int64)
	}

	return p, nil
}

// Projects lists the projects of a parent folder.
func (ix *Index) Projects(ctx context.Context, folder int64) ([]Project, error) {
	rows, err := ix.db.QueryContext(ctx, `
SELECT id, name, scanned_ns FROM project WHERE folder = ? ORDER BY name`, folder)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []Project

	for rows.Next() {
		p := Project{Folder: folder}

		var scanned sql.NullInt64

		err := rows.Scan(&p.ID, &p.Name, &scanned)
		if err != nil {
			return nil, fmt.Errorf("read project: %w", err)
		}

		if scanned.Valid {
			p.Scanned = time.Unix(0, scanned.Int64)
		}

		out = append(out, p)
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}

	return out, nil
}

// SetScanned records when a complete scan of the project finished.
func (ix *Index) SetScanned(ctx context.Context, project int64, t time.Time) error {
	_, err := ix.db.ExecContext(ctx, `
UPDATE project SET scanned_ns = ? WHERE id = ?`, t.UnixNano(), project)
	if err != nil {
		return fmt.Errorf("record scan time: %w", err)
	}

	return nil
}

const entryColumns = `path, fold_key, kind, deleted, hash, target, exec,
size, mtime_ns, ctime_ns, inode, dev, indexed_ns, seq`

type scanner interface {
	Scan(dest ...any) error
}

func scanEntry(row scanner) (Entry, error) {
	var (
		e           Entry
		target      sql.NullString
		inode, dev  int64
		deleted, ex int64
	)

	err := row.Scan(&e.Path, &e.FoldKey, &e.Kind, &deleted, &e.Hash, &target,
		&ex, &e.Size, &e.MtimeNS, &e.CtimeNS, &inode, &dev, &e.IndexedNS, &e.Seq)
	if err != nil {
		return Entry{}, fmt.Errorf("read entry: %w", err)
	}

	e.Target = target.String
	e.Deleted = deleted != 0
	e.Exec = ex != 0
	// SQLite has only signed 64-bit integers, so the inode and device
	// numbers are stored by their bit pattern and read back the same way.
	e.Inode = uint64(inode) //nolint:gosec // a bit-pattern round trip, not a numeric conversion
	e.Dev = uint64(dev)     //nolint:gosec // a bit-pattern round trip, not a numeric conversion

	return e, nil
}

// Entries returns every entry of a project, tombstones included, by path.
func (ix *Index) Entries(ctx context.Context, project int64) (map[string]Entry, error) {
	rows, err := ix.db.QueryContext(ctx,
		`SELECT `+entryColumns+` FROM entry WHERE project = ?`, project)
	if err != nil {
		return nil, fmt.Errorf("list entries: %w", err)
	}

	defer func() { _ = rows.Close() }()

	out := make(map[string]Entry)

	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}

		out[e.Path] = e
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("list entries: %w", err)
	}

	return out, nil
}

// EntriesUnder returns the entries of a project at dir and below it,
// tombstones included, by path. An empty dir means the whole project.
func (ix *Index) EntriesUnder(
	ctx context.Context, project int64, dir string,
) (map[string]Entry, error) {
	if dir == "" {
		return ix.Entries(ctx, project)
	}

	// Paths below dir sort between "dir/" and "dir0", '0' being the byte
	// after '/'.
	rows, err := ix.db.QueryContext(ctx,
		`SELECT `+entryColumns+` FROM entry
WHERE project = ? AND (path = ? OR (path >= ? AND path < ?))`,
		project, dir, dir+"/", dir+"0")
	if err != nil {
		return nil, fmt.Errorf("list entries: %w", err)
	}

	defer func() { _ = rows.Close() }()

	out := make(map[string]Entry)

	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}

		out[e.Path] = e
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("list entries: %w", err)
	}

	return out, nil
}

// Entry returns one entry, or ErrNotFound.
func (ix *Index) Entry(ctx context.Context, project int64, path string) (Entry, error) {
	e, err := scanEntry(ix.db.QueryRowContext(ctx,
		`SELECT `+entryColumns+` FROM entry WHERE project = ? AND path = ?`,
		project, path))
	if errors.Is(err, sql.ErrNoRows) {
		return Entry{}, fmt.Errorf("%w: entry %q", ErrNotFound, path)
	}

	if err != nil {
		return Entry{}, err
	}

	return e, nil
}

// Change is one write to the index.
type Change struct {
	Entry Entry
	// ContentChanged gives the entry a new sequence number. A change of
	// stat data alone keeps the old one.
	ContentChanged bool
	// Untrack removes the row altogether, leaving no tombstone. Used for
	// paths that a rule now ignores: they stay on disk and every peer
	// keeps its copy.
	Untrack bool
	// Guarded makes the write conditional on the entry still being what
	// the writer read: sequence number ExpectSeq, or no row at all when
	// ExpectSeq is 0 (sequence numbers are never 0). A scan reads the
	// index when it starts and writes what it found as it goes; a peer's
	// change applied in between must not be overwritten with what the scan
	// saw before it. A change whose entry has moved on is not written,
	// and Skipped is set.
	Guarded   bool
	ExpectSeq int64
	Skipped   bool
}

// Apply writes changes to a project's entries in one transaction. New
// sequence numbers are assigned in order and written back into changes.
func (ix *Index) Apply(ctx context.Context, project int64, changes []Change) error {
	if len(changes) == 0 {
		return nil
	}

	tx, err := ix.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	err = ApplyTx(ctx, tx, project, changes)
	if err != nil {
		return err
	}

	err = tx.Commit()
	if err != nil {
		return fmt.Errorf("commit: %w", err)
	}

	return nil
}

// NextSeq hands out the next sequence number within tx. Sequence numbers
// are never reused, also not after the entry that held the highest one is
// untracked.
func NextSeq(ctx context.Context, tx *sql.Tx) (int64, error) {
	var seq int64

	err := tx.QueryRowContext(ctx,
		`UPDATE index_seq SET seq = seq + 1 WHERE id = 1 RETURNING seq`).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("advance sequence: %w", err)
	}

	return seq, nil
}

// ApplyTx is Apply within a transaction of the caller's, so that entries
// can be committed together with other rows.
func ApplyTx(ctx context.Context, tx *sql.Tx, project int64, changes []Change) error {
	var seq int64

	err := tx.QueryRowContext(ctx,
		`SELECT seq FROM index_seq WHERE id = 1`).Scan(&seq)
	if err != nil {
		return fmt.Errorf("read sequence: %w", err)
	}

	start := seq

	// Prepared once: a scan or an apply writes entries by the thousand.
	upsert, err := tx.PrepareContext(ctx, `
INSERT INTO entry(project, `+entryColumns+`)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(project, path) DO UPDATE SET
       fold_key = excluded.fold_key, kind = excluded.kind,
       deleted = excluded.deleted, hash = excluded.hash,
       target = excluded.target, exec = excluded.exec,
       size = excluded.size, mtime_ns = excluded.mtime_ns,
       ctime_ns = excluded.ctime_ns, inode = excluded.inode,
       dev = excluded.dev, indexed_ns = excluded.indexed_ns,
       seq = excluded.seq`)
	if err != nil {
		return fmt.Errorf("prepare entry write: %w", err)
	}

	defer func() { _ = upsert.Close() }()

	current, err := tx.PrepareContext(ctx,
		`SELECT seq FROM entry WHERE project = ? AND path = ?`)
	if err != nil {
		return fmt.Errorf("prepare entry read: %w", err)
	}

	defer func() { _ = current.Close() }()

	for i := range changes {
		c := &changes[i]
		e := &c.Entry

		if c.Guarded {
			var have int64

			err := current.QueryRowContext(ctx, project, e.Path).Scan(&have)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("read entry %q: %w", e.Path, err)
			}

			if have != c.ExpectSeq {
				c.Skipped = true

				continue
			}
		}

		if c.Untrack {
			_, err := tx.ExecContext(ctx,
				`DELETE FROM entry WHERE project = ? AND path = ?`,
				project, e.Path)
			if err != nil {
				return fmt.Errorf("untrack %q: %w", e.Path, err)
			}

			continue
		}

		if c.ContentChanged || e.Seq == 0 {
			seq++
			e.Seq = seq
		}

		if e.FoldKey == "" {
			e.FoldKey = pathsafe.FoldKey(e.Path)
		}

		var target any
		if e.Kind == Symlink {
			target = e.Target
		}

		_, err := upsert.ExecContext(ctx,
			project, e.Path, e.FoldKey, e.Kind, boolInt(e.Deleted),
			e.Hash, target, boolInt(e.Exec), e.Size, e.MtimeNS, e.CtimeNS,
			// The inode and device numbers are stored by their bit pattern,
			// as SQLite has no unsigned 64-bit integer.
			int64(e.Inode), int64(e.Dev), e.IndexedNS, e.Seq) //nolint:gosec // a bit-pattern round trip
		if err != nil {
			return fmt.Errorf("write entry %q: %w", e.Path, err)
		}
	}

	if seq != start {
		_, err := tx.ExecContext(ctx,
			`UPDATE index_seq SET seq = ? WHERE id = 1`, seq)
		if err != nil {
			return fmt.Errorf("write sequence: %w", err)
		}
	}

	return nil
}

// Collisions returns the groups of live paths in a project that differ
// only by case or Unicode normalisation, and so would collide on a
// case-insensitive or normalising filesystem such as macOS's.
func (ix *Index) Collisions(ctx context.Context, project int64) ([][]string, error) {
	rows, err := ix.db.QueryContext(ctx, `
SELECT fold_key, path FROM entry
WHERE project = ? AND deleted = 0 AND fold_key IN (
      SELECT fold_key FROM entry WHERE project = ? AND deleted = 0
      GROUP BY fold_key HAVING count(*) > 1)
ORDER BY fold_key, path`, project, project)
	if err != nil {
		return nil, fmt.Errorf("find collisions: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var (
		out  [][]string
		last string
	)

	for rows.Next() {
		var key, p string

		err := rows.Scan(&key, &p)
		if err != nil {
			return nil, fmt.Errorf("read collision: %w", err)
		}

		if len(out) == 0 || key != last {
			out = append(out, nil)
			last = key
		}

		out[len(out)-1] = append(out[len(out)-1], p)
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("find collisions: %w", err)
	}

	return out, nil
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}

	return 0
}
