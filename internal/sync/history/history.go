// Package history keeps the history of changes applied to a project from
// peers, so that it can be seen which peer deleted a file.
package history

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/index"
)

// Retention is how long history is kept.
const Retention = 90 * 24 * time.Hour

// DefaultLimit is how many entries a listing returns unless asked for
// another number, and MaxLimit the most it returns.
const (
	DefaultLimit = 100
	MaxLimit     = 1000
)

// Op is what happened to a path.
type Op string

const (
	Create Op = "create"
	Modify Op = "modify"
	Delete Op = "delete"
)

// Change is a change applied to a path.
type Change struct {
	Path string
	Kind index.Kind
	Op   Op
	Size int64
	// ChangedBy is the peer that made the change, ReceivedFrom the peer
	// that sent it to this machine.
	ChangedBy    string
	ReceivedFrom string
}

// Record writes changes applied to a project, within the transaction that
// commits them.
func Record(ctx context.Context, tx *sql.Tx, project int64, at time.Time, changes []Change) error {
	if len(changes) == 0 {
		return nil
	}

	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO change_history(project, path, kind, op, size, changed_by, received_from, at_ns)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("prepare history insert: %w", err)
	}

	defer func() { _ = stmt.Close() }()

	for _, c := range changes {
		_, err := stmt.ExecContext(ctx, project, c.Path, c.Kind, c.Op, c.Size,
			c.ChangedBy, c.ReceivedFrom, at.UnixNano())
		if err != nil {
			return fmt.Errorf("record history of %q: %w", c.Path, err)
		}
	}

	return nil
}

// Entry is a recorded change.
type Entry struct {
	ID       int64
	FolderID string
	Project  string
	Change
	At time.Time
}

// Query selects history, newest first.
type Query struct {
	// FolderID and Project name the project; both are required.
	FolderID string
	Project  string
	// Path limits the listing to a path, and with Prefix to what is
	// below it as well.
	Path   string
	Prefix bool
	// Before, if not zero, lists only entries with a lower ID: the
	// cursor for the next page.
	Before int64
	// Limit is the page size; DefaultLimit if zero.
	Limit int
}

// Store reads history.
type Store struct {
	db *sql.DB
}

// NewStore creates a store on the state database.
func NewStore(db *sql.DB) *Store {
	return &Store{db: db}
}

// List returns history, newest first.
func (s *Store) List(ctx context.Context, q Query) ([]Entry, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}

	limit = min(limit, MaxLimit)

	var (
		where strings.Builder
		args  []any
	)

	where.WriteString(`f.folder_id = ? AND p.name = ?`)

	args = append(args, q.FolderID, q.Project)

	if q.Path != "" {
		if q.Prefix {
			where.WriteString(` AND (h.path = ? OR substr(h.path, 1, length(?) + 1) = ? || '/')`)

			args = append(args, q.Path, q.Path, q.Path)
		} else {
			where.WriteString(` AND h.path = ?`)

			args = append(args, q.Path)
		}
	}

	if q.Before > 0 {
		where.WriteString(` AND h.id < ?`)

		args = append(args, q.Before)
	}

	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, `
SELECT h.id, f.folder_id, p.name, h.path, h.kind, h.op, h.size,
       h.changed_by, h.received_from, h.at_ns
FROM change_history h
JOIN project p ON p.id = h.project
JOIN parent_folder f ON f.id = p.folder
WHERE `+where.String()+`
ORDER BY h.id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("list history: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []Entry

	for rows.Next() {
		var (
			e  Entry
			ns int64
		)

		err := rows.Scan(&e.ID, &e.FolderID, &e.Project, &e.Path, &e.Kind,
			&e.Op, &e.Size, &e.ChangedBy, &e.ReceivedFrom, &ns)
		if err != nil {
			return nil, fmt.Errorf("read history: %w", err)
		}

		e.At = time.Unix(0, ns)

		out = append(out, e)
	}

	return out, rows.Err() //nolint:wrapcheck // already descriptive
}

// Prune removes history older than before.
func (s *Store) Prune(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM change_history WHERE at_ns < ?`, before.UnixNano())
	if err != nil {
		return 0, fmt.Errorf("prune history: %w", err)
	}

	n, _ := res.RowsAffected()

	return n, nil
}
