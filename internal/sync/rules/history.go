package rules

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ErrUndoStale is returned when undoing a change to a rule that has
// changed again since: undoing it would throw the later change away.
var ErrUndoStale = errors.New("the rule has changed since; undo the later change first")

// ErrAlreadyUndone is returned when undoing a change a second time.
var ErrAlreadyUndone = errors.New("the change has been undone already")

// ErrUnprotect is returned when undoing the change that made a rule a
// person's. A person's rule stays a person's; delete it instead.
var ErrUnprotect = errors.New("a rule made a person's stays a person's; delete it instead")

// Action is what a change in the history did.
type Action string

const (
	ActionAdd    Action = "add"
	ActionEdit   Action = "edit"
	ActionDelete Action = "delete"
	// ActionUndo is a change that undid an earlier one.
	ActionUndo Action = "undo"
)

// Source is where a change in the history was made.
type Source string

const (
	// SourceLocal is a change made on this machine.
	SourceLocal Source = "local"
	// SourcePeer is a change a peer sent.
	SourcePeer Source = "peer"
)

// Snapshot is a rule as it was before or after a change.
type Snapshot struct {
	Kind     Kind   `json:"kind"`
	Tier     Tier   `json:"tier"`
	FolderID string `json:"folder_id,omitempty"`
	Project  string `json:"project,omitempty"`
	Position int64  `json:"position"`
	Pattern  string `json:"pattern"`
	// Owner is empty in a change recorded before rules had owners.
	Owner Owner `json:"owner,omitempty"`
}

// Scope is the snapshot's scope.
func (s Snapshot) Scope() Scope {
	return Scope{Tier: s.Tier, FolderID: s.FolderID, Project: s.Project}
}

func snapshotOf(r *Row) *Snapshot {
	if r == nil || r.Deleted {
		return nil
	}

	return &Snapshot{
		Kind:     r.Kind,
		Tier:     r.Scope.Tier,
		FolderID: r.Scope.FolderID,
		Project:  r.Scope.Project,
		Position: r.Position,
		Pattern:  r.Pattern,
		Owner:    r.Owner,
	}
}

// sameSnapshot compares two snapshots, owners aside: who touched a rule
// last does not make undoing an earlier change of it stale, and a change
// recorded before rules had owners has none.
func sameSnapshot(a, b *Snapshot) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}

	x, y := *a, *b
	x.Owner, y.Owner = "", ""

	return x == y
}

// protection reports whether a change did nothing but make a rule a
// person's.
func protection(h HistoryEntry) bool {
	if h.Before == nil || h.After == nil {
		return false
	}

	before, after := *h.Before, *h.After
	before.Owner, after.Owner = "", ""

	return h.Before.Owner == OwnerAgent && h.After.Owner == OwnerPerson && before == after
}

func actionFor(old, next *Row) Action {
	switch {
	case old == nil || old.Deleted:
		return ActionAdd
	case next.Deleted:
		return ActionDelete
	default:
		return ActionEdit
	}
}

// HistoryEntry is one change to a rule or an approval.
type HistoryEntry struct {
	ID     int64
	At     time.Time
	RuleID string
	Action Action
	Source Source
	// Actor is who made a local change ("cli", "app", "mcp"), or the
	// peer a change came from.
	Actor string
	// ModifiedBy is the peer whose version of the rule this is.
	ModifiedBy string
	// Before is nil when the rule did not exist, After when it was
	// deleted.
	Before *Snapshot
	After  *Snapshot
	// Undoes is the change this one undid, UndoneBy the change that
	// undid this one; 0 when there is none.
	Undoes   int64
	UndoneBy int64
}

// encodeSnapshot encodes a snapshot for the history, with no snapshot as
// NULL.
func encodeSnapshot(s *Snapshot) (sql.NullString, error) {
	if s == nil {
		return sql.NullString{}, nil
	}

	b, err := json.Marshal(s)
	if err != nil {
		return sql.NullString{}, fmt.Errorf("encode rule snapshot: %w", err)
	}

	return sql.NullString{String: string(b), Valid: true}, nil
}

func decodeSnapshot(s string) (*Snapshot, error) {
	var out Snapshot

	err := json.Unmarshal([]byte(s), &out)
	if err != nil {
		return nil, fmt.Errorf("decode rule snapshot: %w", err)
	}

	return &out, nil
}

func nullableID(id int64) any {
	if id == 0 {
		return nil
	}

	return id
}

// record writes a history entry.
func (w *writer) record(h HistoryEntry) error {
	before, err := encodeSnapshot(h.Before)
	if err != nil {
		return err
	}

	after, err := encodeSnapshot(h.After)
	if err != nil {
		return err
	}

	var id int64

	err = w.tx.QueryRowContext(w.ctx, `
INSERT INTO rule_history(at_ns, rule_id, action, source, actor, modified_by,
                         before, after, undoes)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING id`,
		w.s.now().UnixNano(), h.RuleID, h.Action, h.Source, h.Actor, h.ModifiedBy,
		before, after, nullableID(h.Undoes)).Scan(&id)
	if err != nil {
		return fmt.Errorf("record rule change: %w", err)
	}

	if h.Undoes != 0 {
		_, err = w.tx.ExecContext(w.ctx,
			`UPDATE rule_history SET undone_by = ? WHERE id = ?`, id, h.Undoes)
		if err != nil {
			return fmt.Errorf("mark rule change undone: %w", err)
		}
	}

	return nil
}

// HistoryFilter narrows History.
type HistoryFilter struct {
	// RuleID limits the history to one rule.
	RuleID string
	// Before limits it to entries older than this ID, for paging.
	Before int64
	// Limit is the most entries returned; 0 means 100.
	Limit int
}

// History returns changes to rules and approvals, newest first.
func (s *Store) History(ctx context.Context, f HistoryFilter) ([]HistoryEntry, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}

	return queryHistory(ctx, s.db, `
WHERE (? = '' OR rule_id = ?) AND (? = 0 OR id < ?)
ORDER BY id DESC LIMIT ?`,
		f.RuleID, f.RuleID, f.Before, f.Before, limit)
}

const historyColumns = `id, at_ns, rule_id, action, source, actor, modified_by,
before, after, coalesce(undoes, 0), coalesce(undone_by, 0)`

func queryHistory(ctx context.Context, q querier, rest string, args ...any) ([]HistoryEntry, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT `+historyColumns+` FROM rule_history `+rest, args...)
	if err != nil {
		return nil, fmt.Errorf("read rule history: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []HistoryEntry

	for rows.Next() {
		h, err := scanHistory(rows)
		if err != nil {
			return nil, err
		}

		out = append(out, h)
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("read rule history: %w", err)
	}

	return out, nil
}

func scanHistory(rs rowScanner) (HistoryEntry, error) {
	var (
		h             HistoryEntry
		at            int64
		before, after sql.NullString
	)

	err := rs.Scan(&h.ID, &at, &h.RuleID, &h.Action, &h.Source, &h.Actor,
		&h.ModifiedBy, &before, &after, &h.Undoes, &h.UndoneBy)
	if err != nil {
		return HistoryEntry{}, fmt.Errorf("read rule history: %w", err)
	}

	h.At = time.Unix(0, at).UTC()

	if before.Valid {
		h.Before, err = decodeSnapshot(before.String)
		if err != nil {
			return HistoryEntry{}, err
		}
	}

	if after.Valid {
		h.After, err = decodeSnapshot(after.String)
		if err != nil {
			return HistoryEntry{}, err
		}
	}

	return h, nil
}

// Undo undoes a change from the history: the rule goes back to what it
// was before the change, as a new local change that replicates like any
// other and is itself recorded, and can be undone in turn. A change can
// only be undone while the rule is still as the change left it.
func (s *Store) Undo(ctx context.Context, actor Actor, historyID int64) (HistoryEntry, error) {
	var out HistoryEntry

	err := s.write(ctx, func(w *writer) error {
		hs, err := queryHistory(ctx, w.tx, `WHERE id = ?`, historyID)
		if err != nil {
			return err
		}

		if len(hs) == 0 {
			return fmt.Errorf("%w: no change %d in the history", ErrNotFound, historyID)
		}

		h := hs[0]

		if h.UndoneBy != 0 {
			return fmt.Errorf("%w (by change %d)", ErrAlreadyUndone, h.UndoneBy)
		}

		// A person's rule is not handed back to the agents: that would
		// be the edit an agent may not make, done the long way round.
		if protection(h) {
			return ErrUnprotect
		}

		cur, ok, err := getRow(ctx, w.tx, h.RuleID)
		if err != nil {
			return err
		}

		owner := s.OwnerOf(actor)

		if ok {
			err = guard(cur, owner)
			if err != nil {
				return err
			}
		}

		var curSnap *Snapshot
		if ok {
			curSnap = snapshotOf(&cur)
		}

		if !sameSnapshot(curSnap, h.After) {
			return ErrUndoStale
		}

		var next Row

		switch {
		case h.Before == nil:
			// Undoing an add deletes the rule.
			if !ok || cur.Deleted {
				return ErrUndoStale
			}

			next = cur
			next.Deleted = true
		case ok:
			// The row, or its tombstone, is still there: the new
			// version succeeds it.
			next = cur
			next.Deleted = false
			next.Kind = h.Before.Kind
			next.Scope = h.Before.Scope()
			next.Position = h.Before.Position
			next.Pattern = h.Before.Pattern
		default:
			// The tombstone has been released: the rule comes back
			// under its old ID with a fresh version.
			next = Row{
				ID:       h.RuleID,
				Kind:     h.Before.Kind,
				Scope:    h.Before.Scope(),
				Position: h.Before.Position,
				Pattern:  h.Before.Pattern,
				Created:  s.now().UTC(),
			}
		}

		next.Owner = owner

		if !next.Deleted {
			next.Position, err = restoredPosition(ctx, w.tx, next)
			if err != nil {
				return err
			}
		}

		var old *Row
		if ok {
			old = &cur
		}

		err = w.localChange(old, &next, actor, h.ID)
		if err != nil {
			return err
		}

		hs, err = queryHistory(ctx, w.tx, `WHERE undoes = ? ORDER BY id DESC LIMIT 1`, h.ID)
		if err != nil {
			return err
		}

		if len(hs) == 1 {
			out = hs[0]
		}

		return nil
	})

	return out, err
}

// restoredPosition is the position a rule an undo brings back to a scope
// takes: the one it had there, unless another rule has taken it since, as
// a rule added to a project after one was promoted out of it can. The
// rule then goes to the end of the scope rather than tie with that one.
func restoredPosition(ctx context.Context, tx *sql.Tx, r Row) (int64, error) {
	var taken bool

	err := tx.QueryRowContext(ctx, `
SELECT EXISTS (SELECT 1 FROM rule
               WHERE id != ? AND deleted = 0 AND kind = ? AND tier = ?
               AND folder_id IS ? AND project IS ? AND position = ?)`,
		r.ID, r.Kind, r.Scope.Tier, nullable(r.Scope.FolderID), nullable(r.Scope.Project),
		r.Position).Scan(&taken)
	if err != nil {
		return 0, fmt.Errorf("check rule position: %w", err)
	}

	if !taken {
		return r.Position, nil
	}

	return nextPosition(ctx, tx, r.Kind, r.Scope)
}
