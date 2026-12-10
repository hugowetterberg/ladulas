package githold

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"connectrpc.com/connect"

	peerv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/peer/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/gen/peer/v1/peerv1connect"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
)

// The agent machine's side of a hold (decision BJ): a trusted machine that
// held one of this machine's updates to git configuration says what became
// of it, and a declined one is remembered, so that this machine's copy and
// the trusted one are visibly different rather than silently so.

// Members reports whether a machine takes part in a project here; it is
// filesync.Engine.Shares.
type Members interface {
	Shares(ctx context.Context, peer, folderID, name string) (bool, error)
}

// Declined is an update of this machine's that a trusted machine declined.
type Declined struct {
	FolderID   string
	Project    string
	Path       string
	Peer       string
	PeerName   string
	Reason     string
	DeclinedAt time.Time
}

// ErrNotTrusted refuses a report from a machine that holds nothing: only a
// trusted machine holds an agent machine's updates.
var ErrNotTrusted = errors.New("only a trusted machine holds an update, and reports on one")

// Handler serves GitHoldService on sync's peer listener, behind
// peering.Service.HandleApproved.
func Handler(db *sql.DB, members Members, logger *slog.Logger) (string, http.Handler) {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	return peerv1connect.NewGitHoldServiceHandler(settledHandler{db: db, members: members, log: logger})
}

type settledHandler struct {
	db      *sql.DB
	members Members
	log     *slog.Logger
}

// maxReason bounds what a report's reason may take up here.
const maxReason = 512

// Settled implements peerv1connect.GitHoldServiceHandler. The trusted
// machine is the caller ladulasd identified, and its name this machine's
// record of it.
func (s settledHandler) Settled(
	ctx context.Context, req *peerv1.SettledRequest,
) (*peerv1.SettledResponse, error) {
	caller, ok := peering.CallerFromContext(ctx)
	if !ok {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("no caller"))
	}

	if !caller.Trusted {
		return nil, connect.NewError(connect.CodePermissionDenied, ErrNotTrusted)
	}

	if pathsafe.CheckPath(req.GetPath()) != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			errors.New("the path is not one a tree may hold"))
	}

	shares, err := s.members.Shares(ctx, caller.ID, req.GetFolderId(), req.GetProject())
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	if !shares {
		return nil, connect.NewError(connect.CodePermissionDenied,
			errors.New("the caller does not take part in that project here"))
	}

	if !req.GetDeclined() {
		_, err := s.db.ExecContext(ctx, `
DELETE FROM git_hold_declined WHERE folder_id = ? AND project = ? AND path = ? AND peer = ?`,
			req.GetFolderId(), req.GetProject(), req.GetPath(), caller.ID)
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("clear a decline: %w", err))
		}

		return &peerv1.SettledResponse{}, nil
	}

	reason := req.GetReason()
	if len(reason) > maxReason {
		reason = reason[:maxReason]
	}

	_, err = s.db.ExecContext(ctx, `
INSERT INTO git_hold_declined(folder_id, project, path, peer, peer_name, reason, declined_ns)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(folder_id, project, path, peer) DO UPDATE SET
       peer_name = excluded.peer_name, reason = excluded.reason,
       declined_ns = excluded.declined_ns`,
		req.GetFolderId(), req.GetProject(), req.GetPath(), caller.ID, caller.Name,
		reason, time.Now().UnixNano())
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("record a decline: %w", err))
	}

	s.log.Warn("a trusted machine declined this machine's update to git configuration",
		"peer", caller.Name, "project", req.GetProject(), "path", req.GetPath())

	return &peerv1.SettledResponse{}, nil
}

// ListDeclined returns this machine's updates that trusted machines
// declined, newest first.
func ListDeclined(ctx context.Context, db *sql.DB) ([]Declined, error) {
	rows, err := db.QueryContext(ctx, `
SELECT folder_id, project, path, peer, peer_name, reason, declined_ns
FROM git_hold_declined ORDER BY declined_ns DESC`)
	if err != nil {
		return nil, fmt.Errorf("list declined updates: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []Declined

	for rows.Next() {
		var (
			d  Declined
			ns int64
		)

		err := rows.Scan(&d.FolderID, &d.Project, &d.Path, &d.Peer, &d.PeerName, &d.Reason, &ns)
		if err != nil {
			return nil, fmt.Errorf("list declined updates: %w", err)
		}

		d.DeclinedAt = time.Unix(0, ns)
		out = append(out, d)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list declined updates: %w", err)
	}

	return out, nil
}
