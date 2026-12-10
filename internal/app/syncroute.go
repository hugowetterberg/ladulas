package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/pkg/identity"
	"github.com/hugowetterberg/ladulas/pkg/peer"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// ladulasd's half of sync (decision BI). Two doors, both unix sockets for this
// user only:
//
//   - inbound, a paired machine's sync call that the peer channel has
//     authorized is proxied to ladulas-sync's peer socket (syncProxy);
//   - outbound, ladulas-sync's calls to its peers arrive on the sync route
//     socket naming the peer, and the peer channel carries them
//     (syncRouteHandler), and the same socket tells ladulas-sync whom it syncs
//     with.
//
// Neither door exists for a sealed instance's peers: the peer channel is torn
// down with the store, so nothing arrives, and the route answers that it is
// sealed. That is how sealing stops sync.

// syncPeersInterval is how often the route looks for a change in whom this
// machine syncs with. Pairings change by a person's hand, so seconds are fine.
const syncPeersInterval = 2 * time.Second

// syncProxy is the peer channel's Options.Sync: a reverse proxy to
// ladulas-sync's peer socket, over HTTP/2 without TLS so that sync's
// bidirectional streams pass.
func (a *App) syncProxy() http.Handler {
	target := &url.URL{Scheme: "http", Host: "ladulas-sync.local"}
	client := localapi.NewSocketTransport(a.syncPeerSocket(), localapi.ErrNoSync)

	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
		},
		Transport:     client,
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			a.log.Debug("sync call from a peer not delivered", "path", r.URL.Path, "err", err)

			a.writeConnect(w, r, connect.NewError(connect.CodeUnavailable,
				errors.New("ladulas-sync is not running on this machine")))
		},
	}
}

func (a *App) syncPeerSocket() string {
	if a.Config.SyncPeerSocket != "" {
		return a.Config.SyncPeerSocket
	}

	if path := os.Getenv(localapi.SyncPeerSocketEnv); path != "" {
		return path
	}

	// Beside the control socket this instance actually uses, so that a test's
	// or a scratch instance's never lands in the user's runtime directory.
	return filepath.Join(filepath.Dir(a.Config.ControlSocket), "sync-peer.sock")
}

func (a *App) syncRouteSocket() string {
	if a.Config.SyncRouteSocket != "" {
		return a.Config.SyncRouteSocket
	}

	if path := os.Getenv(localapi.SyncRouteSocketEnv); path != "" {
		return path
	}

	return filepath.Join(filepath.Dir(a.Config.ControlSocket), "sync-route.sock")
}

// syncRouteHandler is what the sync route socket serves.
func (a *App) syncRouteHandler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle(ladulasv1connect.NewSyncRouteServiceHandler(syncRoute{app: a}))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := r.Header.Get(peer.SyncPeerHeader)
		if target == "" {
			mux.ServeHTTP(w, r)

			return
		}

		node := a.Peer()
		if node == nil {
			a.writeConnect(w, r, connect.NewError(connect.CodeUnavailable,
				errors.New("this instance is sealed, or has peering switched off")))

			return
		}

		node.ForwardSync(w, r, target)
	})
}

// serveSyncRoute serves the sync route socket until ctx is done. A route that
// cannot listen is logged and not fatal: signing does not depend on sync.
func (a *App) serveSyncRoute(ctx context.Context) {
	err := localapi.ServeUnix(ctx, a.syncRouteSocket(), a.syncRouteHandler(), a.log)
	if err != nil {
		a.log.Error("the sync route socket stopped", "err", err)
	}
}

type syncRoute struct {
	app *App
}

// WatchSyncPeers sends the view, and again on every change.
func (s syncRoute) WatchSyncPeers(
	ctx context.Context, _ *connect.Request[ladulasv1.WatchSyncPeersRequest],
	stream *connect.ServerStream[ladulasv1.WatchSyncPeersResponse],
) error {
	var last *ladulasv1.WatchSyncPeersResponse

	ticker := time.NewTicker(syncPeersInterval)
	defer ticker.Stop()

	for {
		view := s.app.syncView()
		if last == nil || !proto.Equal(last, view) {
			if err := stream.Send(view); err != nil {
				return err //nolint:wrapcheck // the stream's own
			}

			last = view
		}

		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// syncView is whom this machine syncs with now.
func (a *App) syncView() *ladulasv1.WatchSyncPeersResponse {
	a.mu.RLock()
	current := a.core
	a.mu.RUnlock()

	if current == nil {
		return &ladulasv1.WatchSyncPeersResponse{Sealed: true}
	}

	self := current.vault.Identity()

	view := &ladulasv1.WatchSyncPeersResponse{
		Self: &ladulasv1.SyncMachine{
			Fingerprint: self.Fingerprint(),
			Name:        self.Name(),
			Trusted:     isTrustedMachine(current.vault.Peers()),
		},
	}

	// With peering off there is nobody to reach; the view says who this
	// machine is, so that sync can open its database, and lists no one.
	if current.peer == nil {
		return view
	}

	for _, record := range current.peer.SyncPeers() {
		tier, _ := peer.SyncTier(record)

		view.Peers = append(view.Peers, &ladulasv1.SyncMachine{
			Fingerprint: record.GetFingerprint(),
			Name:        record.GetName(),
			Trusted:     tier == peer.SyncTrusted,
			Administers: trust.Administers(record),
		})
	}

	return view
}

// writeConnect answers a refused call the way connect-go would have.
func (a *App) writeConnect(w http.ResponseWriter, r *http.Request, err error) {
	if werr := connect.NewErrorWriter().Write(w, r, err); werr != nil {
		a.log.Debug("answer a sync call", "path", r.URL.Path, "err", werr)
	}
}

// DecideGitHold asks a person whether ladulas-sync may apply an update from an
// agent machine to a repository's git configuration (decision BJ).
//
// The machine on the card is this instance's record of it, looked up by the
// fingerprint the sync process names, so the card's "which agent machine" is
// the pairing's word rather than the sync process's. A fingerprint that is not
// a paired agent machine is refused: a trusted machine's updates are never
// held, and an unknown one never synced.
func (s syncRoute) DecideGitHold(
	ctx context.Context, req *connect.Request[ladulasv1.DecideGitHoldRequest],
) (*connect.Response[ladulasv1.DecideGitHoldResponse], error) {
	hold := req.Msg.GetHold()
	if hold == nil || hold.GetPath() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			errors.New("a git hold names the update it is about"))
	}

	s.app.mu.RLock()
	current := s.app.core
	s.app.mu.RUnlock()

	if current == nil || current.peer == nil {
		return nil, connect.NewError(connect.CodeUnavailable,
			errors.New("this instance is sealed, or has peering switched off"))
	}

	var record *storepb.TrustRecord

	for _, r := range current.peer.SyncPeers() {
		if r.GetFingerprint() == hold.GetMachineFingerprint() {
			record = r
		}
	}

	if record == nil {
		return nil, connect.NewError(connect.CodeNotFound,
			errors.New("the update's machine is not paired with this one"))
	}

	if tier, _ := peer.SyncTier(record); tier == peer.SyncTrusted {
		return nil, connect.NewError(connect.CodeFailedPrecondition,
			errors.New("updates from a trusted machine are not held"))
	}

	hold = proto.CloneOf(hold)
	hold.Machine = record.GetName()

	msg := &ladulasv1.ApprovalRequest{
		RequestId: identity.NewRequestID(),
		CreatedAt: timestamppb.Now(),
		Kind:      ladulasv1.RequestKind_REQUEST_KIND_GIT_HOLD,
		Operation: &ladulasv1.ApprovalRequest_GitHold{GitHold: hold},
	}

	requester := s.app.requesterInfo()
	requester.Local = true
	requester.Process = localapi.PeerFrom(ctx)
	msg.Requester = requester

	resp, _, err := s.app.Engine().SubmitSigned(ctx, msg)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("approval: %w", err))
	}

	return connect.NewResponse(&ladulasv1.DecideGitHoldResponse{
		Decision:  resp.GetDecision(),
		Source:    resp.GetSource(),
		Reason:    resp.GetReason(),
		RequestId: msg.GetRequestId(),
	}), nil
}

// DecideRuleProtect asks a person whether to make a sync rule a person's, as
// an agent machine asked ladulas-sync to (decision BM).
//
// As with a git hold, the machine on the card is this instance's record of
// it, looked up by the fingerprint the sync process names. A machine that is
// not paired is refused; any paired one may ask, since the answer is a
// person's either way.
func (s syncRoute) DecideRuleProtect(
	ctx context.Context, req *connect.Request[ladulasv1.DecideRuleProtectRequest],
) (*connect.Response[ladulasv1.DecideRuleProtectResponse], error) {
	protect := req.Msg.GetProtect()
	if protect == nil || protect.GetRuleId() == "" || protect.GetPattern() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			errors.New("a protection names the rule it is about"))
	}

	s.app.mu.RLock()
	current := s.app.core
	s.app.mu.RUnlock()

	if current == nil || current.peer == nil {
		return nil, connect.NewError(connect.CodeUnavailable,
			errors.New("this instance is sealed, or has peering switched off"))
	}

	var record *storepb.TrustRecord

	for _, r := range current.peer.SyncPeers() {
		if r.GetFingerprint() == protect.GetMachineFingerprint() {
			record = r
		}
	}

	if record == nil {
		return nil, connect.NewError(connect.CodeNotFound,
			errors.New("the asking machine is not paired with this one"))
	}

	protect = proto.CloneOf(protect)
	protect.Machine = record.GetName()

	msg := &ladulasv1.ApprovalRequest{
		RequestId: identity.NewRequestID(),
		CreatedAt: timestamppb.Now(),
		Kind:      ladulasv1.RequestKind_REQUEST_KIND_RULE_PROTECT,
		Operation: &ladulasv1.ApprovalRequest_RuleProtect{RuleProtect: protect},
	}

	requester := s.app.requesterInfo()
	requester.Local = true
	requester.Process = localapi.PeerFrom(ctx)
	msg.Requester = requester

	resp, _, err := s.app.Engine().SubmitSigned(ctx, msg)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("approval: %w", err))
	}

	return connect.NewResponse(&ladulasv1.DecideRuleProtectResponse{
		Decision:  resp.GetDecision(),
		Source:    resp.GetSource(),
		Reason:    resp.GetReason(),
		RequestId: msg.GetRequestId(),
	}), nil
}
