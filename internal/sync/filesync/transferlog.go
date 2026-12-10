package filesync

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Transfers are noted as they happen, added up in memory by file,
// direction and peer, and written every transferFlushInterval in one
// transaction, so that a busy sync costs the database a write every few
// seconds rather than one per file. They are kept for TransferRetention.
const (
	transferFlushInterval = 2 * time.Second
	TransferRetention     = 48 * time.Hour
)

type transferKey struct {
	project int64
	path    string
	peer    string
	out     bool
}

// transferLog holds the transfers not yet written, and tells whoever
// waits on it when it wrote some.
type transferLog struct {
	mu      sync.Mutex
	pending map[transferKey]int64
	at      map[transferKey]time.Time
	// samples are the time to reconcile's samples not yet written.
	samples []reconcileSample
	changed chan struct{}
}

func newTransferLog() *transferLog {
	return &transferLog{
		pending: make(map[transferKey]int64), at: make(map[transferKey]time.Time),
		changed: make(chan struct{}),
	}
}

// noteTransfer notes bytes of a file that crossed the wire to (out) or
// from a peer. A file whose content was already here moved nothing and
// is not noted.
func (e *Engine) noteTransfer(ref projectRef, path, peer string, out bool, n int64) {
	if n <= 0 {
		return
	}

	k := transferKey{project: ref.Project.ID, path: path, peer: peer, out: out}

	l := e.xfers
	l.mu.Lock()
	defer l.mu.Unlock()

	l.pending[k] += n
	l.at[k] = time.Now()
}

// TransfersChanged returns a channel that is closed when transfers were
// next written, or the time to reconcile has new samples, for whoever
// shows them as they happen.
func (e *Engine) TransfersChanged() <-chan struct{} {
	l := e.xfers
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.changed
}

// flushTransfers writes the transfers noted since it last ran.
func (e *Engine) flushTransfers(ctx context.Context) error {
	l := e.xfers

	l.mu.Lock()
	pending, at, samples := l.pending, l.at, l.samples
	l.pending, l.at, l.samples = make(map[transferKey]int64), make(map[transferKey]time.Time), nil
	l.mu.Unlock()

	if len(pending) == 0 && len(samples) == 0 {
		return nil
	}

	err := e.st.inTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `
INSERT INTO sync_transfer(project, path, direction, peer, bytes, at_ns)
VALUES (?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return fmt.Errorf("prepare: %w", err)
		}

		defer func() { _ = stmt.Close() }()

		for k, n := range pending {
			dir := "in"
			if k.out {
				dir = "out"
			}

			// A project removed meanwhile takes its rows with it; the
			// insert fails on the reference and is skipped.
			_, err := stmt.ExecContext(ctx, k.project, k.path, dir, k.peer, n, at[k].UnixNano())
			if err != nil && !strings.Contains(err.Error(), "FOREIGN KEY") {
				return fmt.Errorf("record transfer: %w", err)
			}
		}

		for _, s := range samples {
			dir := "out"
			if s.in {
				dir = "in"
			}

			_, err := tx.ExecContext(ctx, `
INSERT INTO reconcile_sample(project, latency_ns, at_ns, direction, peer, changes)
VALUES (?, ?, ?, ?, ?, ?)`,
				s.project, s.latency.Nanoseconds(), s.at.UnixNano(), dir, s.peer, s.changes)
			if err != nil && !strings.Contains(err.Error(), "FOREIGN KEY") {
				return fmt.Errorf("record reconcile sample: %w", err)
			}
		}

		return nil
	})
	if err != nil {
		return err
	}

	l.signal()

	return nil
}

// note keeps a sample of the time to reconcile, to be written with the
// transfers.
func (l *transferLog) note(s reconcileSample) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.samples = append(l.samples, s)
}

// signal wakes whoever waits on TransfersChanged.
func (l *transferLog) signal() {
	l.mu.Lock()
	defer l.mu.Unlock()

	close(l.changed)
	l.changed = make(chan struct{})
}

// pruneTransfers drops transfers older than the retention.
func (e *Engine) pruneTransfers(ctx context.Context) error {
	before := time.Now().Add(-TransferRetention).UnixNano()

	_, err := e.opts.DB.ExecContext(ctx, `DELETE FROM sync_transfer WHERE at_ns < ?`, before)
	if err != nil {
		return fmt.Errorf("prune transfers: %w", err)
	}

	_, err = e.opts.DB.ExecContext(ctx, `DELETE FROM reconcile_sample WHERE at_ns < ?`, before)
	if err != nil {
		return fmt.Errorf("prune reconcile samples: %w", err)
	}

	return nil
}

// ActivityQuery picks the transfers to sum up or list: a window of time,
// and optionally one parent folder or one project in it.
type ActivityQuery struct {
	From, To time.Time
	FolderID string
	Project  string
	// Direction is "in" or "out" for one way only, empty for both.
	Direction string
}

func (q ActivityQuery) where() (string, []any) {
	var (
		conds = []string{"t.at_ns >= ?", "t.at_ns < ?"}
		args  = []any{q.From.UnixNano(), q.To.UnixNano()}
	)

	if q.FolderID != "" {
		conds = append(conds, "f.folder_id = ?")
		args = append(args, q.FolderID)
	}

	if q.Project != "" {
		conds = append(conds, "p.name = ?")
		args = append(args, q.Project)
	}

	if q.Direction != "" {
		conds = append(conds, "t.direction = ?")
		args = append(args, q.Direction)
	}

	return strings.Join(conds, " AND "), args
}

// ActivityBucket is what moved in one project in one interval: the bytes
// that crossed the wire and the files they belonged to, in both
// directions.
type ActivityBucket struct {
	Start    time.Time
	FolderID string
	Project  string
	Bytes    int64
	Files    int64
}

// Activity sums the transfers up per project in intervals of step,
// counted from q.From. A file counts once in an interval, whichever way
// and to however many peers it moved.
func (e *Engine) Activity(ctx context.Context, q ActivityQuery, step time.Duration) ([]ActivityBucket, error) {
	where, args := q.where()

	//nolint:gosec // the conditions are fixed strings; the values are bound
	rows, err := e.opts.DB.QueryContext(ctx, `
SELECT (t.at_ns - ?) / ?, f.folder_id, p.name, sum(t.bytes), count(DISTINCT t.path)
FROM sync_transfer t INDEXED BY sync_transfer_at
JOIN project p ON p.id = t.project
JOIN parent_folder f ON f.id = p.folder
WHERE `+where+`
GROUP BY 1, t.project`, append([]any{q.From.UnixNano(), step.Nanoseconds()}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("sum transfers: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []ActivityBucket

	for rows.Next() {
		var (
			b ActivityBucket
			i int64
		)

		err := rows.Scan(&i, &b.FolderID, &b.Project, &b.Bytes, &b.Files)
		if err != nil {
			return nil, fmt.Errorf("read transfer sums: %w", err)
		}

		b.Start = q.From.Add(time.Duration(i) * step)
		out = append(out, b)
	}

	return out, rows.Err() //nolint:wrapcheck // the rows' own error
}

// Transfer is one file that moved.
type Transfer struct {
	FolderID string
	Project  string
	Path     string
	Out      bool
	Peer     string
	Bytes    int64
	At       time.Time
}

// Transfers lists the files that moved, the most bytes first, at most
// limit of them.
func (e *Engine) Transfers(ctx context.Context, q ActivityQuery, limit int) ([]Transfer, error) {
	where, args := q.where()

	//nolint:gosec // the conditions are fixed strings; the values are bound
	rows, err := e.opts.DB.QueryContext(ctx, `
SELECT f.folder_id, p.name, t.path, t.direction = 'out', t.peer, sum(t.bytes), max(t.at_ns)
FROM sync_transfer t INDEXED BY sync_transfer_at
JOIN project p ON p.id = t.project
JOIN parent_folder f ON f.id = p.folder
WHERE `+where+`
GROUP BY t.project, t.path, t.direction, t.peer
ORDER BY 6 DESC
LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("list transfers: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []Transfer

	for rows.Next() {
		var (
			t  Transfer
			at int64
		)

		err := rows.Scan(&t.FolderID, &t.Project, &t.Path, &t.Out, &t.Peer, &t.Bytes, &at)
		if err != nil {
			return nil, fmt.Errorf("read transfers: %w", err)
		}

		t.At = time.Unix(0, at)
		out = append(out, t)
	}

	return out, rows.Err() //nolint:wrapcheck // the rows' own error
}
