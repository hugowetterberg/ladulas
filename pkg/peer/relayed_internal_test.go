package peer

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/pkg/transport"
)

// establishedTunnel is a tunnel target that is up, punched or relayed.
func establishedTunnel(n *Node, relayed bool) target {
	return target{via: tunnelRoute, tunnel: &tunnelPath{
		node: n, address: "tcdesk", client: &transport.Client{},
		established: time.Now(), relayed: relayed,
	}}
}

// Sync's bulk traffic takes no relayed tunnel (decision BI): a bulk call to
// a peer whose only path is relayed fails with ErrRelayedOnly and never
// runs, while a call that is not bulk, such as an approval, goes over the
// same tunnel.
func TestBulkSyncTakesNoRelayedTunnel(t *testing.T) {
	n := &Node{}
	bulkCtx := context.WithValue(t.Context(), bulkKey{}, true)

	ran := 0
	call := func(context.Context, *http.Client, string) error {
		ran++

		return nil
	}

	_, err := n.callOver(bulkCtx, []target{establishedTunnel(n, true)}, call)
	if !errors.Is(err, ErrRelayedOnly) || ran != 0 {
		t.Errorf("bulk over a relayed tunnel: %v, ran %d times", err, ran)
	}

	if _, err := n.callOver(t.Context(), []target{establishedTunnel(n, true)}, call); err != nil || ran != 1 {
		t.Errorf("an ordinary call over a relayed tunnel: %v, ran %d times", err, ran)
	}

	if _, err := n.callOver(bulkCtx, []target{establishedTunnel(n, false)}, call); err != nil || ran != 2 {
		t.Errorf("bulk over a punched tunnel: %v, ran %d times", err, ran)
	}
}

// A bulk call already riding a punched tunnel is cancelled when the tunnel
// falls back to a relay under it.
func TestBulkSyncLeavesATunnelThatFallsToARelay(t *testing.T) {
	n := &Node{}
	tunnel := establishedTunnel(n, false).tunnel

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	stop := watchRelayed(ctx, tunnel, cancel, 10*time.Millisecond)
	defer stop()

	tunnel.mu.Lock()
	tunnel.relayed = true
	tunnel.mu.Unlock()

	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the call was not cancelled when its tunnel became relayed")
	}
}
