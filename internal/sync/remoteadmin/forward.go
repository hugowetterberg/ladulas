package remoteadmin

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"connectrpc.com/connect"
	"github.com/hugowetterberg/ladulas/internal/sync/identity"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
)

// Forwarder sends local API calls that name a peer in the Header, or the
// LegacyHeader, on to that peer's admin mount.
type Forwarder struct {
	peers  *peering.Service
	logger *slog.Logger
	ew     *connect.ErrorWriter
}

// NewForwarder creates the forwarder.
func NewForwarder(peers *peering.Service, logger *slog.Logger) *Forwarder {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	return &Forwarder{peers: peers, logger: logger, ew: connect.NewErrorWriter()}
}

// Wrap returns local with forwarding in front of it. Wrap only the
// handler of the local socket: a handler reachable from a peer must never
// forward, or forwarding would no longer be a single hop.
func (f *Forwarder) Wrap(local http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target, err := TargetOf(r.Header)
		if err != nil {
			_ = f.ew.Write(w, r, connect.NewError(connect.CodeInvalidArgument, err))

			return
		}

		if target == "" {
			local.ServeHTTP(w, r)

			return
		}

		err = f.forward(w, r, target)
		if err != nil {
			_ = f.ew.Write(w, r, err)
		}
	})
}

// hopHeaders are not passed on, in either direction.
var hopHeaders = []string{
	"Connection", "Keep-Alive", "Proxy-Connection", "Te", "Trailer",
	"Transfer-Encoding", "Upgrade", "Content-Length", "Host", Header, LegacyHeader,
}

func copyHeaders(dst, src http.Header) {
	for k, vs := range src {
		dst[k] = append([]string(nil), vs...)
	}

	for _, h := range hopHeaders {
		dst.Del(h)
	}
}

// forward sends the call to the peer and relays the response. It returns
// an error, to be written to the caller, only before any of the response
// has been written.
func (f *Forwarder) forward(w http.ResponseWriter, r *http.Request, target string) error {
	ctx := r.Context()
	procedure := r.URL.Path

	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc") {
		return connect.NewError(connect.CodeUnimplemented,
			errors.New("remote admin forwards the Connect protocol only"))
	}

	id, err := identity.ParseID(target)
	if err != nil {
		return connect.NewError(connect.CodeInvalidArgument, err)
	}

	p, err := f.peers.Store().Get(ctx, id)
	if errors.Is(err, peering.ErrUnknownPeer) {
		return connect.NewError(connect.CodeNotFound, err)
	}

	if err != nil {
		return connect.NewError(connect.CodeInternal, err)
	}

	if p.State() != peering.StatePaired {
		return connect.NewError(connect.CodeFailedPrecondition,
			fmt.Errorf("%s is not paired with this machine", identity.Format(id)))
	}

	if p.ProtocolVersion < MinProtocol {
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
			"%s needs an upgrade: remote admin needs peer protocol v%d, and the peer speaks %s",
			identity.Format(id), MinProtocol, p.Protocols))
	}

	// Unary and server-streaming calls send one request message, so the
	// body is small and bounded; holding it lets every address be tried.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxMessageBytes+5))
	if err != nil {
		return connect.NewError(connect.CodeResourceExhausted,
			fmt.Errorf("read request: %w", err))
	}

	hc := f.peers.StreamClient(id)
	defer hc.CloseIdleConnections()

	var errs []error

	for _, addr := range p.DialOrder() {
		u := peering.BaseURL(addr) + PathPrefix + procedure
		if r.URL.RawQuery != "" {
			u += "?" + r.URL.RawQuery
		}

		//nolint:gosec // the target is a paired peer, not a caller-chosen host.
		out, err := http.NewRequestWithContext(ctx, r.Method, u, bytes.NewReader(body))
		if err != nil {
			return connect.NewError(connect.CodeInternal, err)
		}

		copyHeaders(out.Header, r.Header)

		// Safe to use this daemon's peer identity for the caller: the
		// caller reached the unix socket, which only this user can
		// open (0600 in a 0700 directory), and this user already holds
		// the identity's private key in the state directory, so acting
		// with it grants them nothing they lack. The peer authorizes
		// the call itself, against its admin grant for this machine,
		// on every call, and refuses what is only ever done locally.
		// Calls that arrive from peers never reach this forwarder (it
		// wraps the local socket only), so forwarding is a single hop.
		res, err := hc.Do(out) //nolint:gosec // the target is a paired peer, not a caller-chosen host.
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", addr, err))

			if ctx.Err() != nil {
				break
			}

			continue
		}

		defer func() { _ = res.Body.Close() }()

		f.relay(w, res)

		return nil
	}

	return connect.NewError(connect.CodeUnavailable, fmt.Errorf(
		"could not reach %s: %w", identity.Format(id), errors.Join(errs...)))
}

// relay copies the peer's response to the caller as it arrives, so that
// a server stream reaches the caller message by message.
func (f *Forwarder) relay(w http.ResponseWriter, res *http.Response) {
	copyHeaders(w.Header(), res.Header)
	w.WriteHeader(res.StatusCode)

	rc := http.NewResponseController(w)
	buf := make([]byte, 32<<10)

	for {
		n, err := res.Body.Read(buf)
		if n > 0 {
			_, werr := w.Write(buf[:n])
			if werr != nil {
				return
			}

			_ = rc.Flush()
		}

		if err != nil {
			if !errors.Is(err, io.EOF) {
				f.logger.Debug("forwarded response ended early", "err", err)
			}

			return
		}
	}
}
