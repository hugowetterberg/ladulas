package remoteadmin

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"time"
)

// DefaultAuditKeep is how many audit entries are kept; older ones are
// dropped as new ones are written.
const DefaultAuditKeep = 10000

// maxAuditText caps the request and error text stored per entry.
const maxAuditText = 4096

// Entry is one remote admin call in the audit log.
type Entry struct {
	ID       int64
	Seq      int64
	Started  time.Time
	Finished time.Time
	// PeerID is the certificate fingerprint the call came from, and
	// PeerName the name the peer had then.
	PeerID    string
	PeerName  string
	Procedure string
	// Request is the request message as JSON, truncated.
	Request string
	// Code is "ok", a Connect error code, or empty while in progress.
	Code  string
	Error string
}

// Audit is the audit log of remote admin calls made on this machine.
type Audit struct {
	db   *sql.DB
	keep int64

	mu      sync.Mutex
	changed chan struct{}
}

// NewAudit creates the audit log on a migrated database.
func NewAudit(db *sql.DB) *Audit {
	return &Audit{db: db, keep: DefaultAuditKeep, changed: make(chan struct{})}
}

// Changed returns a channel that is closed at the next change to the log.
func (a *Audit) Changed() <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.changed
}

func (a *Audit) notify() {
	a.mu.Lock()
	defer a.mu.Unlock()

	close(a.changed)
	a.changed = make(chan struct{})
}

func truncate(s string) string {
	if len(s) <= maxAuditText {
		return s
	}

	return s[:maxAuditText] + "…"
}

func (a *Audit) write(ctx context.Context, fn func(tx *sql.Tx, seq int64) error) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	// The log is this machine's own and never replicated, and its newest
	// rows are never dropped, so the next sequence number can come from
	// the highest one.
	var seq int64

	err = tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(seq), 0) + 1 FROM admin_audit`).Scan(&seq)
	if err != nil {
		return fmt.Errorf("next audit sequence: %w", err)
	}

	err = fn(tx, seq)
	if err != nil {
		return err
	}

	err = tx.Commit()
	if err != nil {
		return fmt.Errorf("commit audit entry: %w", err)
	}

	a.notify()

	return nil
}

// Start records a call that is starting and returns its ID.
func (a *Audit) Start(ctx context.Context, e Entry) (int64, error) {
	var id int64

	err := a.write(ctx, func(tx *sql.Tx, seq int64) error {
		res, err := tx.ExecContext(ctx, `
INSERT INTO admin_audit(seq, started_ns, peer_id, peer_name, procedure, request)
VALUES (?, ?, ?, ?, ?, ?)`,
			seq, e.Started.UnixNano(), e.PeerID, e.PeerName, e.Procedure, truncate(e.Request))
		if err != nil {
			return fmt.Errorf("write audit entry: %w", err)
		}

		id, err = res.LastInsertId()
		if err != nil {
			return fmt.Errorf("write audit entry: %w", err)
		}

		_, err = tx.ExecContext(ctx, `DELETE FROM admin_audit WHERE id <= ?`, id-a.keep)
		if err != nil {
			return fmt.Errorf("prune audit log: %w", err)
		}

		return nil
	})

	return id, err
}

// SetRequest records the request of a call that received it after it
// started, as a streaming call does.
func (a *Audit) SetRequest(ctx context.Context, id int64, request string) error {
	return a.write(ctx, func(tx *sql.Tx, seq int64) error {
		_, err := tx.ExecContext(ctx,
			`UPDATE admin_audit SET seq = ?, request = ? WHERE id = ?`,
			seq, truncate(request), id)
		if err != nil {
			return fmt.Errorf("update audit entry: %w", err)
		}

		return nil
	})
}

// Finish records how a call ended.
func (a *Audit) Finish(ctx context.Context, id int64, now time.Time, code, msg string) error {
	return a.write(ctx, func(tx *sql.Tx, seq int64) error {
		_, err := tx.ExecContext(ctx, `
UPDATE admin_audit SET seq = ?, finished_ns = ?, code = ?, error = ? WHERE id = ?`,
			seq, now.UnixNano(), code, truncate(msg), id)
		if err != nil {
			return fmt.Errorf("complete audit entry: %w", err)
		}

		return nil
	})
}

const auditColumns = `id, seq, started_ns, finished_ns, peer_id, peer_name,
	procedure, request, code, error`

func (a *Audit) query(ctx context.Context, q string, args ...any) ([]Entry, error) {
	//nolint:gosec // q is one of the fixed clauses below, and values are bound.
	rows, err := a.db.QueryContext(ctx, `SELECT `+auditColumns+` FROM admin_audit `+q, args...)
	if err != nil {
		return nil, fmt.Errorf("read audit log: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var entries []Entry

	for rows.Next() {
		var (
			e        Entry
			started  int64
			finished sql.NullInt64
		)

		err := rows.Scan(&e.ID, &e.Seq, &started, &finished, &e.PeerID,
			&e.PeerName, &e.Procedure, &e.Request, &e.Code, &e.Error)
		if err != nil {
			return nil, fmt.Errorf("read audit entry: %w", err)
		}

		e.Started = time.Unix(0, started)

		if finished.Valid {
			e.Finished = time.Unix(0, finished.Int64)
		}

		entries = append(entries, e)
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("read audit log: %w", err)
	}

	return entries, nil
}

// List returns up to limit entries, newest first, with an ID below
// beforeID unless it is 0.
func (a *Audit) List(ctx context.Context, limit int, beforeID int64) ([]Entry, error) {
	if beforeID <= 0 {
		return a.query(ctx, `ORDER BY id DESC LIMIT ?`, limit)
	}

	return a.query(ctx, `WHERE id < ? ORDER BY id DESC LIMIT ?`, beforeID, limit)
}

// After returns up to limit entries written after seq, in the order they
// were written.
func (a *Audit) After(ctx context.Context, seq int64, limit int) ([]Entry, error) {
	return a.query(ctx, `WHERE seq > ? ORDER BY seq LIMIT ?`, seq, limit)
}
