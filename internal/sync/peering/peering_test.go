package peering_test

import (
	"net/http"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/pkg/peer"
	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1/peerv1connect"
)

func listPeers(t *testing.T, inst *daemontest.Instance) *localv1.ListPeersResponse {
	t.Helper()

	res, err := inst.Client.Peers.ListPeers(t.Context(), &localv1.ListPeersRequest{})
	if err != nil {
		t.Fatalf("list peers on %s: %v", inst.Name, err)
	}

	return res
}

func findPeer(t *testing.T, inst *daemontest.Instance, id string) *localv1.Peer {
	t.Helper()

	for _, p := range listPeers(t, inst).GetPeers() {
		if p.GetId() == id {
			return p
		}
	}

	return nil
}

// eventually polls cond until it holds or ten seconds pass.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}

		time.Sleep(20 * time.Millisecond)
	}
}

func TestPairedThroughTheRoute(t *testing.T) {
	a := daemontest.Start(t, "a")
	b := daemontest.Start(t, "b")
	daemontest.Pair(t, a, b)

	// Whichever side says Hello first, a knows b by name, paired. Only the
	// side that dialled records the route as the last address, and which
	// side that is is a race, so the address is not what this checks.
	eventually(t, "a to see b paired", func() bool {
		p := findPeer(t, a, b.ID())

		return p.GetName() == "b" && p.GetState() == localv1.PeerState_PEER_STATE_PAIRED
	})

	if p := findPeer(t, a, b.ID()); p.GetLastAddress() != "" && p.GetLastAddress() != peering.RouteAddress {
		t.Errorf("a reached b at %q, not through the route", p.GetLastAddress())
	}
}

// TestPeersAreLadulas: sync keeps no peers of its own to forget; they are
// ladulasd's paired machines (decision BI).
func TestPeersAreLadulas(t *testing.T) {
	a := daemontest.Start(t, "a")

	_, err := a.Client.Peers.ForgetPeer(t.Context(), &localv1.ForgetPeerRequest{Id: "SHA256:x"})
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("ForgetPeer: %v, want failed precondition", err)
	}
}

func TestUnpairingForgets(t *testing.T) {
	a := daemontest.Start(t, "a")
	b := daemontest.Start(t, "b")
	daemontest.Pair(t, a, b)
	daemontest.Unpair(t, a, b)

	eventually(t, "b to forget a", func() bool {
		return findPeer(t, b, a.ID()) == nil
	})
}

// A call that did not come through ladulasd carries no identity, and is
// refused before any service sees it.
func TestCallWithoutIdentityIsRefused(t *testing.T) {
	a := daemontest.Start(t, "a")

	var protocols http.Protocols

	protocols.SetUnencryptedHTTP2(true)

	hc := &http.Client{Transport: &http.Transport{Protocols: &protocols}}

	_, err := peerv1connect.NewPeerServiceClient(hc, "http://"+a.PeerAddr()).
		Hello(t.Context(), &peerv1.HelloRequest{Name: "stranger"})
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("Hello without an identity: %v, want unauthenticated", err)
	}
}

// A machine ladulasd does not list is not approved, whatever it claims.
func TestUnlistedCallerIsRefused(t *testing.T) {
	a := daemontest.Start(t, "a")

	var protocols http.Protocols

	protocols.SetUnencryptedHTTP2(true)

	hc := &http.Client{Transport: headerTransport{
		next: &http.Transport{Protocols: &protocols},
		id:   "SHA256:nobody",
	}}

	_, err := peerv1connect.NewPeerServiceClient(hc, "http://"+a.PeerAddr()).
		Hello(t.Context(), &peerv1.HelloRequest{Name: "stranger"})
	if connect.CodeOf(err) != connect.CodeUnavailable {
		t.Errorf("Hello from an unlisted machine: %v, want unavailable", err)
	}
}

type headerTransport struct {
	next http.RoundTripper
	id   string
}

func (h headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set(peer.SyncPeerHeader, h.id)

	return h.next.RoundTrip(req) //nolint:wrapcheck // a test transport
}

func TestProtocolVersionMismatch(t *testing.T) {
	a := daemontest.Start(t, "a")
	b := daemontest.Start(t, "b", daemontest.WithPeering(peering.Options{
		Protocols: peering.ProtocolRange{Min: peering.ProtocolMax + 1, Max: peering.ProtocolMax + 2},
	}))

	// Pairing itself stays possible, so that the mismatch can be shown.
	daemontest.Pair(t, a, b)

	for _, side := range []struct {
		self, other *daemontest.Instance
	}{{a, b}, {b, a}} {
		p := findPeer(t, side.self, side.other.ID())
		if !p.GetNeedsUpgrade() || p.GetProtocolVersion() != 0 {
			t.Errorf("%s sees %s with version %d, needs upgrade %v; want 0, true",
				side.self.Name, side.other.Name, p.GetProtocolVersion(), p.GetNeedsUpgrade())
		}
	}

	p := findPeer(t, a, b.ID())
	if p.GetProtocolMin() != peering.ProtocolMax+1 {
		t.Errorf("a doesn't show b's range: %d-%d", p.GetProtocolMin(), p.GetProtocolMax())
	}
}

func TestOverlappingProtocolRanges(t *testing.T) {
	a := daemontest.Start(t, "a", daemontest.WithPeering(peering.Options{
		Protocols: peering.ProtocolRange{Min: 1, Max: 3},
	}))
	b := daemontest.Start(t, "b", daemontest.WithPeering(peering.Options{
		Protocols: peering.ProtocolRange{Min: 2, Max: 5},
	}))

	daemontest.Pair(t, a, b)

	if v := findPeer(t, a, b.ID()).GetProtocolVersion(); v != 3 {
		t.Errorf("negotiated %d, want 3", v)
	}

	if v := findPeer(t, b, a.ID()).GetProtocolVersion(); v != 3 {
		t.Errorf("negotiated %d, want 3", v)
	}
}

func TestNegotiate(t *testing.T) {
	r := func(lo, hi uint32) peering.ProtocolRange { return peering.ProtocolRange{Min: lo, Max: hi} }

	for _, tc := range []struct {
		a, b peering.ProtocolRange
		want uint32
	}{
		{r(1, 1), r(1, 1), 1},
		{r(1, 3), r(2, 5), 3},
		{r(2, 5), r(1, 3), 3},
		{r(1, 1), r(2, 3), 0},
		{r(4, 6), r(1, 3), 0},
		{r(1, 1), peering.ProtocolRange{}, 0},
		{r(3, 1), r(1, 3), 0},
	} {
		if got := peering.Negotiate(tc.a, tc.b); got != tc.want {
			t.Errorf("Negotiate(%v, %v) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestDaemonInfoReportsIdentity(t *testing.T) {
	a := daemontest.Start(t, "a")

	info, err := a.Client.Daemon.GetInfo(t.Context(), &localv1.GetInfoRequest{})
	if err != nil {
		t.Fatal(err)
	}

	if info.GetId() != a.ID() || info.GetName() != "a" || info.GetPeerAddress() != a.PeerAddr() {
		t.Errorf("info %v doesn't describe the instance", info)
	}

	if info.GetProtocolMin() != peering.ProtocolMin || info.GetProtocolMax() != peering.ProtocolMax {
		t.Errorf("info protocols %d-%d", info.GetProtocolMin(), info.GetProtocolMax())
	}
}
