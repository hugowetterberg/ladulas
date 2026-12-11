package localapi

import (
	"context"
	"net"
	"net/http"

	"github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1/localv1connect"
	"github.com/hugowetterberg/ladulas/internal/sync/remoteadmin"
)

// BaseURL is the base URL clients use on the socket. The host is ignored,
// since every request goes to the socket.
const BaseURL = "http://ladulas-sync.local"

// MaxMessageBytes caps local API messages. Connect has no default limit.
const MaxMessageBytes = 16 << 20

// HTTPClient returns an HTTP client that sends every request to the unix
// socket at socketPath.
func HTTPClient(socketPath string) *http.Client {
	var d net.Dialer

	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return d.DialContext(ctx, "unix", socketPath)
			},
		},
	}
}

// Clients holds a client for each local API service.
type Clients struct {
	Daemon  localv1connect.DaemonServiceClient
	Peers   localv1connect.PeerServiceClient
	Rules   localv1connect.RuleServiceClient
	Status  localv1connect.StatusServiceClient
	Folders localv1connect.FolderServiceClient
	// Admin and Conflicts serve remote admin's grants and audit log, and
	// file sync's conflicts.
	Admin     localv1connect.AdminServiceClient
	Conflicts localv1connect.ConflictServiceClient
	// Trash serves file sync's trash.
	Trash localv1connect.TrashServiceClient
	// Chat serves the projects' chat rooms (decision BK).
	Chat localv1connect.ChatServiceClient
}

// NewClients creates local API clients for the daemon at socketPath.
func NewClients(socketPath string) Clients {
	return newClients(HTTPClient(socketPath))
}

// NewRemoteClients creates local API clients whose calls the daemon at
// socketPath forwards to the peer peerID, which must let that daemon administer it
// (its Ladulås tier).
func NewRemoteClients(socketPath, peerID string) Clients {
	hc := HTTPClient(socketPath)
	hc.Transport = remoteTransport{peer: peerID, next: hc.Transport}

	return newClients(hc)
}

// remoteTransport names the peer a call is for.
type remoteTransport struct {
	peer string
	next http.RoundTripper
}

func (t remoteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set(remoteadmin.Header, t.peer)

	return t.next.RoundTrip(r) //nolint:wrapcheck // a transport passes errors on
}

func newClients(hc *http.Client) Clients {
	return Clients{
		Daemon:  localv1connect.NewDaemonServiceClient(hc, BaseURL),
		Peers:   localv1connect.NewPeerServiceClient(hc, BaseURL),
		Rules:   localv1connect.NewRuleServiceClient(hc, BaseURL),
		Status:  localv1connect.NewStatusServiceClient(hc, BaseURL),
		Folders: localv1connect.NewFolderServiceClient(hc, BaseURL),

		Admin:     localv1connect.NewAdminServiceClient(hc, BaseURL),
		Conflicts: localv1connect.NewConflictServiceClient(hc, BaseURL),

		Trash: localv1connect.NewTrashServiceClient(hc, BaseURL),
		Chat:  localv1connect.NewChatServiceClient(hc, BaseURL),
	}
}
