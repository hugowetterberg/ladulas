package peer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"

	"github.com/hugowetterberg/ladulas/pkg/storepb"
	"github.com/hugowetterberg/ladulas/pkg/transport"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// Sync over the peer channel (decision BI).
//
// The node terminates the peer TLS for sync as for everything else, and the
// sync process — ladulas-sync — never sees a key or makes a
// handshake. Inbound, a sync procedure from a paired machine is authorized
// here and handed to Options.Sync with the caller's identity in headers the
// node writes; outbound, the embedder hands ForwardSync a request the sync
// process made, naming the peer, and the node carries it over the paths it
// uses for everything else. Signing a handshake on the sync process's behalf
// was the rejected shortcut: the transcript hash is opaque, so a compromised
// sync process could have completed any handshake as this instance.

// SyncPrefix is the path every sync procedure is under, on the peer channel
// and on the sync process's own sockets: the ladulas.sync.* services and
// sync's admin mount.
const SyncPrefix = "/ladulas.sync."

// The headers the node writes on a sync call it hands inward. Whatever a
// caller sent under these names is removed first: the identity on a call is
// the channel's, never the caller's word (as in authorize).
const (
	// SyncPeerHeader is the calling machine's fingerprint inbound, and the
	// machine to carry the call to outbound.
	SyncPeerHeader = "Ladulas-Sync-Peer"
	// SyncNameHeader is the calling machine's name.
	SyncNameHeader = "Ladulas-Sync-Peer-Name"
	// SyncTierHeader is the calling machine's tier as this one recorded it:
	// SyncTrusted or SyncAgent.
	SyncTierHeader = "Ladulas-Sync-Tier"
	// SyncAdministersHeader is "1" when the caller may administer this
	// machine (trust.Administers), which is what admits it to sync's admin
	// mount.
	SyncAdministersHeader = "Ladulas-Sync-Administers"
)

// The tier words on SyncTierHeader.
const (
	SyncTrusted = "trusted"
	SyncAgent   = "agent"
)

// syncHeaders are every header the node owns on a sync call.
var syncHeaders = []string{
	SyncPeerHeader, SyncNameHeader, SyncTierHeader, SyncAdministersHeader,
}

// ErrRelayedOnly is a peer whose only path is a relayed tunnel, which bulk
// sync does not take: the public DERP fleet is a shared, rate-limited free
// service, and a first sync of a node_modules through it is bad citizenship
// and slow. Such a peer is unreachable for sync and reachable for approvals.
var ErrRelayedOnly = errors.New("peer: the only path is a relayed tunnel, which sync does not use")

// SyncTier is the tier word for a peer, and whether it syncs at all: every
// paired machine with a tier does, trusted or agent, and a phone is a trusted
// machine that has no sync process to answer (step 5 of the merge), which
// its calls simply say.
//
// A record paired before tiers existed syncs as an agent machine, whatever
// its flags read as, for the reason trust.Administers refuses it: an old
// mutual pairing was not a decision to hand that machine a shell, and a
// trusted machine's git hooks are applied unheld (decision BJ). Re-pairing
// into a tier is what makes it trusted.
func SyncTier(record *storepb.TrustRecord) (string, bool) {
	switch trust.TierFromWire(record.GetTier()) {
	case trust.TierTrusted, trust.TierThisAgent:
		return SyncTrusted, true
	case trust.TierPeerAgent:
		return SyncAgent, true
	case trust.TierUnspecified:
	}

	if trust.RecordTier(record) != trust.TierUnspecified {
		return SyncAgent, true
	}

	return "", false
}

// SyncPeers lists the paired machines that sync with this one.
func (n *Node) SyncPeers() []*storepb.TrustRecord {
	var out []*storepb.TrustRecord

	for _, record := range n.trust.Peers() {
		if _, ok := SyncTier(record); ok {
			out = append(out, record)
		}
	}

	return out
}

// syncHandler admits a paired machine to the embedder's sync handler, with
// its identity written into the request by the node.
func (n *Node) syncHandler(inner http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		identity := transport.PeerFrom(r.Context())
		if identity == nil {
			writeConnectError(w, r, connect.NewError(connect.CodeUnauthenticated,
				errors.New("the connection is not authenticated")))

			return
		}

		record, ok := n.trust.Peer(identity.Fingerprint)
		if !ok {
			writeConnectError(w, r, connect.NewError(connect.CodePermissionDenied,
				fmt.Errorf("%s is not a paired peer", identity.Fingerprint)))

			return
		}

		tier, ok := SyncTier(record)
		if !ok {
			writeConnectError(w, r, connect.NewError(connect.CodePermissionDenied,
				fmt.Errorf("%q was paired without a tier, and syncs nothing", record.GetName())))

			return
		}

		// A sync stream is held open for as long as the pair is up, so while
		// it is, the peer is here as surely as a collector holding a poll:
		// every surface that says whether a peer is connected reads this
		// (Node.holding). Until it did, a machine that only asks this
		// instance to approve and syncs with it all day was described as
		// "listening" by the peer table while the sync view called it
		// connected — two halves of one daemon disagreeing about one link.
		// holding also stamps the contact, which is what saw did here.
		done := n.holding(identity.Fingerprint, identity.Tunnelled)
		defer done()

		r = r.Clone(r.Context())
		for _, h := range syncHeaders {
			r.Header.Del(h)
		}

		r.Header.Set(SyncPeerHeader, record.GetFingerprint())
		r.Header.Set(SyncNameHeader, record.GetName())
		r.Header.Set(SyncTierHeader, tier)

		if trust.Administers(record) {
			r.Header.Set(SyncAdministersHeader, "1")
		}

		inner.ServeHTTP(w, r)
	})
}

type bulkKey struct{}

// bulk reports whether a call is sync's bulk traffic, which takes no relayed
// tunnel.
func bulk(ctx context.Context) bool {
	is, _ := ctx.Value(bulkKey{}).(bool)

	return is
}

// relayedCheck is how often a sync call carried over a punched tunnel looks
// again at whether the tunnel has fallen back to a relay. A sync stream lives
// for as long as the pair is up, so checking only at its start would let a
// path that degrades carry bulk through DERP for hours.
const relayedCheck = 10 * time.Second

// ForwardSync carries a request the sync process made to the paired machine
// with the given fingerprint, and writes the answer to w.
//
// The paths are tried in turn only until the request has been sent on one of
// them; after that a failure is the call's, as with ExecOn, because a second
// path would deliver part of a stream twice.
//
// The call goes out as this instance, with its identity, on behalf of
// whatever connected to the sync route: that is safe because the route is a
// unix socket for this user alone, and because only a sync procedure is
// carried. Anything else on the peer channel — signing, approvals, remote
// administration, execution — has its own door with its own checks, and
// the sync route must not be a second one that skips them.
func (n *Node) ForwardSync(w http.ResponseWriter, r *http.Request, fingerprint string) {
	if !isSync(r.URL.Path) || strings.Contains(r.URL.Path, "..") {
		writeConnectError(w, r, connect.NewError(connect.CodePermissionDenied,
			fmt.Errorf("%s is not a sync procedure, which is all the sync route carries", r.URL.Path)))

		return
	}

	record, ok := n.trust.Peer(fingerprint)
	if !ok {
		writeConnectError(w, r, connect.NewError(connect.CodeNotFound,
			fmt.Errorf("%s is not a paired peer", fingerprint)))

		return
	}

	if _, ok := SyncTier(record); !ok {
		writeConnectError(w, r, connect.NewError(connect.CodePermissionDenied,
			fmt.Errorf("%q was paired without a tier, and syncs nothing", record.GetName())))

		return
	}

	body := &onceBody{rc: r.Body}
	defer func() { _ = body.rc.Close() }()

	out := &startedWriter{ResponseWriter: w}

	ctx := context.WithValue(r.Context(), bulkKey{}, true)

	err := n.call(ctx, record, func(ctx context.Context, client *http.Client, baseURL string) error {
		if body.touched() || out.started {
			// Sent once already, on a path that then failed: not again.
			return nil
		}

		target, err := url.Parse(baseURL)
		if err != nil {
			return fmt.Errorf("peer: sync base URL: %w", err)
		}

		var failed error

		proxy := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(target)

				for _, h := range syncHeaders {
					pr.Out.Header.Del(h)
				}
			},
			Transport:     client.Transport,
			FlushInterval: -1,
			ErrorHandler: func(_ http.ResponseWriter, _ *http.Request, err error) {
				failed = err
			},
		}

		in := r.Clone(ctx)
		in.Body = body

		if r.Body == nil || r.Body == http.NoBody {
			in.Body = http.NoBody
		}

		proxy.ServeHTTP(out, in)

		if failed != nil && !out.started && !body.touched() {
			return failed
		}

		if failed != nil && !out.started {
			writeConnectError(w, r, connect.NewError(connect.CodeUnavailable, failed))
		}

		return nil
	})
	if err != nil && !out.started {
		code := connect.CodeUnavailable
		if errors.Is(err, ErrRelayedOnly) {
			code = connect.CodeFailedPrecondition
		}

		writeConnectError(w, r, connect.NewError(code, err))
	}
}

// CallSync runs fn against the sync procedures of the paired machine with the
// given fingerprint, over the paths every call takes, as this instance. It is
// how a phone's replica reaches a trusted machine (decision BL): a phone runs
// no sync process for ForwardSync to carry calls for, so its replica makes
// them itself, with the node's client.
//
// bulk marks the call as sync's bulk traffic, which takes no relayed tunnel:
// a call whose only path is relayed fails with an error that wraps
// ErrRelayedOnly, and one already riding a punched tunnel is cancelled if the
// tunnel falls back to a relay. A replica that takes only markdown passes
// false; one carrying a project in full passes true (decision BI).
//
// fn is tried on each path in turn until it succeeds, as with every call, so
// it must be safe to start again from the beginning; a sync stream is, since
// it resumes from what the replica made durable.
func (n *Node) CallSync(
	ctx context.Context, fingerprint string, bulk bool,
	fn func(ctx context.Context, client *http.Client, baseURL string) error,
) error {
	record, ok := n.trust.Peer(fingerprint)
	if !ok {
		return fmt.Errorf("peer: %s is not a paired peer", fingerprint)
	}

	if _, ok := SyncTier(record); !ok {
		return fmt.Errorf("peer: %q was paired without a tier, and syncs nothing", record.GetName())
	}

	ctx = context.WithValue(ctx, bulkKey{}, bulk)

	return n.call(ctx, record, fn)
}

// watchRelayed cancels a sync call carried over a tunnel when the tunnel
// falls back to a relay, and returns the function that stops watching.
func watchRelayed(ctx context.Context, tunnel *tunnelPath, cancel context.CancelFunc, every time.Duration) func() {
	done := make(chan struct{})

	go func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()

		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				if tunnel.snapshot().relayed {
					cancel()

					return
				}
			}
		}
	}()

	var once sync.Once

	return func() {
		once.Do(func() {
			close(done)
		})
	}
}

// onceBody is a request body that may be offered to more than one path and
// reports whether any of it was read. Close is the forwarder's, not the
// transport's: a transport closes the body of a request that failed, and the
// next path needs it.
type onceBody struct {
	rc io.ReadCloser

	mu   sync.Mutex
	read bool
}

func (b *onceBody) Read(p []byte) (int, error) {
	if b.rc == nil {
		return 0, io.EOF
	}

	n, err := b.rc.Read(p)
	if n > 0 {
		b.mu.Lock()
		b.read = true
		b.mu.Unlock()
	}

	return n, err //nolint:wrapcheck // a body's own error
}

func (b *onceBody) Close() error {
	return nil
}

func (b *onceBody) touched() bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.read
}

// startedWriter records whether an answer has begun.
type startedWriter struct {
	http.ResponseWriter

	started bool
}

func (w *startedWriter) WriteHeader(code int) {
	w.started = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *startedWriter) Write(p []byte) (int, error) {
	w.started = true

	return w.ResponseWriter.Write(p) //nolint:wrapcheck // the writer's own
}

// Unwrap lets http.ResponseController reach the flusher underneath.
func (w *startedWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// isSync reports whether a path is a sync procedure.
func isSync(path string) bool {
	return strings.HasPrefix(path, SyncPrefix)
}

// callBulkAware runs fn against a target. A sync call over a punched tunnel is
// cancelled if the tunnel falls back to a relay while it runs.
func (t target) callBulkAware(
	ctx context.Context, client *transport.Client, baseURL string,
	fn func(ctx context.Context, client *http.Client, baseURL string) error,
) error {
	if !bulk(ctx) || t.via.kind != pathTunnel {
		return fn(ctx, client.HTTP(), baseURL)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	stop := watchRelayed(ctx, t.tunnel, cancel, relayedCheck)
	defer stop()

	return fn(ctx, client.HTTP(), baseURL)
}
