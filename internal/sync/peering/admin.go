package peering

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/identity"
)

// ErrNotApproved is returned when admin is granted to a peer this machine
// has not approved.
var ErrNotApproved = errors.New("peer is not approved")

// GrantAdmin lets an approved peer administer this machine over the peer
// connection. Granting is only ever done on the machine itself: callers
// must never reach it on a peer's behalf.
func (s *Store) GrantAdmin(ctx context.Context, id string, now time.Time) error {
	return inTx(ctx, s.db, func(tx *sql.Tx) error {
		var approved bool

		err := tx.QueryRowContext(ctx,
			`SELECT approved FROM peer WHERE id = ?`, id).Scan(&approved)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: %s", ErrUnknownPeer, id)
		}

		if err != nil {
			return fmt.Errorf("read peer: %w", err)
		}

		if !approved {
			return fmt.Errorf("%w: %s", ErrNotApproved, identity.Format(id))
		}

		_, err = tx.ExecContext(ctx, `
INSERT INTO admin_grant(peer_id, granted_at) VALUES (?, ?)
ON CONFLICT (peer_id) DO NOTHING`, id, now.UnixNano())
		if err != nil {
			return fmt.Errorf("grant admin: %w", err)
		}

		return nil
	})
}

// RevokeAdmin withdraws a peer's admin grant. It reports whether there
// was one.
func (s *Store) RevokeAdmin(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM admin_grant WHERE peer_id = ?`, id)
	if err != nil {
		return false, fmt.Errorf("revoke admin: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("revoke admin: %w", err)
	}

	return n > 0, nil
}

// IsAdmin reports whether the peer is approved and granted admin. It is
// checked on every remote admin call.
func (s *Store) IsAdmin(ctx context.Context, id string) (bool, error) {
	var ok bool

	err := s.db.QueryRowContext(ctx, `
SELECT p.approved FROM admin_grant g JOIN peer p ON p.id = g.peer_id
WHERE g.peer_id = ?`, id).Scan(&ok)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("check admin grant: %w", err)
	}

	return ok, nil
}

func (s *Store) admins(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT peer_id FROM admin_grant`)
	if err != nil {
		return nil, fmt.Errorf("list admin grants: %w", err)
	}

	defer func() { _ = rows.Close() }()

	set := make(map[string]bool)

	for rows.Next() {
		var id string

		err := rows.Scan(&id)
		if err != nil {
			return nil, fmt.Errorf("list admin grants: %w", err)
		}

		set[id] = true
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("list admin grants: %w", err)
	}

	return set, nil
}

// GrantAdmin lets an approved peer administer this machine. It must only
// be reached from this machine's own local API, never on a peer's behalf.
func (s *Service) GrantAdmin(ctx context.Context, id string) error {
	id, err := identity.ParseID(id)
	if err != nil {
		return err //nolint:wrapcheck // already descriptive
	}

	err = s.store.GrantAdmin(ctx, id, time.Now())
	if err != nil {
		return err
	}

	s.logger.InfoContext(ctx, "admin granted", "peer", id)

	return nil
}

// RevokeAdmin withdraws a peer's admin grant, and tells the OnAdminRevoked
// hooks, so that calls the peer has in flight end.
func (s *Service) RevokeAdmin(ctx context.Context, id string) error {
	id, err := identity.ParseID(id)
	if err != nil {
		return err //nolint:wrapcheck // already descriptive
	}

	had, err := s.store.RevokeAdmin(ctx, id)
	if err != nil {
		return err
	}

	if had {
		s.logger.InfoContext(ctx, "admin revoked", "peer", id)
	}

	// Even without a grant: a call that passed its check just before
	// another revoke committed must still end.
	s.hookMu.Lock()
	hooks := append([]func(string){}, s.revokeHooks...)
	s.hookMu.Unlock()

	for _, fn := range hooks {
		fn(id)
	}

	return nil
}

// OnAdminRevoked registers a function that is called after a peer's admin
// grant has been revoked. Forgetting a peer drops its grant too, which
// OnForget reports.
func (s *Service) OnAdminRevoked(fn func(id string)) {
	s.hookMu.Lock()
	defer s.hookMu.Unlock()

	s.revokeHooks = append(s.revokeHooks, fn)
}
