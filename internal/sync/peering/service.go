// Package peering is sync's view of its peers: which machines this one syncs
// with, how to reach them, and who is calling.
//
// It was psync's peer identity layer — a listener with mutual TLS, pairing by
// trust on first use, an address book and a connection loop that kept it
// current. Decision BI took all of that away. A machine is its Ladulås
// identity to sync as to everything else, held by ladulasd, which terminates
// the peer TLS; so this package speaks no TLS and holds no key. ladulasd tells
// it whom this machine syncs with (Route.Watch: every paired machine with a
// tier), authorizes a peer's call before handing it in with the caller's
// identity in headers, and carries this machine's calls out (Route.Transport).
//
// What is left of psync's design is the peer row, kept as a cache of what
// ladulasd says plus what Hello learned (the protocol range, and whether the
// peer runs sync at all), and the protocol negotiation. Peer state stays
// psync's: a peer is paired once both sides have said Hello, which a paired
// phone with no sync process never does, so the engines leave it alone.
package peering

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	"connectrpc.com/connect"

	"github.com/hugowetterberg/ladulas/pkg/peer"
	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1/peerv1connect"
)

// Defaults for Options.
const (
	DefaultConnectInterval = time.Minute
	DefaultDialTimeout     = 10 * time.Second
	// MaxMessageBytes caps peer API messages. Connect has no default
	// limit.
	MaxMessageBytes = 4 << 20
	// RouteAddress is the one address every peer has: the route through
	// ladulasd. The engines still dial "each address in turn"; there is one.
	RouteAddress = "ladulasd"
	// watchRetry is how long to wait before asking ladulasd again after the
	// route failed, as it does while ladulasd restarts.
	watchRetry = 2 * time.Second
	// Bounds on what a peer can make this machine store.
	maxNameLength = 64
)

// Errors returned by Service operations.
var (
	// ErrPairedByLadulas answers the psync operations that Ladulås's pairing
	// replaced.
	ErrPairedByLadulas = errors.New(
		"sync pairs no machines of its own: it syncs with the machines " +
			"Ladulås is paired with (ladulas pair, ladulas peers remove)")
	ErrSelf = errors.New("that is this machine's own identity")
)

// Machine is a machine as ladulasd describes it to sync.
type Machine struct {
	ID   string
	Name string
	// Trusted is a trusted machine, as this one recorded it at pairing; an
	// agent machine otherwise (decision BF). For the view's Self, it is
	// whether this machine is a trusted one, read from its own pairings,
	// and false when they do not say (decision BM).
	Trusted bool
	// Administers is a machine that may administer this one, which admits
	// it to sync's admin mount.
	Administers bool
}

// View is whom this machine syncs with.
type View struct {
	// Sealed is a store nobody has unlocked: there are no peers to reach,
	// and nothing is known about them that was not known before.
	Sealed bool
	Self   Machine
	Peers  []Machine
}

// Route is how sync reaches its peers.
type Route interface {
	// Watch calls fn with the view now and on every change, until ctx is
	// done or the route fails.
	Watch(ctx context.Context, fn func(View)) error
	// Transport carries a request to the peer with the given ID, whatever
	// host its URL names.
	Transport(id string) http.RoundTripper
}

// Options configures a Service.
type Options struct {
	DB     *sql.DB
	Logger *slog.Logger
	// Route is ladulasd's, or a test's. Required.
	Route Route
	// Self is this machine, as the route first described it. Required:
	// rule changes are versioned under its ID.
	Self Machine
	// Listener is where peer calls arrive from ladulasd. The service serves
	// it and closes it. Required.
	Listener net.Listener
	// Protocols overrides the protocol range, for tests.
	Protocols ProtocolRange
	// ConnectInterval is how often paired machines are said Hello to.
	ConnectInterval time.Duration
	DialTimeout     time.Duration
}

// Service is the peer side of a sync daemon.
type Service struct {
	self      Machine
	store     *Store
	logger    *slog.Logger
	route     Route
	protocols ProtocolRange

	connectInterval time.Duration
	dialTimeout     time.Duration

	listener net.Listener
	server   *http.Server
	wake     chan struct{}

	// mux is the peer API; services of other subsystems are added to it
	// with HandleApproved.
	mux *http.ServeMux
	ew  *connect.ErrorWriter

	mu          sync.Mutex
	sealed      bool
	selfTrusted bool

	hookMu      sync.Mutex
	forgetHooks []func(id string)
	revokeHooks []func(id string)

	// contactMu serialises contacting one peer at a time, so that the
	// loop and an operation from the local API don't race.
	contactMu sync.Mutex
}

// New creates the service.
func New(_ context.Context, opts Options) (*Service, error) {
	if opts.DB == nil || opts.Route == nil || opts.Listener == nil || opts.Self.ID == "" {
		return nil, errors.New("peering: database, route, listener and self are required")
	}

	s := Service{
		self:            opts.Self,
		selfTrusted:     opts.Self.Trusted,
		store:           NewStore(opts.DB),
		logger:          opts.Logger,
		route:           opts.Route,
		protocols:       opts.Protocols,
		connectInterval: opts.ConnectInterval,
		dialTimeout:     opts.DialTimeout,
		listener:        opts.Listener,
		wake:            make(chan struct{}, 1),
	}

	s.self.Name = sanitizeName(s.self.Name)

	if s.logger == nil {
		s.logger = slog.New(slog.DiscardHandler)
	}

	if s.protocols == (ProtocolRange{}) {
		s.protocols = DefaultProtocols
	}

	if !s.protocols.Valid() {
		return nil, fmt.Errorf("peering: invalid protocol range %s", s.protocols)
	}

	if s.connectInterval <= 0 {
		s.connectInterval = DefaultConnectInterval
	}

	if s.dialTimeout <= 0 {
		s.dialTimeout = DefaultDialTimeout
	}

	var protocols http.Protocols

	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)

	s.server = &http.Server{
		Handler:           s.Handler(),
		Protocols:         &protocols,
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          slog.NewLogLogger(s.logger.Handler(), slog.LevelDebug),
	}

	return &s, nil
}

// ID is this machine's identity: its Ladulås fingerprint.
func (s *Service) ID() string {
	return s.self.ID
}

// Name is this machine's name.
func (s *Service) Name() string {
	return s.self.Name
}

// Protocols is the protocol range this machine speaks.
func (s *Service) Protocols() ProtocolRange {
	return s.protocols
}

// Addr is where peer calls arrive from ladulasd.
func (s *Service) Addr() net.Addr {
	return s.listener.Addr()
}

// Store gives access to the peer rows.
func (s *Service) Store() *Store {
	return s.store
}

// SelfTrusted reports whether this machine is a trusted machine, as
// ladulasd last read it from the pairings; false for an agent machine and
// for one whose pairings do not say. It decides whether the CLI is a person
// (decision BM).
func (s *Service) SelfTrusted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.selfTrusted
}

// Sealed reports whether ladulasd last said its store was sealed.
func (s *Service) Sealed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.sealed
}

// Serve serves the peer socket, follows the route and says Hello to paired
// machines until ctx is cancelled.
func (s *Service) Serve(ctx context.Context) error {
	errc := make(chan error, 1)

	go func() {
		errc <- s.server.Serve(s.listener)
	}()

	var loops sync.WaitGroup

	loops.Go(func() {
		s.follow(ctx)
	})

	loops.Go(func() {
		s.loop(ctx)
	})

	var err error

	select {
	case <-ctx.Done():
	case err = <-errc:
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	_ = s.server.Shutdown(shutdownCtx)

	loops.Wait()

	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve peers: %w", err)
	}

	return nil
}

// Close stops the listener, served or not: a daemon opened and closed
// without serving must not leave its socket bound.
func (s *Service) Close() error {
	err := s.server.Close()
	if err != nil && !errors.Is(err, net.ErrClosed) {
		return fmt.Errorf("close peer socket: %w", err)
	}

	err = s.listener.Close()
	if err != nil && !errors.Is(err, net.ErrClosed) {
		return fmt.Errorf("close peer socket: %w", err)
	}

	return nil
}

// Wake makes the connection loop contact every paired machine now.
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// follow keeps the peer rows in step with ladulasd's pairings.
func (s *Service) follow(ctx context.Context) {
	for ctx.Err() == nil {
		err := s.route.Watch(ctx, func(v View) {
			s.apply(ctx, v)
		})
		if err != nil && ctx.Err() == nil {
			s.logger.DebugContext(ctx, "the sync route failed", "err", err)
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(watchRetry):
		}
	}
}

// apply writes a view into the peer rows. A sealed view changes nothing but
// the flag: the rows of a peer are the anchors of its watermarks and rule
// cursors, and forgetting every peer at each seal would make every unlock a
// first sync.
func (s *Service) apply(ctx context.Context, v View) {
	s.mu.Lock()
	was := s.sealed
	s.sealed = v.Sealed
	s.mu.Unlock()

	if v.Sealed {
		if !was {
			s.logger.InfoContext(ctx, "the store is sealed: sync waits for the unlock")
		}

		return
	}

	if v.Self.ID != "" && v.Self.ID != s.self.ID {
		s.logger.ErrorContext(ctx, "ladulasd names a different identity than the one sync opened with; "+
			"run `ladulas child restart sync`", "opened_as", s.self.ID, "now", v.Self.ID)

		return
	}

	s.mu.Lock()
	s.selfTrusted = v.Self.Trusted
	s.mu.Unlock()

	listed := make([]Machine, 0, len(v.Peers))

	for _, m := range v.Peers {
		if m.ID == "" || m.ID == s.self.ID {
			continue
		}

		m.Name = sanitizeName(m.Name)
		listed = append(listed, m)
	}

	admins, err := s.store.admins(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "read the admin grants", "err", err)
		}

		return
	}

	removed, err := s.store.Reconcile(ctx, listed, time.Now())
	if err != nil {
		if ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "record the paired machines", "err", err)
		}

		return
	}

	for _, id := range removed {
		s.logger.InfoContext(ctx, "machine unpaired: no longer synced with", "peer", id)
		s.forgotten(id)
	}

	for _, m := range listed {
		if admins[m.ID] && !m.Administers {
			s.revoked(m.ID)
		}
	}

	if was {
		s.logger.InfoContext(ctx, "the store is unlocked: sync resumes")
	}

	s.Wake()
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
	if s.Sealed() {
		return
	}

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

// Caller identifies the machine behind a peer API call, as ladulasd wrote it.
type Caller struct {
	ID   string
	Name string
	// Trusted is a trusted machine; false is an agent machine.
	Trusted bool
	// Administers may administer this machine.
	Administers bool
	// Remote is how the call arrived, for logs.
	Remote string
}

// CallerFromContext returns the caller of a peer API handler.
func CallerFromContext(ctx context.Context) (Caller, bool) {
	c, ok := ctx.Value(callerKey{}).(Caller)

	return c, ok
}

// WithCaller is a context carrying a caller, for tests of handlers.
func WithCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

// Handler is the peer API, each service behind its own authorization.
func (s *Service) Handler() http.Handler {
	opts := []connect.HandlerOption{connect.WithReadMaxBytes(MaxMessageBytes)}
	ew := connect.NewErrorWriter(opts...)

	mux := http.NewServeMux()
	s.mux = mux
	s.ew = ew

	path, h := peerv1connect.NewPeerServiceHandler(&peerHandler{s}, opts...)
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
// forgotten: unpaired in Ladulås.
func (s *Service) OnForget(fn func(id string)) {
	s.hookMu.Lock()
	defer s.hookMu.Unlock()

	s.forgetHooks = append(s.forgetHooks, fn)
}

func (s *Service) forgotten(id string) {
	s.hookMu.Lock()
	hooks := append([]func(string){}, s.forgetHooks...)
	s.hookMu.Unlock()

	for _, fn := range hooks {
		fn(id)
	}
}

// StreamClient returns an HTTP client for long-lived streams to one peer,
// through ladulasd. Unlike the client used for unary calls it has no
// overall timeout.
func (s *Service) StreamClient(id string) *http.Client {
	return &http.Client{Transport: s.route.Transport(id)}
}

// BaseURL is the URL of the peer API at an address, which is always
// RouteAddress: the host is not where the call goes, the route is.
func BaseURL(_ string) string {
	return "http://" + RouteAddress
}

// identify puts the caller's identity, as ladulasd wrote it, in the request
// context, refusing a request without one.
//
// The headers are trusted because ladulasd is the only thing that connects to
// the peer socket: it is this user's alone (0600, the uid checked per
// connection), and ladulasd removes whatever a peer sent under these names
// before writing its own. A process running as this user could forge them,
// and could equally run git or read the trees directly; the same-uid
// boundary is the one psync's local API always had.
func (s *Service) identify(ew *connect.ErrorWriter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(peer.SyncPeerHeader)
		if id == "" {
			_ = ew.Write(w, r, connect.NewError(connect.CodeUnauthenticated,
				errors.New("the call did not come through ladulasd")))

			return
		}

		c := Caller{
			ID:          id,
			Name:        sanitizeName(r.Header.Get(peer.SyncNameHeader)),
			Trusted:     r.Header.Get(peer.SyncTierHeader) == peer.SyncTrusted,
			Administers: r.Header.Get(peer.SyncAdministersHeader) == "1",
			Remote:      RouteAddress,
		}

		next.ServeHTTP(w, r.WithContext(WithCaller(r.Context(), c)))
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
			_ = ew.Write(w, r, connect.NewError(connect.CodeUnavailable,
				errors.New("this machine has not caught up with the pairing yet")))

			return
		}

		next.ServeHTTP(w, r)
	})
}

type peerHandler struct{ s *Service }

func (h *peerHandler) Hello(
	ctx context.Context, req *peerv1.HelloRequest,
) (*peerv1.HelloResponse, error) {
	s := h.s
	c, _ := CallerFromContext(ctx)

	theirs := rangeFromProto(req.GetProtocols())
	version := Negotiate(s.protocols, theirs)

	err := s.store.RecordContact(ctx, c.ID, Contact{
		Name:      sanitizeName(req.GetName()),
		Protocols: theirs,
		Version:   version,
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
		Name:      s.self.Name,
		Protocols: s.protocols.proto(),
		Version:   version,
	}, nil
}

// --- Operations ------------------------------------------------------

// Forget is refused: unpairing is Ladulås's, and sync follows it.
func (s *Service) Forget(context.Context, string) error {
	return ErrPairedByLadulas
}

// contact says Hello to a paired machine through ladulasd. A failure is
// recorded on the row and is not an error to the caller.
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

	ctx, cancel := context.WithTimeout(ctx, s.dialTimeout)
	defer cancel()

	client := peerv1connect.NewPeerServiceClient(s.StreamClient(id), BaseURL(RouteAddress))

	err = s.hello(ctx, client, p)
	if err == nil {
		return s.store.Get(ctx, id)
	}

	refused := connect.CodeOf(err) == connect.CodeUnimplemented

	err = s.store.RecordFailure(context.WithoutCancel(ctx), id, describeFailure(err), refused)
	if err != nil {
		return Peer{}, err
	}

	return s.store.Get(context.WithoutCancel(ctx), id)
}

// describeFailure says why a peer could not be reached, in the words of the
// two cases worth recognising.
func describeFailure(err error) string {
	if connect.CodeOf(err) == connect.CodeUnimplemented {
		return "the machine runs no ladulas-sync"
	}

	return err.Error()
}

// hello exchanges names and protocol ranges with a paired machine, and
// records the contact.
func (s *Service) hello(
	ctx context.Context, client peerv1connect.PeerServiceClient, p Peer,
) error {
	res, err := client.Hello(ctx, &peerv1.HelloRequest{
		Name:      s.self.Name,
		Protocols: s.protocols.proto(),
	})
	if err != nil {
		return err //nolint:wrapcheck // the caller checks the code
	}

	theirs := rangeFromProto(res.GetProtocols())
	version := Negotiate(s.protocols, theirs)

	if p.State() != StatePaired {
		s.logger.InfoContext(ctx, "syncing with", "peer", p.ID, "peer_name", res.GetName())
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
		Dialed:    RouteAddress,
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

// afterRetry is the pause before asking ladulasd again.
func afterRetry() <-chan time.Time {
	return time.After(watchRetry)
}
