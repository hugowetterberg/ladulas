// Package peering is psync's peer identity layer: the peer listener with
// mutual TLS, pairing by trust on first use, the connection loop that keeps
// peers' addresses and protocol versions current, and the operations the
// local API exposes for managing peers.
//
// The peer listener accepts any client certificate at TLS, so that a
// machine can see a pairing request from a peer it doesn't know yet.
// Authorization happens per service, on every call: PairingService is open
// to any certificate (rate limited, with a cap on pending requests), and
// PeerService requires a certificate this machine approved.
//
// Approval is mutual. The machine that adds an address pins the
// fingerprint found there, which approves the peer on that machine, and
// sends a pairing request; the other machine shows it as pending until it
// is accepted there. Once both have approved each other, they exchange
// addresses and protocol ranges with Hello on every connection.
package peering

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	"connectrpc.com/connect"
	peerv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/peer/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/gen/peer/v1/peerv1connect"
	"github.com/hugowetterberg/ladulas/internal/sync/identity"
)

// Defaults for Options.
const (
	DefaultListenAddr      = ":8486"
	DefaultMaxPending      = 16
	DefaultPendingExpiry   = 7 * 24 * time.Hour
	DefaultConnectInterval = time.Minute
	DefaultDialTimeout     = 5 * time.Second
	// MaxMessageBytes caps peer API messages. Connect has no default
	// limit.
	MaxMessageBytes = 4 << 20
	// Keepalive pings on peer connections, to notice a peer that has gone
	// to sleep.
	pingInterval = 30 * time.Second
	pingTimeout  = 15 * time.Second
	// Bounds on what a peer can make this machine store.
	maxAddresses  = 32
	maxNameLength = 64
)

// Errors returned by Service operations.
var (
	ErrFingerprintMismatch = errors.New("peer presented a different certificate than the pinned one")
	ErrSelf                = errors.New("that is this machine's own identity")
	ErrNoAddresses         = errors.New("no usable address")
	ErrUnreachable         = errors.New("no address answered")
	ErrNotPending          = errors.New("peer has no pending pairing request")
)

// Options configures a Service.
type Options struct {
	Identity *identity.Identity
	DB       *sql.DB
	Logger   *slog.Logger
	// Name is announced to peers, for display. Defaults to the host name.
	Name string
	// ListenAddr is the peer listener's address. Defaults to
	// DefaultListenAddr.
	ListenAddr string
	// Announce, if set, replaces the addresses announced to peers, which
	// otherwise are derived from the listener (see ListenAddresses).
	Announce []string
	// Protocols overrides the protocol range, for tests.
	Protocols ProtocolRange
	// Pairing limits; zero values take the defaults.
	PairingLimitPerSource RateLimit
	PairingLimitTotal     RateLimit
	MaxPending            int
	PendingExpiry         time.Duration
	// ConnectInterval is how often approved peers are contacted.
	ConnectInterval time.Duration
	DialTimeout     time.Duration
}

// Service is the peer side of a daemon.
type Service struct {
	id        *identity.Identity
	store     *Store
	logger    *slog.Logger
	name      string
	announce  []string
	protocols ProtocolRange

	maxPending      int
	pendingExpiry   time.Duration
	connectInterval time.Duration
	dialTimeout     time.Duration
	limiter         *limiter

	listener net.Listener
	server   *http.Server
	wake     chan struct{}

	// mux is the peer API; services of other subsystems are added to it
	// with HandleApproved.
	mux *http.ServeMux
	ew  *connect.ErrorWriter

	hookMu      sync.Mutex
	forgetHooks []func(id string)
	revokeHooks []func(id string)

	// contactMu serialises contacting one peer at a time, so that the
	// loop and an operation from the local API don't race.
	contactMu sync.Mutex
}

// New creates the service and binds the peer listener.
func New(ctx context.Context, opts Options) (*Service, error) {
	if opts.Identity == nil || opts.DB == nil {
		return nil, errors.New("peering: identity and database are required")
	}

	s := Service{
		id:              opts.Identity,
		store:           NewStore(opts.DB),
		logger:          opts.Logger,
		name:            sanitizeName(opts.Name),
		announce:        normalizeAll(opts.Announce),
		protocols:       opts.Protocols,
		maxPending:      opts.MaxPending,
		pendingExpiry:   opts.PendingExpiry,
		connectInterval: opts.ConnectInterval,
		dialTimeout:     opts.DialTimeout,
		limiter: newLimiter(
			orDefault(opts.PairingLimitPerSource, DefaultPairingLimitPerSource),
			orDefault(opts.PairingLimitTotal, DefaultPairingLimitTotal)),
		wake: make(chan struct{}, 1),
	}

	if s.logger == nil {
		s.logger = slog.New(slog.DiscardHandler)
	}

	if s.name == "" {
		host, _ := os.Hostname()
		s.name = sanitizeName(host)
	}

	if s.protocols == (ProtocolRange{}) {
		s.protocols = DefaultProtocols
	}

	if !s.protocols.Valid() {
		return nil, fmt.Errorf("peering: invalid protocol range %s", s.protocols)
	}

	if s.maxPending <= 0 {
		s.maxPending = DefaultMaxPending
	}

	if s.pendingExpiry <= 0 {
		s.pendingExpiry = DefaultPendingExpiry
	}

	if s.connectInterval <= 0 {
		s.connectInterval = DefaultConnectInterval
	}

	if s.dialTimeout <= 0 {
		s.dialTimeout = DefaultDialTimeout
	}

	addr := opts.ListenAddr
	if addr == "" {
		addr = DefaultListenAddr
	}

	var lc net.ListenConfig

	l, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen for peers on %q: %w", addr, err)
	}

	s.listener = l

	protocols := new(http.Protocols)
	protocols.SetHTTP2(true)

	s.server = &http.Server{
		Handler:           s.Handler(),
		TLSConfig:         s.serverTLSConfig(),
		Protocols:         protocols,
		HTTP2:             &http.HTTP2Config{SendPingTimeout: pingInterval, PingTimeout: pingTimeout},
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          slog.NewLogLogger(s.logger.Handler(), slog.LevelDebug),
	}

	return &s, nil
}

func orDefault(l, def RateLimit) RateLimit {
	if l == (RateLimit{}) {
		return def
	}

	return l
}

// ID is this machine's identity.
func (s *Service) ID() string { return s.id.ID }

// Name is the name announced to peers.
func (s *Service) Name() string { return s.name }

// Protocols is the protocol range this machine speaks.
func (s *Service) Protocols() ProtocolRange { return s.protocols }

// Addr is the address the peer listener is bound to.
func (s *Service) Addr() net.Addr { return s.listener.Addr() }

// Store gives access to the peer rows.
func (s *Service) Store() *Store { return s.store }

// Addresses lists the addresses announced to peers.
func (s *Service) Addresses() []string {
	if len(s.announce) > 0 {
		return s.announce
	}

	return ListenAddresses(s.listener.Addr())
}

func (s *Service) serverTLSConfig() *tls.Config {
	return &tls.Config{
		Certificates: []tls.Certificate{s.id.Certificate},
		// Any certificate is accepted at TLS, so that an unknown machine
		// can reach the pairing RPC. Authorization is per service, in
		// Handler.
		ClientAuth: tls.RequireAnyClientCert,
		MinVersion: tls.VersionTLS13,
		NextProtos: []string{"h2"},
	}
}

// Serve serves the peer listener and contacts approved peers until ctx is
// cancelled.
func (s *Service) Serve(ctx context.Context) error {
	errc := make(chan error, 1)

	go func() {
		errc <- s.server.ServeTLS(s.listener, "", "")
	}()

	loopDone := make(chan struct{})

	go func() {
		defer close(loopDone)

		s.loop(ctx)
	}()

	var err error

	select {
	case <-ctx.Done():
	case err = <-errc:
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	_ = s.server.Shutdown(shutdownCtx)

	<-loopDone

	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve peers: %w", err)
	}

	return nil
}

// Close stops the listener.
func (s *Service) Close() error {
	err := s.server.Close()
	if err != nil && !errors.Is(err, net.ErrClosed) {
		return fmt.Errorf("close peer listener: %w", err)
	}

	err = s.listener.Close()
	if err != nil && !errors.Is(err, net.ErrClosed) {
		return fmt.Errorf("close peer listener: %w", err)
	}

	return nil
}

// Wake makes the connection loop contact every approved peer now.
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) loop(ctx context.Context) {
	t := time.NewTicker(s.connectInterval)
	defer t.Stop()

	for {
		s.contactAll(ctx)

		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.wake:
		}
	}
}

func (s *Service) contactAll(ctx context.Context) {
	peers, err := s.store.List(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.logger.WarnContext(ctx, "list peers", "err", err)
		}

		return
	}

	for _, p := range peers {
		if !p.Approved || ctx.Err() != nil {
			continue
		}

		_, err := s.contact(ctx, p.ID)
		if err != nil && ctx.Err() == nil {
			s.logger.DebugContext(ctx, "could not reach peer",
				"peer", p.ID, "peer_name", p.Name, "err", err)
		}
	}
}

// --- Handlers --------------------------------------------------------

type callerKey struct{}

// Caller identifies the machine behind a peer API call.
type Caller struct {
	ID     string
	Remote string
}

// CallerFromContext returns the caller of a peer API handler.
func CallerFromContext(ctx context.Context) (Caller, bool) {
	c, ok := ctx.Value(callerKey{}).(Caller)

	return c, ok
}

// Handler is the peer API, each service behind its own authorization.
// The server's TLS configuration must require a client certificate.
func (s *Service) Handler() http.Handler {
	opts := []connect.HandlerOption{connect.WithReadMaxBytes(MaxMessageBytes)}
	ew := connect.NewErrorWriter(opts...)

	mux := http.NewServeMux()
	s.mux = mux
	s.ew = ew

	// Open to any certificate: this is how an unknown machine asks to
	// pair. RequestPairing rate limits and caps pending requests itself.
	path, h := peerv1connect.NewPairingServiceHandler(&pairingHandler{s}, opts...)
	mux.Handle(path, s.identify(ew, h))

	// Approved peers only, checked against the database on every call.
	path, h = peerv1connect.NewPeerServiceHandler(&peerHandler{s}, opts...)
	mux.Handle(path, s.identify(ew, s.requireApproved(ew, h)))

	return mux
}

// HandleApproved mounts another subsystem's peer service, for approved
// peers only: the caller's approval is checked against the database when
// the call starts, and its identity is in the context
// (CallerFromContext). A long-lived stream is not re-checked; register an
// OnForget hook to end the streams of a peer that is forgotten.
func (s *Service) HandleApproved(path string, h http.Handler) {
	s.mux.Handle(path, s.identify(s.ew, s.requireApproved(s.ew, h)))
}

// OnForget registers a function that is called after a peer has been
// forgotten.
func (s *Service) OnForget(fn func(id string)) {
	s.hookMu.Lock()
	defer s.hookMu.Unlock()

	s.forgetHooks = append(s.forgetHooks, fn)
}

// StreamClient returns an HTTP client for long-lived streams to one peer,
// whose certificate is pinned to the peer's ID. Unlike the client used
// for unary calls it has no overall timeout. Close its idle connections
// when done.
func (s *Service) StreamClient(id string) *http.Client {
	hc := s.httpClient(id)
	hc.Timeout = 0

	return hc
}

// BaseURL is the URL of the peer API at an address.
func BaseURL(addr string) string {
	return baseURL(addr)
}

// identify puts the caller's identity in the request context, refusing
// requests without a client certificate.
func (s *Service) identify(ew *connect.ErrorWriter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			_ = ew.Write(w, r, connect.NewError(connect.CodeUnauthenticated,
				errors.New("a client certificate is required")))

			return
		}

		c := Caller{
			ID:     identity.Fingerprint(r.TLS.PeerCertificates[0]),
			Remote: r.RemoteAddr,
		}

		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, c)))
	})
}

func (s *Service) requireApproved(ew *connect.ErrorWriter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, _ := CallerFromContext(r.Context())

		ok, err := s.store.IsApproved(r.Context(), c.ID)
		if err != nil {
			s.logger.ErrorContext(r.Context(), "check peer approval", "err", err)

			_ = ew.Write(w, r, connect.NewError(connect.CodeInternal,
				errors.New("could not check approval")))

			return
		}

		if !ok {
			_ = ew.Write(w, r, connect.NewError(connect.CodePermissionDenied,
				errors.New("this machine has not approved the caller")))

			return
		}

		next.ServeHTTP(w, r)
	})
}

type pairingHandler struct{ s *Service }

func (h *pairingHandler) RequestPairing(
	ctx context.Context, req *peerv1.RequestPairingRequest,
) (*peerv1.RequestPairingResponse, error) {
	s := h.s
	c, _ := CallerFromContext(ctx)

	source := c.Remote
	if ap, err := netip.ParseAddrPort(c.Remote); err == nil {
		source = ap.Addr().Unmap().String()
	}

	if !s.limiter.allow(source, time.Now()) {
		s.logger.WarnContext(ctx, "pairing request rate limited",
			"peer", c.ID, "remote", c.Remote)

		return nil, connect.NewError(connect.CodeResourceExhausted,
			errors.New("too many pairing requests, try again later"))
	}

	if c.ID == s.id.ID {
		return nil, connect.NewError(connect.CodeInvalidArgument, ErrSelf)
	}

	hints := normalizeAll(req.GetAddresses())

	approved, err := s.store.RecordRequest(ctx, PairingRequest{
		ID:        c.ID,
		Name:      sanitizeName(req.GetName()),
		Protocols: rangeFromProto(req.GetProtocols()),
		Hints:     hints,
		Observed:  observedAddress(c.Remote, hints),
	}, s.maxPending, s.pendingExpiry, time.Now())
	if errors.Is(err, ErrTooManyPending) {
		s.logger.WarnContext(ctx, "pairing request refused, too many pending",
			"peer", c.ID, "remote", c.Remote)

		return nil, connect.NewError(connect.CodeResourceExhausted, err)
	}

	if err != nil {
		s.logger.ErrorContext(ctx, "record pairing request", "err", err)

		return nil, connect.NewError(connect.CodeInternal,
			errors.New("could not record the request"))
	}

	status := peerv1.PairingStatus_PAIRING_STATUS_PENDING
	if approved {
		status = peerv1.PairingStatus_PAIRING_STATUS_APPROVED
	} else {
		s.logger.InfoContext(ctx, "pairing request pending",
			"peer", c.ID, "peer_name", req.GetName(), "remote", c.Remote)
	}

	return &peerv1.RequestPairingResponse{
		Status:    status,
		Name:      s.name,
		Protocols: s.protocols.proto(),
	}, nil
}

type peerHandler struct{ s *Service }

func (h *peerHandler) Hello(
	ctx context.Context, req *peerv1.HelloRequest,
) (*peerv1.HelloResponse, error) {
	s := h.s
	c, _ := CallerFromContext(ctx)

	theirs := rangeFromProto(req.GetProtocols())
	version := Negotiate(s.protocols, theirs)
	announced := normalizeAll(req.GetAddresses())

	err := s.store.RecordContact(ctx, c.ID, Contact{
		Name:      sanitizeName(req.GetName()),
		Protocols: theirs,
		Version:   version,
		Announced: announced,
		Observed:  observedAddress(c.Remote, announced),
	}, time.Now())
	if err != nil {
		s.logger.ErrorContext(ctx, "record peer contact", "err", err)

		return nil, connect.NewError(connect.CodeInternal,
			errors.New("could not record the contact"))
	}

	if version == 0 {
		s.logger.WarnContext(ctx, "peer needs an upgrade",
			"peer", c.ID, "peer_protocols", theirs.String(),
			"protocols", s.protocols.String())
	}

	return &peerv1.HelloResponse{
		Name:      s.name,
		Protocols: s.protocols.proto(),
		Version:   version,
		Addresses: s.Addresses(),
	}, nil
}

// --- Dialing ---------------------------------------------------------

// clientTLSConfig verifies the server against pinned, or, with pinned
// empty, accepts any certificate and reports its fingerprint through seen.
func (s *Service) clientTLSConfig(pinned string, seen *string) *tls.Config {
	return &tls.Config{
		Certificates: []tls.Certificate{s.id.Certificate},
		MinVersion:   tls.VersionTLS13,
		NextProtos:   []string{"h2"},
		// Peers have self-signed certificates and are pinned by
		// fingerprint instead, in VerifyConnection.
		InsecureSkipVerify: true, //nolint:gosec // verified by pinning below
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("peer presented no certificate")
			}

			got := identity.Fingerprint(cs.PeerCertificates[0])

			if seen != nil {
				*seen = got
			}

			if pinned != "" && got != pinned {
				return fmt.Errorf("%w: found %s", ErrFingerprintMismatch, identity.Format(got))
			}

			return nil
		},
	}
}

// httpClient returns a client for one peer at one address. Close its idle
// connections when done.
func (s *Service) httpClient(pinned string) *http.Client {
	protocols := new(http.Protocols)
	protocols.SetHTTP2(true)

	dialer := &net.Dialer{Timeout: s.dialTimeout}

	return &http.Client{
		Timeout: 2 * s.dialTimeout,
		Transport: &http.Transport{
			DialContext:         dialer.DialContext,
			TLSClientConfig:     s.clientTLSConfig(pinned, nil),
			TLSHandshakeTimeout: s.dialTimeout,
			Protocols:           protocols,
			HTTP2:               &http.HTTP2Config{SendPingTimeout: pingInterval, PingTimeout: pingTimeout},
		},
	}
}

func baseURL(addr string) string {
	return "https://" + addr
}

// Probe connects to the first address that answers and returns the
// fingerprint of the certificate found there, and that address.
func (s *Service) Probe(ctx context.Context, addrs []string) (id, addr string, err error) {
	addrs = normalizeAll(addrs)
	if len(addrs) == 0 {
		return "", "", ErrNoAddresses
	}

	var errs []error

	for _, a := range addrs {
		var seen string

		d := tls.Dialer{
			NetDialer: &net.Dialer{Timeout: s.dialTimeout},
			Config:    s.clientTLSConfig("", &seen),
		}

		conn, err := d.DialContext(ctx, "tcp", a)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", a, err))

			continue
		}

		_ = conn.Close()

		return seen, a, nil
	}

	return "", "", fmt.Errorf("%w: %w", ErrUnreachable, errors.Join(errs...))
}

// Add pins id, which approves the peer on this machine, stores addrs as
// the peer's addresses, and contacts the peer: with a pairing request if
// it hasn't approved this machine, or with Hello if it has. An unreachable
// peer stays approved, and is contacted again by the connection loop.
func (s *Service) Add(ctx context.Context, addrs []string, id string) (Peer, error) {
	id, err := identity.ParseID(id)
	if err != nil {
		return Peer{}, err //nolint:wrapcheck // already descriptive
	}

	if id == s.id.ID {
		return Peer{}, ErrSelf
	}

	norm := normalizeAll(addrs)
	if len(norm) == 0 {
		return Peer{}, ErrNoAddresses
	}

	err = s.store.Approve(ctx, id, norm, time.Now())
	if err != nil {
		return Peer{}, err
	}

	s.logger.InfoContext(ctx, "peer approved", "peer", id, "addresses", norm)

	return s.contact(ctx, id)
}

// Accept approves a pending pairing request and contacts the peer.
func (s *Service) Accept(ctx context.Context, id string) (Peer, error) {
	id, err := identity.ParseID(id)
	if err != nil {
		return Peer{}, err //nolint:wrapcheck // already descriptive
	}

	p, err := s.store.Get(ctx, id)
	if err != nil {
		return Peer{}, err
	}

	if p.Approved {
		return Peer{}, fmt.Errorf("%w: %s is already approved", ErrNotPending, identity.Format(id))
	}

	err = s.store.Accept(ctx, id, time.Now())
	if err != nil {
		return Peer{}, err
	}

	s.logger.InfoContext(ctx, "pairing request accepted", "peer", id, "peer_name", p.Name)

	return s.contact(ctx, id)
}

// Forget removes a peer. A peer still running with this machine approved
// will ask to pair again, which shows as a new pending request.
func (s *Service) Forget(ctx context.Context, id string) error {
	id, err := identity.ParseID(id)
	if err != nil {
		return err //nolint:wrapcheck // already descriptive
	}

	err = s.store.Forget(ctx, id)
	if err != nil {
		return err
	}

	s.logger.InfoContext(ctx, "peer forgotten", "peer", id)

	s.hookMu.Lock()
	hooks := append([]func(string){}, s.forgetHooks...)
	s.hookMu.Unlock()

	for _, fn := range hooks {
		fn(id)
	}

	return nil
}

// contact reaches an approved peer on the first address that answers with
// its pinned certificate. Hello exchanges addresses and protocol ranges;
// when the peer refuses it because it hasn't approved this machine, a
// pairing request is sent instead. Unreachable peers record the error, and
// are not an error to the caller.
func (s *Service) contact(ctx context.Context, id string) (Peer, error) {
	s.contactMu.Lock()
	defer s.contactMu.Unlock()

	p, err := s.store.Get(ctx, id)
	if err != nil {
		return Peer{}, err
	}

	if !p.Approved {
		return p, nil
	}

	var errs []error

	for _, addr := range p.DialOrder() {
		err := s.contactAt(ctx, p, addr)
		if err == nil {
			return s.store.Get(ctx, id)
		}

		errs = append(errs, fmt.Errorf("%s: %w", addr, err))

		if ctx.Err() != nil {
			break
		}
	}

	msg := "no address known"
	if len(errs) > 0 {
		msg = errors.Join(errs...).Error()
	}

	err = s.store.RecordFailure(ctx, id, msg, false)
	if err != nil {
		return Peer{}, err
	}

	return s.store.Get(ctx, id)
}

func (s *Service) contactAt(ctx context.Context, p Peer, addr string) error {
	hc := s.httpClient(p.ID)
	defer hc.CloseIdleConnections()

	peerClient := peerv1connect.NewPeerServiceClient(hc, baseURL(addr))

	err := s.hello(ctx, peerClient, p, addr)
	if err == nil {
		return nil
	}

	if connect.CodeOf(err) != connect.CodePermissionDenied {
		return err
	}

	// The peer answered with the pinned certificate but doesn't approve
	// this machine (yet, or any more): ask it to.
	pairing := peerv1connect.NewPairingServiceClient(hc, baseURL(addr))

	res, err := pairing.RequestPairing(ctx, &peerv1.RequestPairingRequest{
		Name:      s.name,
		Protocols: s.protocols.proto(),
		Addresses: s.Addresses(),
	})
	if err != nil {
		return fmt.Errorf("pairing request: %w", err)
	}

	approved := res.GetStatus() == peerv1.PairingStatus_PAIRING_STATUS_APPROVED

	err = s.store.RecordPairingResponse(ctx, p.ID, sanitizeName(res.GetName()),
		rangeFromProto(res.GetProtocols()), false, addr, time.Now())
	if err != nil {
		return err
	}

	if !approved {
		s.logger.InfoContext(ctx, "pairing request sent, waiting for the peer to accept",
			"peer", p.ID, "peer_name", res.GetName(), "address", addr)

		return nil
	}

	// The peer already approves this machine (it added this machine
	// itself, or accepted it before): say hello now rather than at the
	// next round.
	err = s.hello(ctx, peerClient, p, addr)
	if err != nil {
		s.logger.DebugContext(ctx, "hello after approved pairing request failed",
			"peer", p.ID, "err", err)
	}

	return nil
}

// hello exchanges names, protocol ranges and addresses with an approved
// peer, and records the contact.
func (s *Service) hello(
	ctx context.Context, client peerv1connect.PeerServiceClient, p Peer, addr string,
) error {
	res, err := client.Hello(ctx, &peerv1.HelloRequest{
		Name:      s.name,
		Protocols: s.protocols.proto(),
		Addresses: s.Addresses(),
	})
	if err != nil {
		return err //nolint:wrapcheck // the caller checks the code
	}

	theirs := rangeFromProto(res.GetProtocols())
	version := Negotiate(s.protocols, theirs)

	if p.State() != StatePaired {
		s.logger.InfoContext(ctx, "peer paired",
			"peer", p.ID, "peer_name", res.GetName(), "address", addr)
	}

	if version == 0 {
		s.logger.WarnContext(ctx, "peer needs an upgrade",
			"peer", p.ID, "peer_protocols", theirs.String(),
			"protocols", s.protocols.String())
	}

	return s.store.RecordContact(ctx, p.ID, Contact{
		Name:      sanitizeName(res.GetName()),
		Protocols: theirs,
		Version:   version,
		Announced: normalizeAll(res.GetAddresses()),
		Dialed:    addr,
	}, time.Now())
}

// sanitizeName keeps a peer's display name printable and short.
func sanitizeName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == unicode.ReplacementChar {
			return -1
		}

		return r
	}, name)

	name = strings.TrimSpace(name)

	if r := []rune(name); len(r) > maxNameLength {
		name = string(r[:maxNameLength])
	}

	return name
}
