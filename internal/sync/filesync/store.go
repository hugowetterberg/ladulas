package filesync

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/index"
)

// hashSize is the length of a BLAKE3 content hash in bytes.
const hashSize = 32

// Entry is a path of a project as it is replicated: its content and the
// version of it.
type Entry struct {
	Path    string
	Kind    index.Kind
	Deleted bool
	Hash    []byte
	Target  string
	Exec    bool
	Size    int64
	MtimeNS int64

	Version    Version
	ModifiedBy string
	// Seq is the sequence number of the entry on the machine that holds
	// it.
	Seq int64
	// IndexedNS is when this machine recorded the entry, in Unix
	// nanoseconds. It is local, and not sent to peers.
	IndexedNS int64
}

// SameContent reports whether two entries hold the same thing: both
// deleted, or the same kind with the same hash, target and exec bit.
func (e Entry) SameContent(o Entry) bool {
	if e.Deleted || o.Deleted {
		return e.Deleted == o.Deleted
	}

	return e.Kind == o.Kind && bytes.Equal(e.Hash, o.Hash) &&
		e.Target == o.Target && e.Exec == o.Exec
}

// store is the sync engine's part of the state database.
type store struct {
	db   *sql.DB
	self string
}

func newID() string {
	var b [12]byte

	_, _ = rand.Read(b[:])

	return hex.EncodeToString(b[:])
}

// inTx runs fn in a transaction.
func (s *store) inTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	err = fn(tx)
	if err != nil {
		return err
	}

	err = tx.Commit()
	if err != nil {
		return fmt.Errorf("commit: %w", err)
	}

	return nil
}

// durableTx runs fn in a transaction whose commit has reached the disk
// when durableTx returns. The database runs with synchronous=NORMAL, under
// which a commit can be lost to a power failure; an intent row must not
// be, because the rename it announces may survive.
func (s *store) durableTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("take connection: %w", err)
	}

	defer func() { _ = conn.Close() }()

	_, err = conn.ExecContext(ctx, `PRAGMA synchronous = FULL`)
	if err != nil {
		return fmt.Errorf("set synchronous commit: %w", err)
	}

	defer func() {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), `PRAGMA synchronous = NORMAL`)
	}()

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	err = fn(tx)
	if err != nil {
		return err
	}

	err = tx.Commit()
	if err != nil {
		return fmt.Errorf("commit: %w", err)
	}

	return nil
}

// indexID returns the ID of this machine's index, creating it on first
// use. A new state database gets a new ID, which tells peers that the
// sequence numbers they remember mean nothing any more.
func (s *store) indexID(ctx context.Context) (string, error) {
	var id string

	err := s.inTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx,
			`SELECT value FROM meta WHERE key = 'index_id'`).Scan(&id)
		if err == nil {
			return nil
		}

		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read index ID: %w", err)
		}

		id = newID()

		_, err = tx.ExecContext(ctx,
			`INSERT INTO meta(key, value) VALUES ('index_id', ?)`, id)
		if err != nil {
			return fmt.Errorf("write index ID: %w", err)
		}

		return nil
	})

	return id, err
}

// currentSeq is the last sequence number handed out.
func (s *store) currentSeq(ctx context.Context) (int64, error) {
	var seq int64

	err := s.db.QueryRowContext(ctx,
		`SELECT seq FROM index_seq WHERE id = 1`).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("read sequence: %w", err)
	}

	return seq, nil
}

// stamp gives every entry of a project that changed locally its new
// version: the old version with this machine's counter set to the entry's
// sequence number. Only entries after floor are looked at; the new floor
// is returned. A path with an intent row is left alone: what the scan saw
// there is an apply in progress, or what a crash left of one.
func (s *store) stamp(ctx context.Context, project, floor int64) (int64, error) {
	newFloor := floor

	err := s.inTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx,
			`SELECT seq FROM index_seq WHERE id = 1`).Scan(&newFloor)
		if err != nil {
			return fmt.Errorf("read sequence: %w", err)
		}

		rows, err := tx.QueryContext(ctx, `
SELECT e.path, e.seq, v.version FROM entry e
LEFT JOIN entry_version v ON v.project = e.project AND v.path = e.path
WHERE e.project = ? AND e.seq > ? AND (v.seq IS NULL OR v.seq != e.seq)
AND NOT EXISTS (SELECT 1 FROM intent i
                WHERE i.project = e.project AND i.path = e.path)`,
			project, floor)
		if err != nil {
			return fmt.Errorf("find local changes: %w", err)
		}

		type change struct {
			path string
			seq  int64
			old  sql.NullString
		}

		var changes []change

		for rows.Next() {
			var c change

			err := rows.Scan(&c.path, &c.seq, &c.old)
			if err != nil {
				_ = rows.Close()

				return fmt.Errorf("read local change: %w", err)
			}

			changes = append(changes, c)
		}

		err = errors.Join(rows.Err(), rows.Close())
		if err != nil {
			return fmt.Errorf("read local changes: %w", err)
		}

		if len(changes) == 0 {
			return nil
		}

		versions, err := newVersionWriter(ctx, tx, project)
		if err != nil {
			return err
		}

		defer versions.Close()

		for _, c := range changes {
			old, err := DecodeVersion(c.old.String)
			if err != nil {
				return err
			}

			err = versions.put(ctx, c.path,
				old.With(s.self, counter(c.seq)), s.self, c.seq)
			if err != nil {
				return err
			}
		}

		return nil
	})

	return newFloor, err
}

// versionWriter writes versions of a project's entries within a
// transaction, with a statement prepared once.
type versionWriter struct {
	project int64
	stmt    *sql.Stmt
}

func newVersionWriter(ctx context.Context, tx *sql.Tx, project int64) (*versionWriter, error) {
	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO entry_version(project, path, version, modified_by, seq)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(project, path) DO UPDATE SET version = excluded.version,
       modified_by = excluded.modified_by, seq = excluded.seq`)
	if err != nil {
		return nil, fmt.Errorf("prepare version write: %w", err)
	}

	return &versionWriter{project: project, stmt: stmt}, nil
}

func (w *versionWriter) Close() {
	_ = w.stmt.Close()
}

func (w *versionWriter) put(ctx context.Context, path string, v Version, modifiedBy string, seq int64) error {
	_, err := w.stmt.ExecContext(ctx, w.project, path, v.Encode(), modifiedBy, seq)
	if err != nil {
		return fmt.Errorf("write version of %q: %w", path, err)
	}

	return nil
}

// putVersion writes one version.
func putVersion(
	ctx context.Context, tx *sql.Tx, project int64, path string,
	v Version, modifiedBy string, seq int64,
) error {
	w, err := newVersionWriter(ctx, tx, project)
	if err != nil {
		return err
	}

	defer w.Close()

	return w.put(ctx, path, v, modifiedBy, seq)
}

const entrySelect = `SELECT e.path, e.kind, e.deleted, e.hash, e.target,
e.exec, e.size, e.mtime_ns, e.seq, v.version, v.modified_by, v.seq,
e.indexed_ns
FROM entry e
LEFT JOIN entry_version v ON v.project = e.project AND v.path = e.path`

type rowScanner interface {
	Scan(dest ...any) error
}

// scanEntry reads a row of entrySelect. stamped is false for an entry
// whose version does not belong to its current sequence number.
func scanEntry(row rowScanner) (e Entry, stamped bool, err error) {
	var (
		target, version, modifiedBy sql.NullString
		deleted, exec               int64
		vseq                        sql.NullInt64
	)

	err = row.Scan(&e.Path, &e.Kind, &deleted, &e.Hash, &target, &exec,
		&e.Size, &e.MtimeNS, &e.Seq, &version, &modifiedBy, &vseq, &e.IndexedNS)
	if err != nil {
		return Entry{}, false, fmt.Errorf("scan entry: %w", err)
	}

	e.Deleted = deleted != 0
	e.Exec = exec != 0
	e.Target = target.String
	e.ModifiedBy = modifiedBy.String

	e.Version, err = DecodeVersion(version.String)
	if err != nil {
		return Entry{}, false, err
	}

	return e, vseq.Valid && vseq.Int64 == e.Seq, nil
}

// localEntry returns a project's entry at path with its version, or nil.
func (s *store) localEntry(ctx context.Context, project int64, path string) (*Entry, bool, error) {
	e, stamped, err := scanEntry(s.db.QueryRowContext(ctx,
		entrySelect+` WHERE e.project = ? AND e.path = ?`, project, path))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}

	if err != nil {
		return nil, false, fmt.Errorf("read entry %q: %w", path, err)
	}

	return &e, stamped, nil
}

// localEntries returns a project's entries at the given paths, by path,
// with their versions. unstamped holds the paths whose version does not
// belong to the entry's current sequence number.
func (s *store) localEntries(
	ctx context.Context, project int64, paths []string,
) (entries map[string]*Entry, unstamped map[string]bool, err error) {
	entries = make(map[string]*Entry, len(paths))
	unstamped = make(map[string]bool)

	const page = 500

	for start := 0; start < len(paths); start += page {
		chunk := paths[start:min(start+page, len(paths))]

		args := make([]any, 0, len(chunk)+1)
		args = append(args, project)

		for _, p := range chunk {
			args = append(args, p)
		}

		err := s.queryEntries(ctx, entries, unstamped, entrySelect+
			` WHERE e.project = ? AND e.path IN (?`+strings.Repeat(", ?", len(chunk)-1)+`)`,
			args...)
		if err != nil {
			return nil, nil, err
		}
	}

	return entries, unstamped, nil
}

func (s *store) queryEntries(
	ctx context.Context, entries map[string]*Entry, unstamped map[string]bool,
	query string, args ...any,
) error {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("read entries: %w", err)
	}

	defer func() { _ = rows.Close() }()

	for rows.Next() {
		e, stamped, err := scanEntry(rows)
		if err != nil {
			return fmt.Errorf("read entry: %w", err)
		}

		entries[e.Path] = &e

		if !stamped {
			unstamped[e.Path] = true
		}
	}

	err = rows.Err()
	if err != nil {
		return fmt.Errorf("read entries: %w", err)
	}

	return nil
}

// liveChildren returns the live entries below dir, with whether each is
// stamped.
func (s *store) liveChildren(ctx context.Context, project int64, dir string) (map[string]Entry, bool, error) {
	rows, err := s.db.QueryContext(ctx, entrySelect+`
WHERE e.project = ? AND e.path >= ? AND e.path < ? AND e.deleted = 0`,
		project, dir+"/", dir+"0")
	if err != nil {
		return nil, false, fmt.Errorf("list children of %q: %w", dir, err)
	}

	defer func() { _ = rows.Close() }()

	out := make(map[string]Entry)
	allStamped := true

	for rows.Next() {
		e, stamped, err := scanEntry(rows)
		if err != nil {
			return nil, false, fmt.Errorf("read child of %q: %w", dir, err)
		}

		out[e.Path] = e
		allStamped = allStamped && stamped
	}

	err = rows.Err()
	if err != nil {
		return nil, false, fmt.Errorf("list children of %q: %w", dir, err)
	}

	return out, allStamped, nil
}

// liveEntries returns every live entry of a project, and the paths of
// those that still have to be stamped.
func (s *store) liveEntries(ctx context.Context, project int64) (map[string]Entry, map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, entrySelect+`
WHERE e.project = ? AND e.deleted = 0`, project)
	if err != nil {
		return nil, nil, fmt.Errorf("list live entries: %w", err)
	}

	defer func() { _ = rows.Close() }()

	out := make(map[string]Entry)
	unstamped := make(map[string]bool)

	for rows.Next() {
		e, stamped, err := scanEntry(rows)
		if err != nil {
			return nil, nil, fmt.Errorf("read live entry: %w", err)
		}

		out[e.Path] = e

		if !stamped {
			unstamped[e.Path] = true
		}
	}

	err = rows.Err()
	if err != nil {
		return nil, nil, fmt.Errorf("list live entries: %w", err)
	}

	return out, unstamped, nil
}

// entriesAfter returns up to limit stamped entries of a project with a
// sequence number above after, in order. Entries with an intent row are
// skipped, and the list stops short of an entry that still has to be
// stamped. more reports that the list was cut.
func (s *store) entriesAfter(
	ctx context.Context, project, after int64, limit int,
) (entries []Entry, last int64, more bool, err error) {
	rows, err := s.db.QueryContext(ctx, entrySelect+`
WHERE e.project = ? AND e.seq > ?
AND NOT EXISTS (SELECT 1 FROM intent i
                WHERE i.project = e.project AND i.path = e.path)
ORDER BY e.seq LIMIT ?`, project, after, limit)
	if err != nil {
		return nil, 0, false, fmt.Errorf("list entries: %w", err)
	}

	defer func() { _ = rows.Close() }()

	last = after
	n := 0

	for rows.Next() {
		e, stamped, err := scanEntry(rows)
		if err != nil {
			return nil, 0, false, fmt.Errorf("read entry: %w", err)
		}

		n++

		if !stamped {
			err = rows.Err()
			if err != nil {
				return nil, 0, false, fmt.Errorf("list entries: %w", err)
			}

			return entries, last, true, nil
		}

		entries = append(entries, e)
		last = e.Seq
	}

	err = rows.Err()
	if err != nil {
		return nil, 0, false, fmt.Errorf("list entries: %w", err)
	}

	return entries, last, n >= limit, nil
}

// changedProjects returns, for every project with an entry above after,
// its highest sequence number.
func (s *store) changedProjects(ctx context.Context, after int64) (map[int64]int64, error) {
	rows, err := s.db.QueryContext(ctx,
		// Without INDEXED BY, SQLite prefers walking a whole index
		// that is already in project order over the range of entry_seq
		// that holds the few changes there are.
		`SELECT project, max(seq) FROM entry INDEXED BY entry_seq
WHERE seq > ? GROUP BY project`, after)
	if err != nil {
		return nil, fmt.Errorf("find changed projects: %w", err)
	}

	defer func() { _ = rows.Close() }()

	out := make(map[int64]int64)

	for rows.Next() {
		var p, seq int64

		err := rows.Scan(&p, &seq)
		if err != nil {
			return nil, fmt.Errorf("read changed project: %w", err)
		}

		out[p] = seq
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("find changed projects: %w", err)
	}

	return out, nil
}

// projectMaxSeq is the highest sequence number among a project's entries.
func (s *store) projectMaxSeq(ctx context.Context, project int64) (int64, error) {
	var seq int64

	err := s.db.QueryRowContext(ctx,
		`SELECT coalesce(max(seq), 0) FROM entry WHERE project = ?`, project).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("read project sequence: %w", err)
	}

	return seq, nil
}

// folderProject is a project of a parent folder with what its sync
// status is computed from.
type folderProject struct {
	ID       int64
	OptedOut bool
	Paused   bool
	// MaxSeq is the highest sequence number among the project's
	// entries, as projectMaxSeq.
	MaxSeq int64
	// Peers holds the watermarks of the peers that hold the project, as
	// peerProjects.
	Peers map[string]peerProject
}

// folderProjects reads, for every project of a parent folder by name,
// whether this machine opted out of it, its highest sequence number and
// the peers' watermarks, in two queries rather than per project.
func (s *store) folderProjects(ctx context.Context, folder int64) (map[string]*folderProject, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT p.id, p.name,
       EXISTS (SELECT 1 FROM project_optout o WHERE o.project = p.id),
       EXISTS (SELECT 1 FROM project_pause z WHERE z.project = p.id),
       coalesce((SELECT max(e.seq) FROM entry e WHERE e.project = p.id), 0)
FROM project p WHERE p.folder = ?`, folder)
	if err != nil {
		return nil, fmt.Errorf("list projects of folder: %w", err)
	}

	defer func() { _ = rows.Close() }()

	out := make(map[string]*folderProject)
	byID := make(map[int64]*folderProject)

	for rows.Next() {
		var (
			name string
			fp   = folderProject{Peers: make(map[string]peerProject)}
		)

		err := rows.Scan(&fp.ID, &name, &fp.OptedOut, &fp.Paused, &fp.MaxSeq)
		if err != nil {
			return nil, fmt.Errorf("read project of folder: %w", err)
		}

		out[name] = &fp
		byID[fp.ID] = &fp
	}

	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return nil, fmt.Errorf("list projects of folder: %w", err)
	}

	rows, err = s.db.QueryContext(ctx, `
SELECT pp.peer, pp.project, pp.recv_index_id, pp.recv_seq,
       pp.ack_applied, pp.ack_durable
FROM peer_project pp JOIN project p ON p.id = pp.project
WHERE p.folder = ?`, folder)
	if err != nil {
		return nil, fmt.Errorf("list peers of folder: %w", err)
	}

	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var (
			peer    string
			project int64
			pp      peerProject
		)

		err := rows.Scan(&peer, &project, &pp.RecvIndexID, &pp.RecvSeq, &pp.AckApplied, &pp.AckDurable)
		if err != nil {
			return nil, fmt.Errorf("read peer of folder: %w", err)
		}

		if fp := byID[project]; fp != nil {
			fp.Peers[peer] = pp
		}
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("list peers of folder: %w", err)
	}

	return out, nil
}

// --- Intents ---------------------------------------------------------

// Intent states.
const (
	intentPending = "pending"
	intentRefetch = "refetch"
)

// intent is an intent row: the version of a path that is being moved into
// the tree.
type intent struct {
	Project int64
	Entry   Entry
	TmpName string
	Peer    string
	State   string
}

const intentUpsert = `
INSERT INTO intent(project, path, kind, deleted, hash, target, exec, size,
       mtime_ns, version, modified_by, tmp_name, peer, state, created_ns)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(project, path) DO UPDATE SET kind = excluded.kind,
       deleted = excluded.deleted, hash = excluded.hash,
       target = excluded.target, exec = excluded.exec, size = excluded.size,
       mtime_ns = excluded.mtime_ns, version = excluded.version,
       modified_by = excluded.modified_by, tmp_name = excluded.tmp_name,
       peer = excluded.peer, state = excluded.state`

// putIntent writes an intent row with a statement prepared from
// intentUpsert.
func putIntent(ctx context.Context, stmt *sql.Stmt, in intent) error {
	e := in.Entry

	_, err := stmt.ExecContext(ctx,
		in.Project, e.Path, e.Kind, boolInt(e.Deleted), e.Hash, e.Target,
		boolInt(e.Exec), e.Size, e.MtimeNS, e.Version.Encode(), e.ModifiedBy,
		in.TmpName, in.Peer, intentPending, time.Now().UnixNano())
	if err != nil {
		return fmt.Errorf("write intent for %q: %w", e.Path, err)
	}

	return nil
}

func deleteIntent(ctx context.Context, tx *sql.Tx, project int64, path string) error {
	_, err := tx.ExecContext(ctx,
		`DELETE FROM intent WHERE project = ? AND path = ?`, project, path)
	if err != nil {
		return fmt.Errorf("remove intent for %q: %w", path, err)
	}

	return nil
}

const intentSelect = `SELECT project, path, kind, deleted, hash, target, exec,
size, mtime_ns, version, modified_by, tmp_name, peer, state FROM intent`

func scanIntent(row rowScanner) (intent, error) {
	var (
		in            intent
		deleted, exec int64
		version       string
	)

	e := &in.Entry

	err := row.Scan(&in.Project, &e.Path, &e.Kind, &deleted, &e.Hash, &e.Target,
		&exec, &e.Size, &e.MtimeNS, &version, &e.ModifiedBy, &in.TmpName,
		&in.Peer, &in.State)
	if err != nil {
		return intent{}, fmt.Errorf("scan intent: %w", err)
	}

	e.Deleted = deleted != 0
	e.Exec = exec != 0

	e.Version, err = DecodeVersion(version)
	if err != nil {
		return intent{}, err
	}

	return in, nil
}

// intents lists every intent row.
func (s *store) intents(ctx context.Context) ([]intent, error) {
	rows, err := s.db.QueryContext(ctx, intentSelect+` ORDER BY project, path`)
	if err != nil {
		return nil, fmt.Errorf("list intents: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []intent

	for rows.Next() {
		in, err := scanIntent(rows)
		if err != nil {
			return nil, fmt.Errorf("read intent: %w", err)
		}

		out = append(out, in)
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("list intents: %w", err)
	}

	return out, nil
}

// projectIntents returns the intent rows of a project, by path.
func (s *store) projectIntents(ctx context.Context, project int64) (map[string]*intent, error) {
	rows, err := s.db.QueryContext(ctx, intentSelect+` WHERE project = ?`, project)
	if err != nil {
		return nil, fmt.Errorf("list intents: %w", err)
	}

	defer func() { _ = rows.Close() }()

	out := make(map[string]*intent)

	for rows.Next() {
		in, err := scanIntent(rows)
		if err != nil {
			return nil, fmt.Errorf("read intent: %w", err)
		}

		out[in.Entry.Path] = &in
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("list intents: %w", err)
	}

	return out, nil
}

// touchUnstamped gives an entry that changed locally a fresh sequence
// number. An entry is neither stamped nor announced while it has an
// intent row; when the intent goes away without the entry being committed,
// a local change made in the meantime has to be seen again.
func touchUnstamped(ctx context.Context, tx *sql.Tx, project int64, path string) error {
	var n int

	err := tx.QueryRowContext(ctx, `
SELECT count(*) FROM entry e
LEFT JOIN entry_version v ON v.project = e.project AND v.path = e.path
WHERE e.project = ? AND e.path = ? AND (v.seq IS NULL OR v.seq != e.seq)`,
		project, path).Scan(&n)
	if err != nil {
		return fmt.Errorf("check entry %q: %w", path, err)
	}

	if n == 0 {
		return nil
	}

	seq, err := index.NextSeq(ctx, tx)
	if err != nil {
		return fmt.Errorf("allocate a sequence number: %w", err)
	}

	_, err = tx.ExecContext(ctx,
		`UPDATE entry SET seq = ? WHERE project = ? AND path = ?`, seq, project, path)
	if err != nil {
		return fmt.Errorf("touch entry %q: %w", path, err)
	}

	return nil
}

// --- Watermarks ------------------------------------------------------

// peerProject is where this machine and a peer are with each other's
// index of a project.
type peerProject struct {
	RecvIndexID string
	RecvSeq     int64
	AckApplied  int64
	AckDurable  int64
}

func (s *store) peerProject(ctx context.Context, peer string, project int64) (peerProject, bool, error) {
	var pp peerProject

	err := s.db.QueryRowContext(ctx, `
SELECT recv_index_id, recv_seq, ack_applied, ack_durable FROM peer_project
WHERE peer = ? AND project = ?`, peer, project).Scan(
		&pp.RecvIndexID, &pp.RecvSeq, &pp.AckApplied, &pp.AckDurable)
	if errors.Is(err, sql.ErrNoRows) {
		return pp, false, nil
	}

	if err != nil {
		return pp, false, fmt.Errorf("read peer watermarks: %w", err)
	}

	return pp, true, nil
}

// ensurePeerProject makes sure the peer counts as holding the project: a
// tombstone waits for every peer with a row.
func (s *store) ensurePeerProject(ctx context.Context, peer string, project int64) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO peer_project(peer, project) VALUES (?, ?) ON CONFLICT DO NOTHING`,
		peer, project)
	if err != nil {
		return fmt.Errorf("record peer for project: %w", err)
	}

	return nil
}

func (s *store) dropPeerProject(ctx context.Context, peer string, project int64) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM peer_project WHERE peer = ? AND project = ?`, peer, project)
	if err != nil {
		return fmt.Errorf("drop peer from project: %w", err)
	}

	return nil
}

// resetAcks forgets what a peer acknowledged, when it turns out to have
// lost the state it acknowledged with.
func (s *store) resetAcks(ctx context.Context, peer string, project int64) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE peer_project SET ack_applied = 0, ack_durable = 0
WHERE peer = ? AND project = ?`, peer, project)
	if err != nil {
		return fmt.Errorf("reset peer watermarks: %w", err)
	}

	return nil
}

// recordAck stores how far a peer has applied and made durable this
// machine's index. Watermarks never move back.
func (s *store) recordAck(ctx context.Context, peer string, project, applied, durable int64) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE peer_project SET ack_applied = max(ack_applied, ?),
       ack_durable = max(ack_durable, ?)
WHERE peer = ? AND project = ?`, applied, durable, peer, project)
	if err != nil {
		return fmt.Errorf("record peer watermarks: %w", err)
	}

	return nil
}

// resumeAcks sets a peer's watermarks to where it resumes after on a new
// stream: what it made durable, and so what it holds after any crash.
// An applied acknowledgement beyond it may have been undone by a power
// loss before the peer committed, and is not kept.
func (s *store) resumeAcks(ctx context.Context, peer string, project, resume int64) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE peer_project SET ack_applied = ?, ack_durable = max(ack_durable, ?)
WHERE peer = ? AND project = ?`, resume, resume, peer, project)
	if err != nil {
		return fmt.Errorf("record peer watermarks: %w", err)
	}

	return nil
}

func setRecv(ctx context.Context, tx *sql.Tx, peer string, project int64, indexID string, seq int64) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO peer_project(peer, project, recv_index_id, recv_seq)
VALUES (?, ?, ?, ?)
ON CONFLICT(peer, project) DO UPDATE SET
       recv_index_id = excluded.recv_index_id, recv_seq = excluded.recv_seq`,
		peer, project, indexID, seq)
	if err != nil {
		return fmt.Errorf("record received sequence: %w", err)
	}

	return nil
}

// peerProjects lists the peers that hold a project, with their watermarks.
func (s *store) peerProjects(ctx context.Context, project int64) (map[string]peerProject, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT peer, recv_index_id, recv_seq, ack_applied, ack_durable
FROM peer_project WHERE project = ?`, project)
	if err != nil {
		return nil, fmt.Errorf("list peers of project: %w", err)
	}

	defer func() { _ = rows.Close() }()

	out := make(map[string]peerProject)

	for rows.Next() {
		var (
			peer string
			pp   peerProject
		)

		err := rows.Scan(&peer, &pp.RecvIndexID, &pp.RecvSeq, &pp.AckApplied, &pp.AckDurable)
		if err != nil {
			return nil, fmt.Errorf("read peer of project: %w", err)
		}

		out[peer] = pp
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("list peers of project: %w", err)
	}

	return out, nil
}

// releaseTombstones drops the tombstones of a project that every peer
// holding the project has made durable. With no peer holding it, every
// tombstone goes: there is nobody to tell.
func (s *store) releaseTombstones(ctx context.Context, project int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
DELETE FROM entry WHERE project = ?1 AND deleted = 1
AND seq <= coalesce((SELECT min(ack_durable) FROM peer_project
                     WHERE project = ?1), 9223372036854775807)
AND NOT EXISTS (SELECT 1 FROM intent i
                WHERE i.project = entry.project AND i.path = entry.path)
AND EXISTS (SELECT 1 FROM entry_version v
            WHERE v.project = entry.project AND v.path = entry.path
            AND v.seq = entry.seq)`, project)
		if err != nil {
			return fmt.Errorf("release tombstones: %w", err)
		}

		released, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("release tombstones: %w", err)
		}

		if released == 0 {
			return nil
		}

		// Versions of entries that are gone, released just now or
		// untracked by the scanner earlier.
		_, err = tx.ExecContext(ctx, `
DELETE FROM entry_version WHERE project = ?1 AND NOT EXISTS (
       SELECT 1 FROM entry e WHERE e.project = entry_version.project
       AND e.path = entry_version.path)`, project)
		if err != nil {
			return fmt.Errorf("drop released versions: %w", err)
		}

		return nil
	})
}

// --- Opt-out ---------------------------------------------------------

func (s *store) optedOut(ctx context.Context, project int64) (bool, string, error) {
	var trashID string

	err := s.db.QueryRowContext(ctx,
		`SELECT trash_id FROM project_optout WHERE project = ?`, project).Scan(&trashID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}

	if err != nil {
		return false, "", fmt.Errorf("read opt-out: %w", err)
	}

	return true, trashID, nil
}

// --- Pause -----------------------------------------------------------

func (s *store) paused(ctx context.Context, project int64) (bool, error) {
	var paused bool

	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM project_pause WHERE project = ?)`, project).Scan(&paused)
	if err != nil {
		return false, fmt.Errorf("read project pause: %w", err)
	}

	return paused, nil
}

// --- Trash and conflicts ---------------------------------------------

// trashRecovered is the reason given to what goes to the trash while
// recovering from an apply that a crash interrupted.
const trashRecovered = "recovered"

// TrashItem is an old local version kept in a parent folder's trash.
type TrashItem struct {
	ID string
	// FolderID is the shared ID of the parent folder.
	FolderID string
	Project  string
	// Path within the project; empty for a whole project.
	Path string
	Kind index.Kind
	Hash []byte
	Size int64
	// Reason says why it is here: "overwritten", "deleted",
	// "deleted-with-directory", "opt-out", "conflict-resolved" or
	// "recovered".
	Reason string
	// Peer whose change put it here; empty for a local action.
	Peer    string
	Trashed time.Time

	folder int64
}

func putTrash(ctx context.Context, tx *sql.Tx, t TrashItem) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO trash(id, folder, project, path, kind, hash, size, reason, peer, trashed_ns)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.folder, t.Project, t.Path, t.Kind, t.Hash, t.Size, t.Reason,
		t.Peer, t.Trashed.UnixNano())
	if err != nil {
		return fmt.Errorf("record trash item: %w", err)
	}

	return nil
}

const trashSelect = `SELECT t.id, f.folder_id, t.folder, t.project, t.path,
t.kind, t.hash, t.size, t.reason, t.peer, t.trashed_ns
FROM trash t JOIN parent_folder f ON f.id = t.folder`

func scanTrash(row rowScanner) (TrashItem, error) {
	var (
		t  TrashItem
		ns int64
	)

	err := row.Scan(&t.ID, &t.FolderID, &t.folder, &t.Project, &t.Path, &t.Kind,
		&t.Hash, &t.Size, &t.Reason, &t.Peer, &ns)
	if err != nil {
		return TrashItem{}, fmt.Errorf("scan trash item: %w", err)
	}

	t.Trashed = time.Unix(0, ns)

	return t, nil
}

func (s *store) trashItems(ctx context.Context, where string, args ...any) ([]TrashItem, error) {
	rows, err := s.db.QueryContext(ctx,
		trashSelect+` `+where+` ORDER BY t.trashed_ns, t.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("list trash: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []TrashItem

	for rows.Next() {
		t, err := scanTrash(rows)
		if err != nil {
			return nil, fmt.Errorf("read trash item: %w", err)
		}

		out = append(out, t)
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("list trash: %w", err)
	}

	return out, nil
}

func (s *store) deleteTrash(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM trash WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("remove trash item: %w", err)
	}

	return nil
}

// Conflict reasons.
const (
	// ConflictEdit: two machines changed the same path concurrently.
	ConflictEdit = "concurrent-edit"
	// ConflictEditDelete: one machine changed a path another deleted.
	// The change wins; there is nothing to keep of the delete.
	ConflictEditDelete = "edit-delete"
	// ConflictDirFile: a directory on one machine met a file on another.
	ConflictDirFile = "dir-file"
	// ConflictLocalEdit: a peer's version replaced a file that had been
	// edited locally since it was last scanned.
	ConflictLocalEdit = "local-edit"
)

// Conflict is a recorded conflict. The loser's content, when there was
// any on this machine, is kept in the parent folder's conflicts directory.
type Conflict struct {
	ID       string
	FolderID string
	Project  string
	Path     string
	Kind     index.Kind
	Reason   string
	// Stored reports whether the loser is kept in the conflicts
	// directory.
	Stored       bool
	LoserHash    []byte
	LoserMtimeNS int64
	// LoserPeer and WinnerPeer made the two versions.
	LoserPeer  string
	WinnerPeer string
	Resolved   bool
	Created    time.Time

	folder int64
}

func putConflict(ctx context.Context, tx *sql.Tx, c Conflict) error {
	var resolvedNS any
	if c.Resolved {
		resolvedNS = c.Created.UnixNano()
	}

	_, err := tx.ExecContext(ctx, `
INSERT INTO conflict(id, folder, project, path, kind, reason, stored,
       loser_hash, loser_mtime_ns, loser_peer, winner_peer, resolved,
       created_ns, resolved_ns)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.folder, c.Project, c.Path, c.Kind, c.Reason, boolInt(c.Stored),
		c.LoserHash, c.LoserMtimeNS, c.LoserPeer, c.WinnerPeer,
		boolInt(c.Resolved), c.Created.UnixNano(), resolvedNS)
	if err != nil {
		return fmt.Errorf("record conflict: %w", err)
	}

	return nil
}

func (s *store) conflicts(ctx context.Context, where string, args ...any) ([]Conflict, error) {
	//nolint:gosec // callers pass fixed conditions; the values are bound
	rows, err := s.db.QueryContext(ctx, `
SELECT c.id, f.folder_id, c.folder, c.project, c.path, c.kind, c.reason,
       c.stored, c.loser_hash, c.loser_mtime_ns, c.loser_peer, c.winner_peer,
       c.resolved, c.created_ns
FROM conflict c JOIN parent_folder f ON f.id = c.folder `+where+`
ORDER BY c.created_ns, c.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("list conflicts: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []Conflict

	for rows.Next() {
		var (
			c                Conflict
			stored, resolved int64
			ns               int64
		)

		err := rows.Scan(&c.ID, &c.FolderID, &c.folder, &c.Project, &c.Path,
			&c.Kind, &c.Reason, &stored, &c.LoserHash, &c.LoserMtimeNS,
			&c.LoserPeer, &c.WinnerPeer, &resolved, &ns)
		if err != nil {
			return nil, fmt.Errorf("read conflict: %w", err)
		}

		c.Stored = stored != 0
		c.Resolved = resolved != 0
		c.Created = time.Unix(0, ns)

		out = append(out, c)
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("list conflicts: %w", err)
	}

	return out, nil
}

// --- Chunk index -----------------------------------------------------

func (s *store) chunks(ctx context.Context, fileHash []byte) ([]Chunk, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT offset, length, hash FROM file_chunk WHERE file_hash = ? ORDER BY idx`,
		fileHash)
	if err != nil {
		return nil, fmt.Errorf("read chunk index: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []Chunk

	for rows.Next() {
		var c Chunk

		err := rows.Scan(&c.Offset, &c.Length, &c.Hash)
		if err != nil {
			return nil, fmt.Errorf("read chunk: %w", err)
		}

		out = append(out, c)
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("read chunk index: %w", err)
	}

	return out, nil
}

func (s *store) putChunks(ctx context.Context, fileHash []byte, chunks []Chunk) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`DELETE FROM file_chunk WHERE file_hash = ?`, fileHash)
		if err != nil {
			return fmt.Errorf("replace chunk index: %w", err)
		}

		for i, c := range chunks {
			_, err := tx.ExecContext(ctx, `
INSERT INTO file_chunk(file_hash, idx, offset, length, hash)
VALUES (?, ?, ?, ?, ?)`, fileHash, i, c.Offset, c.Length, c.Hash)
			if err != nil {
				return fmt.Errorf("write chunk index: %w", err)
			}
		}

		return nil
	})
}

// pruneChunks drops chunk lists of content no entry has any more.
func (s *store) pruneChunks(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `
DELETE FROM file_chunk WHERE file_hash NOT IN (
       SELECT hash FROM entry WHERE hash IS NOT NULL)`)
	if err != nil {
		return fmt.Errorf("prune chunk index: %w", err)
	}

	return nil
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}

	return 0
}

// gitLocal reports whether an entry belongs to the part of a repository
// that is not replicated as files. Inside a .git directory, file sync
// carries the config, the description, the hooks and info; objects, refs,
// the index, reflogs and everything else are git sync's, or stay on the
// machine. The .git directory itself is an entry like any other
// directory, so that it is created and deleted with the repository; a
// .git file, as a worktree or a submodule has, names a directory outside
// the tree and stays local.
func gitLocal(p string, kind index.Kind) bool {
	parts := strings.Split(p, "/")

	i := slices.Index(parts, ".git")
	if i < 0 {
		return false
	}

	rest := parts[i+1:]

	switch {
	case len(rest) == 0:
		return kind != index.Dir
	case slices.Contains(rest, ".git"), strings.HasSuffix(rest[len(rest)-1], ".lock"):
		return true
	}

	switch rest[0] {
	case "config", "description":
		return len(rest) != 1 || kind == index.Dir
	case "hooks", "info":
		return false
	default:
		return true
	}
}

// isGitDir reports whether a path names a .git entry itself.
func isGitDir(p string) bool {
	return path.Base(p) == ".git"
}
