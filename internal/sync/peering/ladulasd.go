package peering

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"connectrpc.com/connect"

	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/pkg/peer"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
)

// LadulasdRoute is the route through ladulasd's sync route socket (decision
// BI).
type LadulasdRoute struct {
	transport *http.Transport
	client    ladulasv1connect.SyncRouteServiceClient
}

// NewLadulasdRoute is the route through the socket at path; empty is the
// default beside the control socket.
func NewLadulasdRoute(path string) *LadulasdRoute {
	if path == "" {
		path = localapi.DefaultSyncRouteSocketPath()
	}

	transport := localapi.NewSocketTransport(path, localapi.ErrNoRoute)

	return &LadulasdRoute{
		transport: transport,
		client: ladulasv1connect.NewSyncRouteServiceClient(
			&http.Client{Transport: transport}, "http://ladulasd.local"),
	}
}

// Watch implements Route.
func (r *LadulasdRoute) Watch(ctx context.Context, fn func(View)) error {
	stream, err := r.client.WatchSyncPeers(ctx,
		connect.NewRequest(&ladulasv1.WatchSyncPeersRequest{}))
	if err != nil {
		return fmt.Errorf("ask ladulasd whom to sync with: %w", err)
	}

	defer func() { _ = stream.Close() }()

	for stream.Receive() {
		fn(viewFromWire(stream.Msg()))
	}

	if err := stream.Err(); err != nil {
		return fmt.Errorf("follow ladulasd: %w", err)
	}

	return errors.New("ladulasd ended the sync route")
}

// Transport implements Route.
func (r *LadulasdRoute) Transport(id string) http.RoundTripper {
	return peerTransport{next: r.transport, peer: id}
}

// FirstView waits for ladulasd to describe an unsealed store, which is when
// sync has an identity to open its database as. A sealed instance is waited
// for: sync waits for the unlock. waiting is called once when the first view
// is sealed, so the caller can say why nothing is happening.
func FirstView(ctx context.Context, route Route, waiting func()) (View, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		found View
		told  bool
	)

	for ctx.Err() == nil {
		err := route.Watch(ctx, func(v View) {
			if v.Sealed || v.Self.ID == "" {
				if !told && waiting != nil {
					told = true

					waiting()
				}

				return
			}

			found = v

			cancel()
		})

		if found.Self.ID != "" {
			return found, nil
		}

		if ctx.Err() != nil {
			break
		}

		if err != nil && !told && waiting != nil {
			told = true

			waiting()
		}

		select {
		case <-ctx.Done():
		case <-afterRetry():
		}
	}

	if found.Self.ID != "" {
		return found, nil
	}

	return View{}, fmt.Errorf("wait for ladulasd: %w", context.Cause(ctx))
}

func viewFromWire(msg *ladulasv1.WatchSyncPeersResponse) View {
	v := View{Sealed: msg.GetSealed(), Self: machineFromWire(msg.GetSelf())}

	for _, m := range msg.GetPeers() {
		v.Peers = append(v.Peers, machineFromWire(m))
	}

	return v
}

func machineFromWire(m *ladulasv1.SyncMachine) Machine {
	return Machine{
		ID:          m.GetFingerprint(),
		Name:        m.GetName(),
		Trusted:     m.GetTrusted(),
		Administers: m.GetAdministers(),
	}
}

// peerTransport names the peer a call is for, which is how ladulasd knows
// where to carry it.
type peerTransport struct {
	next http.RoundTripper
	peer string
}

func (t peerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set(peer.SyncPeerHeader, t.peer)

	return t.next.RoundTrip(req) //nolint:wrapcheck // the transport's own
}

// DecideRuleProtect asks ladulasd's approval engine whether to make a rule
// a person's, as an agent machine asked (decision BM), and waits for the
// answer. It is the route's half of rulesync.ProtectDecider.
func (r *LadulasdRoute) DecideRuleProtect(
	ctx context.Context, req *ladulasv1.RuleProtectRequest,
) (*ladulasv1.DecideRuleProtectResponse, error) {
	resp, err := r.client.DecideRuleProtect(ctx,
		connect.NewRequest(&ladulasv1.DecideRuleProtectRequest{Protect: req}))
	if err != nil {
		return nil, fmt.Errorf("ask ladulasd: %w", err)
	}

	return resp.Msg, nil
}

// DecideGitHold asks ladulasd's approval engine about an update held from an
// agent machine (decision BJ), and waits for the answer. It is the route's
// half of githold.Decider.
func (r *LadulasdRoute) DecideGitHold(
	ctx context.Context, req *ladulasv1.GitHoldRequest,
) (*ladulasv1.DecideGitHoldResponse, error) {
	resp, err := r.client.DecideGitHold(ctx,
		connect.NewRequest(&ladulasv1.DecideGitHoldRequest{Hold: req}))
	if err != nil {
		return nil, fmt.Errorf("ask ladulasd: %w", err)
	}

	return resp.Msg, nil
}
