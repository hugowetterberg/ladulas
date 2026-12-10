package peering_test

import (
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	peerv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/peer/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/gen/peer/v1/peerv1connect"
	"github.com/hugowetterberg/ladulas/internal/sync/identity"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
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

func TestMutualPairing(t *testing.T) {
	a := daemontest.Start(t, "a")
	b := daemontest.Start(t, "b")
	ctx := t.Context()

	probe, err := a.Client.Peers.ProbePeer(ctx, &localv1.ProbePeerRequest{
		Addresses: []string{b.PeerAddr()},
	})
	if err != nil {
		t.Fatal(err)
	}

	if probe.GetId() != b.ID() || probe.GetAddress() != b.PeerAddr() {
		t.Fatalf("probe found %s at %s, want %s at %s",
			probe.GetId(), probe.GetAddress(), b.ID(), b.PeerAddr())
	}

	// Probing stores nothing on either side.
	if n := len(listPeers(t, a).GetPeers()) + len(listPeers(t, b).GetPeers()); n != 0 {
		t.Fatalf("probing created %d peer rows", n)
	}

	added, err := a.Client.Peers.AddPeer(ctx, &localv1.AddPeerRequest{
		Addresses: []string{b.PeerAddr()},
		Id:        identity.Format(probe.GetId()),
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := added.GetPeer().GetState(); got != localv1.PeerState_PEER_STATE_REQUESTED {
		t.Fatalf("a sees b as %v after adding it, want requested (%s)",
			got, added.GetPeer().GetLastError())
	}

	if added.GetPeer().GetName() != "b" {
		t.Errorf("a learned b's name as %q", added.GetPeer().GetName())
	}

	pending := findPeer(t, b, a.ID())
	if pending == nil || pending.GetState() != localv1.PeerState_PEER_STATE_PENDING {
		t.Fatalf("b has no pending request from a: %v", pending)
	}

	if pending.GetName() != "a" {
		t.Errorf("b sees a's name as %q", pending.GetName())
	}

	// A pending request approves nothing, so a could not say hello yet.
	if p := findPeer(t, a, b.ID()); p.GetProtocolVersion() != 0 {
		t.Errorf("a negotiated version %d with a peer that hasn't approved it",
			p.GetProtocolVersion())
	}

	accepted, err := b.Client.Peers.AcceptPeer(ctx, &localv1.AcceptPeerRequest{Id: a.ID()})
	if err != nil {
		t.Fatal(err)
	}

	if got := accepted.GetPeer().GetState(); got != localv1.PeerState_PEER_STATE_PAIRED {
		t.Fatalf("b sees a as %v after accepting, want paired (%s)",
			got, accepted.GetPeer().GetLastError())
	}

	// b reached a on the address a sent with its pairing request, and
	// a heard b's Hello, so both sides are paired and know each other's
	// addresses and protocol version.
	for _, side := range []struct {
		self, other *daemontest.Instance
	}{{a, b}, {b, a}} {
		p := findPeer(t, side.self, side.other.ID())
		if p.GetState() != localv1.PeerState_PEER_STATE_PAIRED {
			t.Errorf("%s sees %s as %v", side.self.Name, side.other.Name, p.GetState())
		}

		if !slices.Contains(p.GetAddresses(), side.other.PeerAddr()) {
			t.Errorf("%s doesn't know %s's address %s: %v", side.self.Name,
				side.other.Name, side.other.PeerAddr(), p.GetAddresses())
		}

		if p.GetProtocolVersion() != peering.ProtocolMax || p.GetNeedsUpgrade() {
			t.Errorf("%s negotiated version %d with %s (needs upgrade: %v)",
				side.self.Name, p.GetProtocolVersion(), side.other.Name, p.GetNeedsUpgrade())
		}

		if p.GetLastSeen() == nil {
			t.Errorf("%s never saw %s", side.self.Name, side.other.Name)
		}
	}

	// Accepting again is refused: nothing is pending.
	_, err = b.Client.Peers.AcceptPeer(ctx, &localv1.AcceptPeerRequest{Id: a.ID()})
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("accepting a paired peer: %v", err)
	}
}

func TestAddRemembersTheAddressThatWorked(t *testing.T) {
	a := daemontest.Start(t, "a")
	b := daemontest.Start(t, "b")
	impostor := daemontest.Start(t, "impostor")

	// A port nothing listens on.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	dead := l.Addr().String()
	_ = l.Close()

	// The impostor answers, but with another certificate than the one
	// pinned, so it is skipped like an address that doesn't answer.
	res, err := a.Client.Peers.AddPeer(t.Context(), &localv1.AddPeerRequest{
		Addresses: []string{dead, impostor.PeerAddr(), b.PeerAddr()},
		Id:        b.ID(),
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := res.GetPeer().GetLastAddress(); got != b.PeerAddr() {
		t.Fatalf("a remembered %q, want %q (%s)", got, b.PeerAddr(), res.GetPeer().GetLastError())
	}

	if findPeer(t, impostor, a.ID()) != nil {
		t.Error("a sent its pairing request to a machine with the wrong fingerprint")
	}

	// The address that worked is tried first from now on.
	p, err := a.Daemon.Peers().Store().Get(t.Context(), b.ID())
	if err != nil {
		t.Fatal(err)
	}

	if order := p.DialOrder(); order[0] != b.PeerAddr() {
		t.Errorf("dial order %v doesn't start with the address that worked", order)
	}
}

func TestPinnedFingerprintMismatch(t *testing.T) {
	a := daemontest.Start(t, "a")
	b := daemontest.Start(t, "b")
	c := daemontest.Start(t, "c")

	// The user confirmed c's fingerprint, but b answers at the address.
	res, err := a.Client.Peers.AddPeer(t.Context(), &localv1.AddPeerRequest{
		Addresses: []string{b.PeerAddr()},
		Id:        c.ID(),
	})
	if err != nil {
		t.Fatal(err)
	}

	p := res.GetPeer()
	if p.GetLastSeen() != nil || p.GetLastAddress() != "" {
		t.Errorf("a recorded contact with an address presenting the wrong certificate: %v", p)
	}

	if p.GetLastError() == "" {
		t.Error("no error recorded for the fingerprint mismatch")
	}

	if findPeer(t, b, a.ID()) != nil {
		t.Error("b received a pairing request meant for c")
	}
}

func TestAddRefusesSelfAndBadInput(t *testing.T) {
	a := daemontest.Start(t, "a")

	for _, req := range []*localv1.AddPeerRequest{
		{Addresses: []string{a.PeerAddr()}, Id: a.ID()},
		{Addresses: []string{a.PeerAddr()}, Id: "not-an-id"},
		{Addresses: []string{"bad host"}, Id: a.ID()[:51] + "A"},
	} {
		_, err := a.Client.Peers.AddPeer(t.Context(), req)
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("AddPeer(%v) = %v, want invalid argument", req, err)
		}
	}
}

// rawClient talks to a peer listener as an arbitrary machine.
func rawClient(t *testing.T, id *identity.Identity) *http.Client {
	t.Helper()

	protocols := new(http.Protocols)
	protocols.SetHTTP2(true)

	var certs []tls.Certificate
	if id != nil {
		certs = []tls.Certificate{id.Certificate}
	}

	tr := &http.Transport{
		TLSClientConfig: &tls.Config{
			Certificates:       certs,
			InsecureSkipVerify: true,
			NextProtos:         []string{"h2"},
			MinVersion:         tls.VersionTLS13,
		},
		Protocols: protocols,
	}

	t.Cleanup(tr.CloseIdleConnections)

	return &http.Client{Transport: tr, Timeout: 10 * time.Second}
}

func newIdentity(t *testing.T) *identity.Identity {
	t.Helper()

	id, err := identity.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	return id
}

func hello() *peerv1.HelloRequest {
	return &peerv1.HelloRequest{
		Name:      "stranger",
		Protocols: &peerv1.ProtocolRange{Min: 1, Max: 1},
	}
}

func TestUnknownCertificateReachesOnlyPairing(t *testing.T) {
	b := daemontest.Start(t, "b")
	ctx := t.Context()
	url := "https://" + b.PeerAddr()

	stranger := newIdentity(t)
	hc := rawClient(t, stranger)

	_, err := peerv1connect.NewPeerServiceClient(hc, url).Hello(ctx, hello())
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("Hello from an unknown certificate: %v, want permission denied", err)
	}

	if len(listPeers(t, b).GetPeers()) != 0 {
		t.Fatal("a refused Hello left a peer row")
	}

	res, err := peerv1connect.NewPairingServiceClient(hc, url).RequestPairing(ctx,
		&peerv1.RequestPairingRequest{
			Name:      "stranger\x1b[31m",
			Protocols: &peerv1.ProtocolRange{Min: 1, Max: 1},
			Addresses: []string{"127.0.0.1:9", "not an address"},
		})
	if err != nil {
		t.Fatalf("an unknown certificate cannot reach the pairing RPC: %v", err)
	}

	if res.GetStatus() != peerv1.PairingStatus_PAIRING_STATUS_PENDING {
		t.Errorf("pairing status %v, want pending", res.GetStatus())
	}

	p := findPeer(t, b, stranger.ID)
	if p == nil || p.GetState() != localv1.PeerState_PEER_STATE_PENDING {
		t.Fatalf("pending request not recorded: %v", p)
	}

	if p.GetName() != "stranger[31m" {
		t.Errorf("control characters kept in the name: %q", p.GetName())
	}

	if slices.Contains(p.GetAddresses(), "not an address") {
		t.Errorf("invalid address stored: %v", p.GetAddresses())
	}

	// Pending is not approved: the peer API stays closed.
	_, err = peerv1connect.NewPeerServiceClient(hc, url).Hello(ctx, hello())
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("Hello from a pending peer: %v, want permission denied", err)
	}

	// Without a client certificate there is no connection at all.
	_, err = peerv1connect.NewPairingServiceClient(rawClient(t, nil), url).RequestPairing(ctx,
		&peerv1.RequestPairingRequest{Name: "anonymous"})
	if err == nil {
		t.Fatal("a client without a certificate reached the pairing RPC")
	}
}

func TestApprovalCheckedOnEveryCall(t *testing.T) {
	a := daemontest.Start(t, "a")
	b := daemontest.Start(t, "b")
	daemontest.Pair(t, a, b)

	_, err := b.Client.Peers.ForgetPeer(t.Context(), &localv1.ForgetPeerRequest{
		Id: identity.Format(a.ID()),
	})
	if err != nil {
		t.Fatal(err)
	}

	if findPeer(t, b, a.ID()) != nil {
		t.Fatal("forgotten peer still listed")
	}

	_, err = b.Client.Peers.ForgetPeer(t.Context(), &localv1.ForgetPeerRequest{Id: a.ID()})
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("forgetting an unknown peer: %v", err)
	}

	// a still approves b. Its next contact finds itself refused, and asks
	// to pair again, which b shows as a new pending request.
	a.Daemon.Peers().Wake()

	eventually(t, "a's renewed pairing request", func() bool {
		p := findPeer(t, b, a.ID())

		return p != nil && p.GetState() == localv1.PeerState_PEER_STATE_PENDING
	})

	eventually(t, "a to see b as requested", func() bool {
		p := findPeer(t, a, b.ID())

		return p.GetState() == localv1.PeerState_PEER_STATE_REQUESTED
	})
}

func TestPairingLimits(t *testing.T) {
	t.Run("pending cap", func(t *testing.T) {
		b := daemontest.Start(t, "b", daemontest.WithPeering(peering.Options{
			MaxPending: 3,
		}))

		url := "https://" + b.PeerAddr()

		for i := range 4 {
			c := peerv1connect.NewPairingServiceClient(rawClient(t, newIdentity(t)), url)

			_, err := c.RequestPairing(t.Context(), &peerv1.RequestPairingRequest{
				Name: "stranger " + strconv.Itoa(i),
			})

			if i < 3 && err != nil {
				t.Fatalf("request %d: %v", i, err)
			}

			if i == 3 && connect.CodeOf(err) != connect.CodeResourceExhausted {
				t.Fatalf("request over the cap: %v, want resource exhausted", err)
			}
		}

		if n := len(listPeers(t, b).GetPeers()); n != 3 {
			t.Errorf("%d pending requests stored, want 3", n)
		}
	})

	t.Run("rate limit", func(t *testing.T) {
		b := daemontest.Start(t, "b", daemontest.WithPeering(peering.Options{
			PairingLimitPerSource: peering.RateLimit{Every: time.Hour, Burst: 2},
		}))

		url := "https://" + b.PeerAddr()

		var codes []connect.Code

		for range 3 {
			c := peerv1connect.NewPairingServiceClient(rawClient(t, newIdentity(t)), url)

			_, err := c.RequestPairing(t.Context(), &peerv1.RequestPairingRequest{Name: "x"})
			codes = append(codes, connect.CodeOf(err))
		}

		if codes[0] == connect.CodeResourceExhausted ||
			codes[1] == connect.CodeResourceExhausted ||
			codes[2] != connect.CodeResourceExhausted {
			t.Errorf("codes %v, want the third request rate limited", codes)
		}
	})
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

func TestIdentitySurvivesRestart(t *testing.T) {
	a := daemontest.Start(t, "a")
	b := daemontest.Start(t, "b")
	daemontest.Pair(t, a, b)

	id := b.ID()

	err := b.Stop()
	if err != nil {
		t.Fatal(err)
	}

	cfg := b.Config
	cfg.PeerAddr = "127.0.0.1:0"

	b2 := daemontest.Start(t, "b", daemontest.WithConfig(cfg))
	if b2.ID() != id {
		t.Fatalf("identity changed on restart: %s, then %s", id, b2.ID())
	}

	p := findPeer(t, b2, a.ID())
	if p.GetState() != localv1.PeerState_PEER_STATE_PAIRED {
		t.Errorf("b forgot its pairing with a: %v", p.GetState())
	}

	// b2 listens on a new port. Its connection loop says hello to a,
	// which learns the new address.
	b2.Daemon.Peers().Wake()

	eventually(t, "a to learn b's new address", func() bool {
		return slices.Contains(findPeer(t, a, b2.ID()).GetAddresses(), b2.PeerAddr())
	})
}

// TestPairOverInterfaces pairs two daemons listening on every interface,
// dialing each other through this machine's LAN and Tailscale addresses,
// as two machines would. It is skipped for kinds of address the machine
// does not have.
func TestPairOverInterfaces(t *testing.T) {
	ifaddrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}

	tailscale := netip.MustParsePrefix("100.64.0.0/10")

	var lan, ts netip.Addr

	for _, a := range ifaddrs {
		p, err := netip.ParsePrefix(a.String())
		if err != nil {
			continue
		}

		ip := p.Addr()

		// The first of each kind: interfaces are listed in index
		// order, so a physical LAN comes before container bridges.
		switch {
		case !ip.Is4():
		case tailscale.Contains(ip) && !ts.IsValid():
			ts = ip
		case ip.IsPrivate() && !lan.IsValid():
			lan = ip
		}
	}

	for _, tc := range []struct {
		name string
		ip   netip.Addr
	}{{"lan", lan}, {"tailscale", ts}} {
		t.Run(tc.name, func(t *testing.T) {
			if !tc.ip.IsValid() {
				t.Skipf("this machine has no %s address", tc.name)
			}

			start := func(name string) *daemontest.Instance {
				cfg := daemontest.NewConfig(t)
				cfg.PeerAddr = "0.0.0.0:0"

				return daemontest.Start(t, name, daemontest.WithConfig(cfg))
			}

			a := start("a")
			b := start("b")

			port := func(inst *daemontest.Instance) string {
				_, p, _ := net.SplitHostPort(inst.PeerAddr())

				return p
			}

			bAddr := net.JoinHostPort(tc.ip.String(), port(b))

			_, err := a.Client.Peers.AddPeer(t.Context(), &localv1.AddPeerRequest{
				Addresses: []string{bAddr},
				Id:        b.ID(),
			})
			if err != nil {
				t.Fatal(err)
			}

			res, err := b.Client.Peers.AcceptPeer(t.Context(), &localv1.AcceptPeerRequest{Id: a.ID()})
			if err != nil {
				t.Fatal(err)
			}

			if res.GetPeer().GetState() != localv1.PeerState_PEER_STATE_PAIRED {
				t.Fatalf("b sees a as %v: %s", res.GetPeer().GetState(), res.GetPeer().GetLastError())
			}

			// Each learned an interface address of the other, not
			// loopback.
			aAddr := net.JoinHostPort(tc.ip.String(), port(a))
			if !slices.Contains(findPeer(t, b, a.ID()).GetAddresses(), aAddr) {
				t.Errorf("b doesn't know a at %s: %v", aAddr, findPeer(t, b, a.ID()).GetAddresses())
			}

			if p := findPeer(t, a, b.ID()); p.GetLastAddress() != bAddr {
				t.Errorf("a reached b at %q, want %q", p.GetLastAddress(), bAddr)
			}
		})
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

func TestNormalizeAddress(t *testing.T) {
	for in, want := range map[string]string{
		"192.168.1.2":         "192.168.1.2:8486",
		"192.168.1.2:9000":    "192.168.1.2:9000",
		"host.tailnet.ts.net": "host.tailnet.ts.net:8486",
		"fd7a:115c::1":        "[fd7a:115c::1]:8486",
		"[fd7a:115c::1]":      "[fd7a:115c::1]:8486",
		"[fd7a:115c::1]:9":    "[fd7a:115c::1]:9",
		" laptop ":            "laptop:8486", //nolint:gocritic // the whitespace is the case under test
	} {
		got, err := peering.NormalizeAddress(in)
		if err != nil || got != want {
			t.Errorf("NormalizeAddress(%q) = %q, %v; want %q", in, got, err, want)
		}
	}

	for _, bad := range []string{"", "host:0", "host:99999", "host:x", "a b", "user@host", "/path"} {
		_, err := peering.NormalizeAddress(bad)
		if !errors.Is(err, peering.ErrInvalidAddress) {
			t.Errorf("NormalizeAddress(%q) = %v, want ErrInvalidAddress", bad, err)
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
