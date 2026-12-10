package peering

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"
)

// ErrUnknownPeer is returned for a peer ID the store has no row for.
var ErrUnknownPeer = errors.New("unknown peer")

// State is where a peer is in mutual approval.
type State string

const (
	// StatePending is a pairing request waiting for approval here.
	StatePending State = "pending"
	// StateRequested is a peer approved here that has not approved this
	// machine, as far as this machine knows.
	StateRequested State = "requested"
	// StatePaired is a peer both machines approved.
	StatePaired State = "paired"
)

// Peer is a stored peer.
type Peer struct {
	ID              string
	Name            string
	Approved        bool
	ApprovedByPeer  bool
	RequestedAt     time.Time
	ApprovedAt      time.Time
	LastSeen        time.Time
	LastAddress     string
	LastError       string
	Protocols       ProtocolRange
	ProtocolVersion uint32
	// Trusted is a trusted machine as Ladulås recorded it at pairing; an
	// agent machine otherwise (decision BF).
	Trusted bool
	// Admin: this machine accepts remote admin calls from the peer, which
	// follows from its tier (trust.Administers).
	Admin bool
}

// State derives the peer's approval state.
func (p Peer) State() State {
	switch {
	case !p.Approved:
		return StatePending
	case !p.ApprovedByPeer:
		return StateRequested
	default:
		return StatePaired
	}
}

// NeedsUpgrade reports whether the peer announced a protocol range that
// does not overlap ours.
func (p Peer) NeedsUpgrade(ours ProtocolRange) bool {
	return p.Protocols.Known() && Negotiate(ours, p.Protocols) == 0
}

// DialOrder lists the addresses in the order they are tried: one, the route
// through ladulasd, which picks the path itself.
func (p Peer) DialOrder() []string {
	return []string{RouteAddress}
}

// Store keeps peers in the state database.
type Store struct {
	db *sql.DB

	mu sync.Mutex
	// changed is closed at the next write; nil until someone waits.
	changed chan struct{}
}

// NewStore creates a store on db, which must be migrated.
func NewStore(db *sql.DB) *Store {
	return &Store{db: db}
}

// Changed returns a channel that is closed at the next write to a peer:
// approving, accepting or forgetting one, a pairing request or response,
// or a contact. Whoever reports the peers' state waits on it instead of
// polling.
func (s *Store) Changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.changed == nil {
		s.changed = make(chan struct{})
	}

	return s.changed
}

// written wakes everyone waiting on Changed.
func (s *Store) written() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
}

const peerColumns = `id, name, approved, approved_by_peer, requested_at,
	approved_at, last_seen, last_address, last_error, protocol_min,
	protocol_max, protocol_version, trusted`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanPeer(row rowScanner) (Peer, error) {
	var (
		p                    Peer
		requested            int64
		approvedAt, lastSeen sql.NullInt64
	)

	err := row.Scan(&p.ID, &p.Name, &p.Approved, &p.ApprovedByPeer,
		&requested, &approvedAt, &lastSeen, &p.LastAddress, &p.LastError,
		&p.Protocols.Min, &p.Protocols.Max, &p.ProtocolVersion, &p.Trusted)
	if err != nil {
		return Peer{}, err //nolint:wrapcheck // callers wrap
	}

	p.RequestedAt = time.Unix(0, requested)

	if approvedAt.Valid {
		p.ApprovedAt = time.Unix(0, approvedAt.Int64)
	}

	if lastSeen.Valid {
		p.LastSeen = time.Unix(0, lastSeen.Int64)
	}

	return p, nil
}

// Get returns one peer, or ErrUnknownPeer.
func (s *Store) Get(ctx context.Context, id string) (Peer, error) {
	p, err := scanPeer(s.db.QueryRowContext(ctx,
		`SELECT `+peerColumns+` FROM peer WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Peer{}, fmt.Errorf("%w: %s", ErrUnknownPeer, id)
	}

	if err != nil {
		return Peer{}, fmt.Errorf("read peer: %w", err)
	}

	p.Admin, err = s.IsAdmin(ctx, id)
	if err != nil {
		return Peer{}, err
	}

	return p, nil
}

// List returns every peer, pending requests included, ordered by name.
func (s *Store) List(ctx context.Context) ([]Peer, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+peerColumns+` FROM peer ORDER BY name, id`)
	if err != nil {
		return nil, fmt.Errorf("list peers: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var peers []Peer

	for rows.Next() {
		p, err := scanPeer(rows)
		if err != nil {
			return nil, fmt.Errorf("read peer: %w", err)
		}

		peers = append(peers, p)
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("list peers: %w", err)
	}

	admins, err := s.admins(ctx)
	if err != nil {
		return nil, err
	}

	for i := range peers {
		peers[i].Admin = admins[peers[i].ID] && peers[i].Approved
	}

	return peers, nil
}

// IsApproved reports whether this machine approved the peer. It is
// checked on every call from a peer, so that forgetting a peer takes
// effect on connections already open.
func (s *Store) IsApproved(ctx context.Context, id string) (bool, error) {
	var approved bool

	err := s.db.QueryRowContext(ctx,
		`SELECT approved FROM peer WHERE id = ?`, id).Scan(&approved)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("check peer approval: %w", err)
	}

	return approved, nil
}

func inTx(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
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

// Forget removes a peer and its addresses.
func (s *Store) Forget(ctx context.Context, id string) error {
	defer s.written()

	res, err := s.db.ExecContext(ctx, `DELETE FROM peer WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("forget peer: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("forget peer: %w", err)
	}

	if n == 0 {
		return fmt.Errorf("%w: %s", ErrUnknownPeer, id)
	}

	return nil
}

// Contact is what one side learned from a successful Hello.
type Contact struct {
	Name      string
	Protocols ProtocolRange
	Version   uint32
	// Dialed is the route the call went out on, when this machine made
	// it.
	Dialed string
}

// RecordContact records a successful Hello in either direction. A Hello
// is only exchanged between machines that approved each other, so it
// marks the peer as paired.
func (s *Store) RecordContact(ctx context.Context, id string, c Contact, now time.Time) error {
	defer s.written()

	return inTx(ctx, s.db, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
UPDATE peer SET name = ?, approved_by_peer = 1, last_seen = ?,
       last_error = '', protocol_min = ?, protocol_max = ?,
       protocol_version = ?,
       last_address = CASE WHEN ? <> '' THEN ? ELSE last_address END
WHERE id = ? AND approved = 1`,
			c.Name, now.UnixNano(), c.Protocols.Min, c.Protocols.Max,
			c.Version, c.Dialed, c.Dialed, id)
		if err != nil {
			return fmt.Errorf("record peer contact: %w", err)
		}

		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("record peer contact: %w", err)
		}

		if n == 0 {
			return fmt.Errorf("%w: %s", ErrUnknownPeer, id)
		}

		return nil
	})
}

// RecordFailure stores why reaching the peer failed. refused means the
// peer answered and runs no sync, which unpairs it for sync's purposes
// until it says Hello.
func (s *Store) RecordFailure(ctx context.Context, id string, msg string, refused bool) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE peer SET last_error = ?,
       approved_by_peer = CASE WHEN ? THEN 0 ELSE approved_by_peer END
WHERE id = ?`, msg, refused, id)
	if err != nil {
		return fmt.Errorf("record peer failure: %w", err)
	}

	return nil
}

// Reconcile makes the rows say what ladulasd says: every listed machine is
// approved both ways as far as this side's decision goes (Ladulås paired it),
// with its name, tier and admin grant as listed; a row for a machine no longer
// listed is removed, with everything that hangs off it. It returns the IDs it
// removed.
//
// approved_by_peer is left to Hello, which is how a paired machine that runs
// no sync — a phone, until it syncs — stays out of the engines' way.
func (s *Store) Reconcile(ctx context.Context, listed []Machine, now time.Time) ([]string, error) {
	var removed []string

	err := inTx(ctx, s.db, func(tx *sql.Tx) error {
		keep := make(map[string]bool, len(listed))

		for _, m := range listed {
			keep[m.ID] = true

			_, err := tx.ExecContext(ctx, `
INSERT INTO peer(id, name, approved, requested_at, approved_at, trusted)
VALUES (?, ?, 1, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
       name = CASE WHEN excluded.name <> '' THEN excluded.name ELSE peer.name END,
       approved = 1,
       approved_at = coalesce(peer.approved_at, excluded.approved_at),
       trusted = excluded.trusted`,
				m.ID, m.Name, now.UnixNano(), now.UnixNano(), m.Trusted)
			if err != nil {
				return fmt.Errorf("record paired machine: %w", err)
			}

			if m.Administers {
				_, err = tx.ExecContext(ctx, `
INSERT INTO admin_grant(peer_id, granted_at) VALUES (?, ?)
ON CONFLICT (peer_id) DO NOTHING`, m.ID, now.UnixNano())
			} else {
				_, err = tx.ExecContext(ctx, `DELETE FROM admin_grant WHERE peer_id = ?`, m.ID)
			}

			if err != nil {
				return fmt.Errorf("record admin grant: %w", err)
			}
		}

		rows, err := tx.QueryContext(ctx, `SELECT id FROM peer`)
		if err != nil {
			return fmt.Errorf("list peers: %w", err)
		}

		var gone []string

		for rows.Next() {
			var id string

			err := rows.Scan(&id)
			if err != nil {
				_ = rows.Close()

				return fmt.Errorf("read peer: %w", err)
			}

			if !keep[id] {
				gone = append(gone, id)
			}
		}

		err = rows.Close()
		if err != nil {
			return fmt.Errorf("list peers: %w", err)
		}

		for _, id := range gone {
			_, err := tx.ExecContext(ctx, `DELETE FROM peer WHERE id = ?`, id)
			if err != nil {
				return fmt.Errorf("forget peer: %w", err)
			}
		}

		removed = gone

		return nil
	})
	if err != nil {
		return nil, err
	}

	s.written()

	return removed, nil
}
