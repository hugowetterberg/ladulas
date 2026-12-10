// Command ladulas-sync is Ladulås's sync process: psync's daemon, keeping
// the projects in parent folders in sync between paired machines (decision
// BI).
//
// It is a process of its own, and a user unit of its own, for decision Z's
// reason: it parses trees and git packs that peers send, writes thousands of
// files and runs git, and none of that belongs in the address space that
// holds the store's key. It holds no key at all. ladulasd terminates the peer
// TLS and hands it its peers' calls over a unix socket, and carries its calls
// out; a sealed ladulasd carries nothing, so a sealed machine does not sync.
//
// Its two commands are `run`, the daemon, and `migrate`, the schema step the
// daemon never takes at start-up. Everything that talks to a running daemon
// is `ladulas sync`.
package main

import (
	"context"
	"os"

	"github.com/hugowetterberg/ladulas/internal/sync/service"
)

func main() {
	os.Exit(service.Main(context.Background(), os.Args, os.Stdout, os.Stderr))
}
