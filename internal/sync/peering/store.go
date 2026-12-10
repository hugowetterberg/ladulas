package peering

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// ErrUnknownPeer is returned for a peer ID the store has no row for.
var ErrUnknownPeer = errors.New("unknown peer")

// ErrTooManyPending is returned when a new pairing request would take the
// number of pending requests over the cap.
var ErrTooManyPending = errors.New("too many pending pairing requests")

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

// Address sources, in order of preference when dialing.
const (
	SourceAdded     = "added"
	SourceAnnounced = "announced"
	SourceObserved  = "observed"
	SourceHint      = "hint"
)

var sourceRank = map[string]int{
	SourceAdded:     0,
	SourceAnnounced: 1,
	SourceObserved:  2,
	SourceHint:      3,
}

// Address is a place a peer can be reached.
type Address struct {
	Addr   string
	Source string
}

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
	// Addresses in the order they are tried: the last that worked
	// first, then by source.
	Addresses []Address
	// Admin: this machine accepts remote admin calls from the peer.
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

// DialOrder lists the addresses in the order they are tried.
func (p Peer) DialOrder() []string {
	addrs := make([]string, 0, len(p.Addresses))

	if p.LastAddress != "" {
		addrs = append(addrs, p.LastAddress)
	}

	for _, a := range p.Addresses {
		if a.Addr != p.LastAddress {
			addrs = append(addrs, a.Addr)
		}
	}

	return addrs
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
	protocol_max, protocol_version`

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
		&p.Protocols.Min, &p.Protocols.Max, &p.ProtocolVersion)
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

	addrs, err := s.addresses(ctx, id)
	if err != nil {
		return Peer{}, err
	}

	p.Addresses = addrs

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
		peers[i].Addresses, err = s.addresses(ctx, peers[i].ID)
		if err != nil {
			return nil, err
		}

		peers[i].Admin = admins[peers[i].ID] && peers[i].Approved
	}

	return peers, nil
}

func (s *Store) addresses(ctx context.Context, id string) ([]Address, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT address, source FROM peer_address WHERE peer_id = ?`, id)
	if err != nil {
		return nil, fmt.Errorf("read peer addresses: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var addrs []Address

	for rows.Next() {
		var a Address

		err := rows.Scan(&a.Addr, &a.Source)
		if err != nil {
			return nil, fmt.Errorf("read peer address: %w", err)
		}

		addrs = append(addrs, a)
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("read peer addresses: %w", err)
	}

	slices.SortStableFunc(addrs, func(a, b Address) int {
		if r := sourceRank[a.Source] - sourceRank[b.Source]; r != 0 {
			return r
		}

		if a.Addr < b.Addr {
			return -1
		}

		if a.Addr > b.Addr {
			return 1
		}

		return 0
	})

	return addrs, nil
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

// addAddresses stores addresses with a source. An address already known
// from a more trusted source keeps that source.
func addAddresses(ctx context.Context, tx *sql.Tx, id, source string, addrs []string) error {
	for _, a := range addrs {
		_, err := tx.ExecContext(ctx, `
INSERT INTO peer_address(peer_id, address, source) VALUES (?, ?, ?)
ON CONFLICT (peer_id, address) DO UPDATE SET source = excluded.source
WHERE (CASE peer_address.source
         WHEN 'added' THEN 0 WHEN 'announced' THEN 1
         WHEN 'observed' THEN 2 ELSE 3 END)
    > (CASE excluded.source
         WHEN 'added' THEN 0 WHEN 'announced' THEN 1
         WHEN 'observed' THEN 2 ELSE 3 END)`,
			id, a, source)
		if err != nil {
			return fmt.Errorf("store peer address: %w", err)
		}
	}

	return nil
}

// Approve stores the peer as approved on this machine, creating it if
// necessary, with addresses the user added.
func (s *Store) Approve(ctx context.Context, id string, addrs []string, now time.Time) error {
	defer s.written()

	return inTx(ctx, s.db, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
INSERT INTO peer(id, approved, requested_at, approved_at) VALUES (?, 1, ?, ?)
ON CONFLICT (id) DO UPDATE SET
       approved = 1,
       approved_at = coalesce(peer.approved_at, excluded.approved_at)`,
			id, now.UnixNano(), now.UnixNano())
		if err != nil {
			return fmt.Errorf("approve peer: %w", err)
		}

		return addAddresses(ctx, tx, id, SourceAdded, addrs)
	})
}

// Accept approves a pending request. It fails with ErrUnknownPeer if
// there is no such peer.
func (s *Store) Accept(ctx context.Context, id string, now time.Time) error {
	defer s.written()

	res, err := s.db.ExecContext(ctx, `
UPDATE peer SET approved = 1, approved_at = coalesce(approved_at, ?)
WHERE id = ?`, now.UnixNano(), id)
	if err != nil {
		return fmt.Errorf("accept peer: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("accept peer: %w", err)
	}

	if n == 0 {
		return fmt.Errorf("%w: %s", ErrUnknownPeer, id)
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

// PairingRequest is a pairing request as received from a peer.
type PairingRequest struct {
	ID        string
	Name      string
	Protocols ProtocolRange
	// Hints are addresses the requester says it listens on.
	Hints []string
	// Observed is the requester's source address with its listener port.
	Observed string
}

// RecordRequest stores a pairing request. A request from a peer that
// this machine already approved marks the peer as having approved this
// machine, and reports approved. A request from a peer not known yet is
// refused with ErrTooManyPending when maxPending requests already wait;
// pending requests older than expiry are dropped first.
func (s *Store) RecordRequest(
	ctx context.Context, req PairingRequest, maxPending int,
	expiry time.Duration, now time.Time,
) (approved bool, err error) {
	defer s.written()

	err = inTx(ctx, s.db, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`DELETE FROM peer WHERE approved = 0 AND requested_at < ?`,
			now.Add(-expiry).UnixNano())
		if err != nil {
			return fmt.Errorf("expire pairing requests: %w", err)
		}

		var exists bool

		err = tx.QueryRowContext(ctx,
			`SELECT approved FROM peer WHERE id = ?`, req.ID).Scan(&approved)

		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return fmt.Errorf("read peer: %w", err)
		default:
			exists = true
		}

		if !exists {
			var pending int

			err = tx.QueryRowContext(ctx,
				`SELECT count(*) FROM peer WHERE approved = 0`).Scan(&pending)
			if err != nil {
				return fmt.Errorf("count pairing requests: %w", err)
			}

			if pending >= maxPending {
				return ErrTooManyPending
			}

			_, err = tx.ExecContext(ctx, `
INSERT INTO peer(id, name, approved, requested_at, last_seen,
                 protocol_min, protocol_max)
VALUES (?, ?, 0, ?, ?, ?, ?)`,
				req.ID, req.Name, now.UnixNano(), now.UnixNano(),
				req.Protocols.Min, req.Protocols.Max)
			if err != nil {
				return fmt.Errorf("record pairing request: %w", err)
			}
		} else {
			_, err = tx.ExecContext(ctx, `
UPDATE peer SET name = ?, protocol_min = ?, protocol_max = ?, last_seen = ?,
       approved_by_peer = approved_by_peer OR approved,
       requested_at = CASE WHEN approved THEN requested_at ELSE ? END
WHERE id = ?`,
				req.Name, req.Protocols.Min, req.Protocols.Max,
				now.UnixNano(), now.UnixNano(), req.ID)
			if err != nil {
				return fmt.Errorf("record pairing request: %w", err)
			}
		}

		err = addAddresses(ctx, tx, req.ID, SourceHint, req.Hints)
		if err != nil {
			return err
		}

		if req.Observed != "" {
			err = addAddresses(ctx, tx, req.ID, SourceObserved, []string{req.Observed})
			if err != nil {
				return err
			}
		}

		return nil
	})

	return approved, err
}

// Contact is what one side learned from a successful Hello.
type Contact struct {
	Name      string
	Protocols ProtocolRange
	Version   uint32
	// Announced replaces the addresses the peer announced before.
	Announced []string
	// Observed, if set, replaces the observed address.
	Observed string
	// Dialed is the address this machine dialed to reach the peer, if it
	// made the call.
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

		_, err = tx.ExecContext(ctx, `
DELETE FROM peer_address
WHERE peer_id = ? AND source = 'announced'`, id)
		if err != nil {
			return fmt.Errorf("replace peer addresses: %w", err)
		}

		err = addAddresses(ctx, tx, id, SourceAnnounced, c.Announced)
		if err != nil {
			return err
		}

		if c.Observed != "" {
			_, err = tx.ExecContext(ctx, `
DELETE FROM peer_address
WHERE peer_id = ? AND source = 'observed'`, id)
			if err != nil {
				return fmt.Errorf("replace peer addresses: %w", err)
			}

			err = addAddresses(ctx, tx, id, SourceObserved, []string{c.Observed})
			if err != nil {
				return err
			}
		}

		return nil
	})
}

// RecordFailure stores why reaching the peer failed. refused means the
// peer answered with its pinned certificate but does not, or no longer,
// approve this machine.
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

// RecordPairingResponse stores what a peer answered to a pairing request
// this machine sent it.
func (s *Store) RecordPairingResponse(
	ctx context.Context, id, name string, protocols ProtocolRange,
	approvedByPeer bool, dialed string, now time.Time,
) error {
	defer s.written()

	_, err := s.db.ExecContext(ctx, `
UPDATE peer SET name = ?, protocol_min = ?, protocol_max = ?,
       approved_by_peer = ?, last_seen = ?, last_address = ?, last_error = ''
WHERE id = ?`,
		name, protocols.Min, protocols.Max, approvedByPeer, now.UnixNano(),
		dialed, id)
	if err != nil {
		return fmt.Errorf("record pairing response: %w", err)
	}

	return nil
}
