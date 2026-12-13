// Package sharing shares a parent folder with another paired machine.
//
// An agent machine joins at once: this machine administers it (decision
// BF), so the join is a remote admin call to its FolderService, and lands
// in its audit log like any other. A trusted machine is invited instead,
// over the peer API's FolderInviteService, and whoever sits at it accepts,
// at the path suggested or another, or declines. An agent machine is never
// invited and invites nobody.
//
// The path suggested is the folder's path here, relative to this machine's
// home when it is under it ("~/Projects"), so that the other machine keeps
// it at the same place under its own home.
package sharing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1/localv1connect"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/internal/sync/remoteadmin"
	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1/peerv1connect"
)

// callTimeout bounds a call to another machine.
const callTimeout = 30 * time.Second

// Errors.
var (
	ErrNotTrusted    = errors.New("only a trusted machine invites, and only a trusted machine is invited")
	ErrNoInvite      = errors.New("no such invitation")
	ErrNotPaired     = errors.New("the machine is not paired with this one, or does not sync")
	ErrRemoteCaller  = errors.New("a folder is shared from the machine that has it, not through remote admin")
	ErrAlreadyShared = errors.New("the machine already has the folder")
)

// Invite is an invitation this machine received.
type Invite struct {
	FolderID      string
	From          string
	Label         string
	SuggestedPath string
	Seed          bool
	Mirror        bool
	Received      time.Time
}

// Service keeps invitations and makes the calls sharing needs.
type Service struct {
	db     *sql.DB
	peers  *peering.Service
	logger *slog.Logger

	mu sync.Mutex
	// changedCh is closed at the next change to the invitations, so that
	// the window and the tray look again.
	changedCh chan struct{}
}

// New creates the service on a migrated database.
func New(db *sql.DB, peers *peering.Service, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	return &Service{db: db, peers: peers, logger: logger, changedCh: make(chan struct{})}
}

// Changed returns a channel that is closed at the next change to the
// invitations, sent or received.
func (s *Service) Changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.changedCh
}

func (s *Service) changed() {
	s.mu.Lock()
	defer s.mu.Unlock()

	close(s.changedCh)
	s.changedCh = make(chan struct{})
}

// SuggestedPath is where another machine should keep a folder that is at
// dir here: "~/" and the rest when dir is under this machine's home, dir
// itself otherwise.
func SuggestedPath(dir string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return dir
	}

	rel, err := filepath.Rel(home, dir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return dir
	}

	return "~/" + filepath.ToSlash(rel)
}

// ExpandHome resolves a path that starts with "~/" against this machine's
// home. Any other path is returned as it is.
func ExpandHome(p string) (string, error) {
	rest, ok := strings.CutPrefix(p, "~/")
	if !ok {
		return p, nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find the home directory: %w", err)
	}

	return filepath.Join(home, filepath.FromSlash(rest)), nil
}

// Peer looks up a machine this one syncs with.
func (s *Service) Peer(ctx context.Context, id string) (peering.Peer, error) {
	p, err := s.peers.Store().Get(ctx, id)
	if errors.Is(err, peering.ErrUnknownPeer) {
		return peering.Peer{}, ErrNotPaired
	}

	if err != nil {
		return peering.Peer{}, err //nolint:wrapcheck // already descriptive
	}

	if p.State() != peering.StatePaired {
		return peering.Peer{}, ErrNotPaired
	}

	return p, nil
}

// JoinRemote has an agent machine join a folder, through remote admin.
func (s *Service) JoinRemote(ctx context.Context, p peering.Peer, req *localv1.JoinFolderRequest) (*localv1.Folder, error) {
	if p.ProtocolVersion < remoteadmin.MinProtocol {
		return nil, fmt.Errorf("%s needs an upgrade to be administered from here", p.Name)
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	hc := s.peers.StreamClient(p.ID)
	defer hc.CloseIdleConnections()

	// Safe to make with this machine's identity on behalf of the caller:
	// ShareFolder refuses a call that came through remote admin, so the
	// caller is on this machine's local socket, which only this user can
	// open and whose user already administers the agent machine as this
	// one. The agent machine authorizes the call against its own record
	// of this machine's tier, on its admin mount.
	client := localv1connect.NewFolderServiceClient(hc,
		peering.BaseURL(peering.RouteAddress)+remoteadmin.PathPrefix)

	res, err := client.JoinFolder(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("join on %s: %w", p.Name, err)
	}

	return res.GetFolder(), nil
}

func (s *Service) inviteClient(id string) (peerv1connect.FolderInviteServiceClient, *http.Client) {
	hc := s.peers.StreamClient(id)

	return peerv1connect.NewFolderInviteServiceClient(hc, peering.BaseURL(peering.RouteAddress)), hc
}

// SendInvite invites a trusted machine to a folder, and records that it
// was invited.
func (s *Service) SendInvite(ctx context.Context, p peering.Peer, req *peerv1.InviteRequest) error {
	if !p.Trusted || !s.peers.SelfTrusted() {
		return ErrNotTrusted
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	client, hc := s.inviteClient(p.ID)
	defer hc.CloseIdleConnections()

	// Made as this machine for the caller on its local socket (remote
	// admin callers are refused by ShareFolder); it offers the receiver a
	// folder of this machine's and touches nothing there until a person
	// accepts.
	_, err := client.Invite(ctx, req)
	if err != nil {
		return fmt.Errorf("invite %s: %w", p.Name, err)
	}

	_, err = s.db.ExecContext(ctx, `
INSERT INTO folder_invite_sent(folder_id, peer, sent_ns) VALUES (?, ?, ?)
ON CONFLICT(folder_id, peer) DO UPDATE SET sent_ns = excluded.sent_ns`,
		req.GetFolderId(), p.ID, time.Now().UnixNano())
	if err != nil {
		return fmt.Errorf("record invitation: %w", err)
	}

	s.changed()

	return nil
}

// WithdrawInvite takes back an invitation this machine sent. The record
// goes even when the machine cannot be reached; it then keeps the
// invitation until somebody declines it there.
func (s *Service) WithdrawInvite(ctx context.Context, folderID, peer string) error {
	err := s.forgetSent(ctx, folderID, peer)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	client, hc := s.inviteClient(peer)
	defer hc.CloseIdleConnections()

	// Made as this machine: it withdraws only an invitation this machine
	// sent; the receiver drops the one it holds from the caller.
	_, err = client.Withdraw(ctx, &peerv1.WithdrawRequest{FolderId: folderID})
	if err != nil {
		return fmt.Errorf("withdraw the invitation: %w", err)
	}

	return nil
}

func (s *Service) forgetSent(ctx context.Context, folderID, peer string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM folder_invite_sent WHERE folder_id = ? AND peer = ?`, folderID, peer)
	if err != nil {
		return fmt.Errorf("forget invitation: %w", err)
	}

	s.changed()

	return nil
}

// SentInvites returns when each machine was invited to a folder, by
// fingerprint.
func (s *Service) SentInvites(ctx context.Context, folderID string) (map[string]time.Time, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT peer, sent_ns FROM folder_invite_sent WHERE folder_id = ?`, folderID)
	if err != nil {
		return nil, fmt.Errorf("list sent invitations: %w", err)
	}

	defer func() { _ = rows.Close() }()

	out := make(map[string]time.Time)

	for rows.Next() {
		var (
			peer string
			ns   int64
		)

		err := rows.Scan(&peer, &ns)
		if err != nil {
			return nil, fmt.Errorf("read sent invitation: %w", err)
		}

		out[peer] = time.Unix(0, ns)
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("list sent invitations: %w", err)
	}

	return out, nil
}

// Joined forgets the invitation a machine was sent once it has the folder.
func (s *Service) Joined(ctx context.Context, folderID, peer string) error {
	return s.forgetSent(ctx, folderID, peer)
}

// Invites lists the invitations this machine received.
func (s *Service) Invites(ctx context.Context) ([]Invite, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT folder_id, from_peer, label, suggested_path, seed, mirror, received_ns
FROM folder_invite ORDER BY received_ns`)
	if err != nil {
		return nil, fmt.Errorf("list invitations: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []Invite

	for rows.Next() {
		var (
			in           Invite
			seed, mirror int64
			ns           int64
		)

		err := rows.Scan(&in.FolderID, &in.From, &in.Label, &in.SuggestedPath, &seed, &mirror, &ns)
		if err != nil {
			return nil, fmt.Errorf("read invitation: %w", err)
		}

		in.Seed, in.Mirror, in.Received = seed != 0, mirror != 0, time.Unix(0, ns)
		out = append(out, in)
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("list invitations: %w", err)
	}

	return out, nil
}

// TakeInvite removes an invitation and returns it, for accepting.
func (s *Service) TakeInvite(ctx context.Context, folderID, from string) (Invite, error) {
	invites, err := s.Invites(ctx)
	if err != nil {
		return Invite{}, err
	}

	for _, in := range invites {
		if in.FolderID == folderID && in.From == from {
			err := s.dropInvite(ctx, folderID, from)

			return in, err
		}
	}

	return Invite{}, ErrNoInvite
}

func (s *Service) dropInvite(ctx context.Context, folderID, from string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM folder_invite WHERE folder_id = ? AND from_peer = ?`, folderID, from)
	if err != nil {
		return fmt.Errorf("drop invitation: %w", err)
	}

	s.changed()

	return nil
}

// RestoreInvite puts an invitation back, after accepting it failed.
func (s *Service) RestoreInvite(ctx context.Context, in Invite) error {
	return s.storeInvite(ctx, in)
}

func (s *Service) storeInvite(ctx context.Context, in Invite) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO folder_invite(folder_id, from_peer, label, suggested_path, seed, mirror, received_ns)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(folder_id, from_peer) DO UPDATE SET
       label = excluded.label, suggested_path = excluded.suggested_path,
       seed = excluded.seed, mirror = excluded.mirror, received_ns = excluded.received_ns`,
		in.FolderID, in.From, in.Label, in.SuggestedPath, boolInt(in.Seed), boolInt(in.Mirror),
		in.Received.UnixNano())
	if err != nil {
		return fmt.Errorf("store invitation: %w", err)
	}

	s.changed()

	return nil
}

// Decline drops an invitation and tells the machine that sent it, if it
// can be reached. The invitation is gone here either way.
func (s *Service) Decline(ctx context.Context, folderID, from string) error {
	_, err := s.TakeInvite(ctx, folderID, from)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	client, hc := s.inviteClient(from)
	defer hc.CloseIdleConnections()

	// Made as this machine: it tells the inviter only that its own
	// invitation was declined, which clears that invitation's record
	// there and nothing else.
	_, err = client.Declined(ctx, &peerv1.DeclinedRequest{FolderId: folderID})
	if err != nil {
		s.logger.Info("could not tell the inviter that its invitation was declined",
			"folder_id", folderID, "peer", from, "err", err)
	}

	return nil
}

// --- The peer API ----------------------------------------------------

// Handler is the FolderInviteService of the peer API.
func (s *Service) Handler() (string, http.Handler) {
	return peerv1connect.NewFolderInviteServiceHandler(&inviteHandler{s: s})
}

type inviteHandler struct{ s *Service }

var _ peerv1connect.FolderInviteServiceHandler = (*inviteHandler)(nil)

func (h *inviteHandler) caller(ctx context.Context) (peering.Caller, error) {
	c, ok := peering.CallerFromContext(ctx)
	if !ok {
		return peering.Caller{}, connect.NewError(connect.CodeUnauthenticated, errors.New("no caller identity"))
	}

	return c, nil
}

// Invite implements peerv1connect.FolderInviteServiceHandler.
func (h *inviteHandler) Invite(ctx context.Context, req *peerv1.InviteRequest) (*peerv1.InviteResponse, error) {
	c, err := h.caller(ctx)
	if err != nil {
		return nil, err
	}

	// An agent machine invites nobody, and is invited by nobody: what it
	// syncs is the trusted machine's call, which joins it directly.
	if !c.Trusted || !h.s.peers.SelfTrusted() {
		return nil, connect.NewError(connect.CodePermissionDenied, ErrNotTrusted)
	}

	if req.GetFolderId() == "" || len(req.GetFolderId()) > 64 || len(req.GetLabel()) > 255 ||
		len(req.GetSuggestedPath()) > 4096 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("malformed invitation"))
	}

	err = h.s.storeInvite(ctx, Invite{
		FolderID: req.GetFolderId(), From: c.ID, Label: req.GetLabel(),
		SuggestedPath: req.GetSuggestedPath(), Seed: req.GetSeed(),
		Mirror: req.GetSeed() && req.GetMirror(), Received: time.Now(),
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	h.s.logger.Info("invited to a parent folder", "folder_id", req.GetFolderId(), "from", c.Name)

	return &peerv1.InviteResponse{}, nil
}

// Withdraw implements peerv1connect.FolderInviteServiceHandler.
func (h *inviteHandler) Withdraw(ctx context.Context, req *peerv1.WithdrawRequest) (*peerv1.WithdrawResponse, error) {
	c, err := h.caller(ctx)
	if err != nil {
		return nil, err
	}

	err = h.s.dropInvite(ctx, req.GetFolderId(), c.ID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	return &peerv1.WithdrawResponse{}, nil
}

// Declined implements peerv1connect.FolderInviteServiceHandler.
func (h *inviteHandler) Declined(ctx context.Context, req *peerv1.DeclinedRequest) (*peerv1.DeclinedResponse, error) {
	c, err := h.caller(ctx)
	if err != nil {
		return nil, err
	}

	err = h.s.forgetSent(ctx, req.GetFolderId(), c.ID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	h.s.logger.Info("an invitation to a parent folder was declined", "folder_id", req.GetFolderId(), "by", c.Name)

	return &peerv1.DeclinedResponse{}, nil
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}

	return 0
}
