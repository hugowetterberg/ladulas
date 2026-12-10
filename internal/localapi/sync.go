package localapi

import (
	"errors"
	"os"
	"path/filepath"
)

// The two sockets between ladulasd and ladulas-sync (decision BI), beside the
// control socket with its access control: a 0700 directory, 0600 sockets and
// the peer uid check.

// Environment overrides for the sync sockets.
const (
	SyncPeerSocketEnv  = "LADULAS_SYNC_PEER_SOCK"
	SyncRouteSocketEnv = "LADULAS_SYNC_ROUTE_SOCK"
	SyncSocketEnv      = "LADULAS_SYNC_SOCK"
	SyncMCPSocketEnv   = "LADULAS_SYNC_MCP_SOCK"
)

// ErrNoSync is a sync socket nobody is listening on.
var ErrNoSync = errors.New("localapi: no ladulas-sync is listening")

// ErrNoRoute is a sync route socket nobody is listening on.
var ErrNoRoute = errors.New("localapi: no ladulasd is serving the sync route")

// DefaultSyncPeerSocketPath is where ladulas-sync serves its peer services
// to ladulasd, which hands it the calls the peer channel has authorized.
func DefaultSyncPeerSocketPath() string {
	return besideControl(SyncPeerSocketEnv, "sync-peer.sock")
}

// DefaultSyncRouteSocketPath is where ladulasd serves the sync route:
// whom ladulas-sync syncs with, and its calls to them.
func DefaultSyncRouteSocketPath() string {
	return besideControl(SyncRouteSocketEnv, "sync-route.sock")
}

// DefaultSyncSocketPath is where ladulas-sync serves its local API to the
// command line and the desktop application.
func DefaultSyncSocketPath() string {
	return besideControl(SyncSocketEnv, "sync.sock")
}

// DefaultSyncMCPSocketPath is where ladulas-sync serves its MCP tools, which
// `ladulas sync mcp` carries to an agent's standard input and output.
func DefaultSyncMCPSocketPath() string {
	return besideControl(SyncMCPSocketEnv, "sync-mcp.sock")
}

func besideControl(env, name string) string {
	if path := os.Getenv(env); path != "" {
		return path
	}

	return filepath.Join(filepath.Dir(DefaultSocketPath()), name)
}
