package localapi

import (
	"errors"
	"os"
	"path/filepath"
)

// The sync process's sockets for its clients (decision BI), beside the
// control socket with its access control: a 0700 directory, 0600 sockets and
// the peer uid check. Between ladulasd and the sync process there is no
// socket: they talk over the sync process's standard input and output
// (decision BO).

// Environment overrides for the sync sockets.
const (
	SyncSocketEnv    = "LADULAS_SYNC_SOCK"
	SyncMCPSocketEnv = "LADULAS_SYNC_MCP_SOCK"
)

// ErrNoSync is a sync socket nobody is listening on.
var ErrNoSync = errors.New("localapi: no ladulas-sync is listening")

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
