package filesync_test

import (
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
)

// A stream whose end is lost on the way leaves the side that dialed it
// waiting on a stream nobody writes to, and refusing the peer's dials as a
// duplicate, for as long as it runs: on 2026-12-11 lazlo held such a stream
// to guppy for a quarter of an hour, until something closed its streams for
// another reason. The keepalive deadline is what ends it.
func TestKeepaliveEndsAStreamWhoseEndWasLost(t *testing.T) {
	// The fetch timeout is far beyond the test's bound, so that a request
	// that is never answered cannot be what rescues the pair.
	opts := filesync.Options{
		KeepaliveInterval: 50 * time.Millisecond,
		FetchTimeout:      time.Minute,
	}

	a := startPeer(t, "a", opts)
	b := startPeer(t, "b", opts)

	a.write("proj/before.txt", "before")
	a.scan()

	pairAll(t, a, b)
	converge(t, a, b)

	if n := daemontest.Sever(a.Instance, b.Instance); n == 0 {
		t.Fatal("no sync stream was open between the peers to sever")
	}

	a.write("proj/from-a.txt", "a")
	a.scan()
	b.write("proj/from-b.txt", "b")
	b.scan()

	// Six missed intervals end the stream at 300ms, and the redial after
	// an established stream is immediate.
	deadline := time.Now().Add(10 * time.Second)

	for !b.exists("proj/from-a.txt") || !a.exists("proj/from-b.txt") {
		if time.Now().After(deadline) {
			t.Fatalf("the peers did not sync after a stream's end was lost: "+
				"from-a on b %v, from-b on a %v",
				b.exists("proj/from-a.txt"), a.exists("proj/from-b.txt"))
		}

		time.Sleep(20 * time.Millisecond)
	}

	converge(t, a, b)
}
