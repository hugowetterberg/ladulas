package rules

import (
	"context"
	"fmt"
)

// RowsAfter returns up to limit rows, tombstones included, whose sequence
// number is after the given one, in sequence order. upTo is how far the
// rows cover: the last row's sequence number when there are more, and the
// current sequence number otherwise, so that a peer that has merged them
// can resume after upTo.
func (s *Store) RowsAfter(ctx context.Context, after int64, limit int) (rows []Row, upTo int64, more bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, false, fmt.Errorf("begin: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	// Read in one transaction with the rows: a row committed after the
	// query is after upTo too.
	err = tx.QueryRowContext(ctx, `SELECT seq FROM index_seq WHERE id = 1`).Scan(&upTo)
	if err != nil {
		return nil, 0, false, fmt.Errorf("read sequence: %w", err)
	}

	rows, err = queryRows(ctx, tx, `WHERE seq > ? ORDER BY seq LIMIT ?`, after, limit+1)
	if err != nil {
		return nil, 0, false, err
	}

	if len(rows) > limit {
		rows = rows[:limit]
		upTo = rows[limit-1].Seq
		more = true
	}

	return rows, upTo, more, nil
}

// MaxSeq is the highest sequence number of any rule row.
func (s *Store) MaxSeq(ctx context.Context) (int64, error) {
	var seq int64

	err := s.db.QueryRowContext(ctx, `SELECT coalesce(max(seq), 0) FROM rule`).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("read rule sequence: %w", err)
	}

	return seq, nil
}

// MergeResult counts what a merge did.
type MergeResult struct {
	// Applied rows changed what a rule says here.
	Applied int
	// Merged rows changed only the version of a rule here.
	Merged int
	// Skipped rows were equal to or older than what is here, or invalid.
	Skipped int
	// Refused rows were an agent's change to a person's ignore rule.
	Refused int
}

// Merge merges rows a peer sent. A row newer than the local one replaces
// it. Of two concurrent versions, an edit beats a delete, then the newer
// edit wins, then the higher ID of the peers that made them; the winner
// takes the merged version, which every peer computes the same way.
// Changes to what a rule says are recorded in the history as coming from
// the peer.
//
// trusted is the peer's tier as this machine recorded it at pairing, and
// decides what its rows' owners are worth (decision BM): a row from an
// agent machine is the agent's whatever it says, and so is one from a
// trusted machine that names no owner this binary knows. An agent's row
// does not change a person's ignore rule: one that says something else is
// refused and left out, and one that says the same only merges its
// version. A trusted machine's word that an ignore rule is a person's wins
// over this machine's copy that is an agent's, whatever the versions say,
// since an agent's copy of a person's rule only exists here when an agent
// machine passed it on before the trusted machine that made it did.
func (s *Store) Merge(ctx context.Context, from string, trusted bool, rows []Row) (MergeResult, error) {
	var res MergeResult

	err := s.write(ctx, func(w *writer) error {
		for _, r := range rows {
			if !trusted || !r.Owner.Valid() {
				r.Owner = OwnerAgent
			}

			err := w.merge(from, r, &res)
			if err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		return MergeResult{}, err
	}

	return res, nil
}

func (w *writer) merge(from string, r Row, res *MergeResult) error {
	err := validRemote(r)
	if err != nil {
		w.s.log.Warn("skipping a rule a peer sent", "peer", from, "rule", r.ID, "err", err)

		res.Skipped++

		return nil
	}

	local, ok, err := getRow(w.ctx, w.tx, r.ID)
	if err != nil {
		return err
	}

	var next Row

	switch {
	case !ok:
		next = r
	case local.guards() && r.Owner != OwnerPerson:
		if !r.sameRule(local) {
			w.s.log.Warn("refused an agent's change to a person's ignore rule",
				"peer", from, "rule", r.ID, "pattern", local.Pattern)

			res.Refused++

			return nil
		}

		// The same rule under a version the agent made: the version is
		// merged, and the rule stays the person's.
		if o := r.Version.Compare(local.Version); o == Equal || o == Older {
			res.Skipped++

			return nil
		}

		next = local
		next.Version = local.Version.Merge(r.Version)
	case r.Owner == OwnerPerson && r.Kind == Ignore && local.Owner != OwnerPerson &&
		r.Version.Compare(local.Version) != Newer:
		// A person's ignore rule that reached this machine as an agent's
		// first, through an agent machine: the person's word wins.
		next = r
		next.Version = local.Version.Merge(r.Version)
	default:
		switch r.Version.Compare(local.Version) {
		case Equal, Older:
			res.Skipped++

			return nil
		case Newer:
			next = r
		case Concurrent:
			if remoteWins(local, r) {
				next = r
			} else {
				next = local
			}

			next.Version = local.Version.Merge(r.Version)
		}
	}

	// Created is a local record of when the rule first arrived.
	if ok {
		next.Created = local.Created
	}

	next.Seq = 0

	var old *Row
	if ok {
		old = &local
	}

	err = w.put(old, &next)
	if err != nil {
		return err
	}

	if old != nil && old.sameContent(next) || old == nil && next.Deleted {
		res.Merged++

		return nil
	}

	res.Applied++

	err = w.record(HistoryEntry{
		RuleID:     next.ID,
		Action:     actionFor(old, &next),
		Source:     SourcePeer,
		Actor:      from,
		ModifiedBy: next.ModifiedBy,
		Before:     snapshotOf(old),
		After:      snapshotOf(&next),
	})

	return err
}

// remoteWins decides between two concurrent versions of a rule, the same
// way on every peer: an edit beats a delete, then the newer edit wins,
// then the higher ID of the peers that made them.
func remoteWins(local, remote Row) bool {
	if local.Deleted != remote.Deleted {
		return local.Deleted
	}

	if local.ModifiedNS != remote.ModifiedNS {
		return remote.ModifiedNS > local.ModifiedNS
	}

	return remote.ModifiedBy > local.ModifiedBy
}

// validRemote checks what the schema would refuse. A pattern or kind this
// binary does not know is kept, so that a newer peer's rules pass through
// and converge; they are simply not applied here.
func validRemote(r Row) error {
	if r.ID == "" || len(r.ID) > 128 {
		return fmt.Errorf("bad rule ID %q", r.ID)
	}

	if r.Kind == "" {
		return fmt.Errorf("rule %s has no kind", r.ID)
	}

	err := r.Scope.validate()
	if err != nil {
		return err
	}

	if len(r.Version) == 0 {
		return fmt.Errorf("rule %s has no version", r.ID)
	}

	return nil
}

// ReleaseTombstones drops the tombstones of deleted rules up to the given
// sequence number: every peer has merged them.
func (s *Store) ReleaseTombstones(ctx context.Context, through int64) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM rule WHERE deleted = 1 AND seq <= ?`, through)
	if err != nil {
		return 0, fmt.Errorf("release rule tombstones: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("release rule tombstones: %w", err)
	}

	return n, nil
}
