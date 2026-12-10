package daemontest

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/pkg/peer"
)

// The mesh stands in for ladulasd in tests (decision BI): it says whom each
// daemon syncs with, and carries their calls to one another over HTTP/2
// without TLS on loopback, writing the caller's identity the way ladulasd
// does. Pairing an instance is a call on the mesh rather than psync's old
// probe, add and accept.

// mesh is shared by every instance in the test process. Instances are
// distinguished by an ID derived from their state directory, which is unique
// to a test, and pair only when a test says so.
var mesh = newMeshState()

// link is what a machine recorded about a peer at pairing.
type link struct {
	trusted     bool
	administers bool
}

type meshState struct {
	mu      sync.Mutex
	names   map[string]string
	addrs   map[string]string
	links   map[string]map[string]link // owner -> peer -> link
	changed chan struct{}
}

func newMeshState() *meshState {
	return &meshState{
		names:   map[string]string{},
		addrs:   map[string]string{},
		links:   map[string]map[string]link{},
		changed: make(chan struct{}),
	}
}

// idFor is a stable test identity for a state directory, shaped like a
// Ladulås fingerprint, so that a restarted instance is the same machine.
func idFor(stateDir string) string {
	sum := sha256.Sum256([]byte(stateDir))

	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

func (m *meshState) register(id, name, addr string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.names[id] = name
	m.addrs[id] = addr
	m.notifyLocked()
}

func (m *meshState) notifyLocked() {
	close(m.changed)
	m.changed = make(chan struct{})
}

func (m *meshState) setLink(owner, peerID string, l link) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.links[owner] == nil {
		m.links[owner] = map[string]link{}
	}

	m.links[owner][peerID] = l
	m.notifyLocked()
}

func (m *meshState) dropLink(owner, peerID string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	delete(m.links[owner], peerID)
	m.notifyLocked()
}

func (m *meshState) view(self string) (peering.View, <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()

	v := peering.View{Self: peering.Machine{ID: self, Name: m.names[self]}}

	// This machine is a trusted one when every machine paired with it
	// recorded it as one, and at least one is (decision BM): ladulasd reads
	// it from its own pairings, which the mesh keeps per machine.
	for owner, links := range m.links {
		l, ok := links[self]
		if !ok || owner == self {
			continue
		}

		if !l.trusted {
			v.Self.Trusted = false

			break
		}

		v.Self.Trusted = true
	}

	for id, l := range m.links[self] {
		v.Peers = append(v.Peers, peering.Machine{
			ID: id, Name: m.names[id], Trusted: l.trusted, Administers: l.administers,
		})
	}

	return v, m.changed
}

// route is one instance's view of the mesh.
type route struct {
	self string
}

func (r route) Watch(ctx context.Context, fn func(peering.View)) error {
	for {
		v, changed := mesh.view(r.self)
		fn(v)

		select {
		case <-ctx.Done():
			return nil
		case <-changed:
		}
	}
}

func (r route) Transport(target string) http.RoundTripper {
	var protocols http.Protocols

	protocols.SetUnencryptedHTTP2(true)

	next := &http.Transport{
		Protocols: &protocols,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			mesh.mu.Lock()
			addr, ok := mesh.addrs[target]
			mesh.mu.Unlock()

			if !ok {
				return nil, fmt.Errorf("mesh: %s is not running", target)
			}

			var d net.Dialer

			return d.DialContext(ctx, "tcp", addr) //nolint:wrapcheck // a test dial
		},
	}

	return meshTransport{next: next, self: r.self, target: target}
}

type meshTransport struct {
	next   http.RoundTripper
	self   string
	target string
}

// RoundTrip refuses a call between machines that are not paired, as the peer
// channel would, and otherwise writes the caller's identity as the target
// recorded it.
func (t meshTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	mesh.mu.Lock()
	l, paired := mesh.links[t.target][t.self]
	name := mesh.names[t.self]
	mesh.mu.Unlock()

	if !paired {
		return nil, fmt.Errorf("mesh: %s has not paired with %s", t.target, t.self)
	}

	req = req.Clone(req.Context())
	req.Header.Set(peer.SyncPeerHeader, t.self)
	req.Header.Set(peer.SyncNameHeader, name)

	tier := peer.SyncAgent
	if l.trusted {
		tier = peer.SyncTrusted
	}

	req.Header.Set(peer.SyncTierHeader, tier)

	if l.administers {
		req.Header.Set(peer.SyncAdministersHeader, "1")
	}

	return t.next.RoundTrip(req) //nolint:wrapcheck // the transport's own
}

// Pair pairs a and b as two trusted machines, the way Ladulås would, and
// waits until each has said Hello to the other. It fails the test unless
// both end up paired.
func Pair(tb testing.TB, a, b *Instance) {
	tb.Helper()

	mesh.setLink(a.ID(), b.ID(), link{trusted: true})
	mesh.setLink(b.ID(), a.ID(), link{trusted: true})

	waitPaired(tb, a, b)
	waitPaired(tb, b, a)
}

// PairAgent pairs trusted with agent, an agent machine: trusted records agent
// as one, and agent records trusted as a trusted machine that may administer
// it.
func PairAgent(tb testing.TB, trusted, agent *Instance) {
	tb.Helper()

	mesh.setLink(trusted.ID(), agent.ID(), link{trusted: false})
	mesh.setLink(agent.ID(), trusted.ID(), link{trusted: true, administers: true})

	waitPaired(tb, trusted, agent)
	waitPaired(tb, agent, trusted)
}

// Administers says whether by may administer on, as a trusted machine paired
// with its tier may, and waits until on has recorded it.
func Administers(tb testing.TB, on, by *Instance, may bool) {
	tb.Helper()

	mesh.mu.Lock()
	l := mesh.links[on.ID()][by.ID()]
	mesh.mu.Unlock()

	l.administers = may
	mesh.setLink(on.ID(), by.ID(), l)

	waitFor(tb, func() bool {
		p, err := on.Daemon.Peers().Store().Get(tb.Context(), by.ID())

		return err == nil && p.Admin == may
	}, "%s to record whether %s administers it", on.Name, by.Name)
}

// Unpair removes the pairing on both sides, the way removing a peer in
// Ladulås would.
func Unpair(tb testing.TB, a, b *Instance) {
	tb.Helper()

	mesh.dropLink(a.ID(), b.ID())
	mesh.dropLink(b.ID(), a.ID())
}

func waitPaired(tb testing.TB, a, b *Instance) {
	tb.Helper()

	waitFor(tb, func() bool {
		res, err := a.Client.Peers.ListPeers(tb.Context(), &localv1.ListPeersRequest{})
		if err != nil {
			return false
		}

		for _, p := range res.GetPeers() {
			if p.GetId() == b.ID() && p.GetState() == localv1.PeerState_PEER_STATE_PAIRED {
				return true
			}
		}

		a.Daemon.Peers().Wake()

		return false
	}, "%s to see %s as paired", a.Name, b.Name)
}

func waitFor(tb testing.TB, ok func() bool, format string, args ...any) {
	tb.Helper()

	deadline := time.Now().Add(15 * time.Second)

	for !ok() {
		if time.Now().After(deadline) {
			tb.Fatalf("timed out waiting for "+format, args...)
		}

		time.Sleep(20 * time.Millisecond)
	}
}

// Phone stands in for a paired phone, which runs no sync daemon, never
// listens and syncs as a read-only replica (decision BL): the trusted
// machine records it as a trusted machine, and Call carries a replica's
// calls to that machine as the phone, the way the phone's own node would.
type Phone struct {
	ID     string
	Name   string
	target string
}

// PairPhone pairs a phone with trusted. Nothing waits for a Hello: a phone
// never answers one.
func PairPhone(tb testing.TB, trusted *Instance, name string) *Phone {
	tb.Helper()

	id := idFor(tb.TempDir())

	mesh.mu.Lock()
	mesh.names[id] = name
	mesh.mu.Unlock()

	mesh.setLink(trusted.ID(), id, link{trusted: true})

	return &Phone{ID: id, Name: name, target: trusted.ID()}
}

// Call runs fn against the trusted machine's sync procedures as the phone.
// bulk is accepted and ignored: the mesh has no relayed path.
func (p *Phone) Call(
	ctx context.Context, _ bool,
	fn func(ctx context.Context, client *http.Client, baseURL string) error,
) error {
	client := &http.Client{Transport: route{self: p.ID}.Transport(p.target)}
	defer client.CloseIdleConnections()

	return fn(ctx, client, peering.BaseURL(peering.RouteAddress))
}
