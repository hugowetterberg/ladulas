package child

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"connectrpc.com/connect"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
)

// Link is a child's end of its channel to ladulasd: the health it reports,
// the calls it makes to ladulasd and the calls ladulasd makes to it.
type Link struct {
	name    string
	version string
	ch      *Channel
	log     *slog.Logger

	mu      sync.Mutex
	health  *ladulasv1.ChildHealth
	changed chan struct{}

	shutdown     chan struct{}
	shutdownOnce sync.Once
}

// LinkOptions configure Attach.
type LinkOptions struct {
	// Name is which child this is: "sync" or "broker".
	Name string
	// Version is this binary's, which the parent checks against its own.
	Version string
	Logger  *slog.Logger
}

// Attach runs the child's end of a channel over r and w, and serves
// ChildService on it until the channel closes. The child starts out
// CHILD_STARTING.
func Attach(r io.Reader, w io.Writer, opts LinkOptions) (*Link, error) {
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}

	ch, err := Open(r, w, false, log)
	if err != nil {
		return nil, err
	}

	l := &Link{
		name:     opts.Name,
		version:  opts.Version,
		ch:       ch,
		log:      log,
		health:   &ladulasv1.ChildHealth{State: ladulasv1.ChildState_CHILD_STARTING},
		changed:  make(chan struct{}),
		shutdown: make(chan struct{}),
	}

	mux := http.NewServeMux()
	mux.Handle(ladulasv1connect.NewChildServiceHandler(childService{link: l}))

	go func() {
		err := ch.Serve(context.Background(), TagSupervise, mux, nil)
		if err != nil {
			log.Warn("the supervision channel stopped", "err", err)
		}
	}()

	// A parent that goes away is a request to stop: nothing is left to
	// route the child's calls, or to answer them.
	go func() {
		<-ch.Done()
		l.requestShutdown()
	}()

	return l, nil
}

// SignalContext is ctx, cancelled by SIGTERM or an interrupt: systemd
// stops the whole unit with SIGTERM, children included, and a terminal's ^C
// reaches the whole process group, and either is a shutdown, as ladulasd's
// own request is.
func SignalContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
}

// Report sets the health the parent sees.
func (l *Link) Report(state ladulasv1.ChildState, reason string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.health.GetState() == state && l.health.GetReason() == reason {
		return
	}

	l.health = &ladulasv1.ChildHealth{State: state, Reason: reason}

	close(l.changed)
	l.changed = make(chan struct{})
}

// Health is what the child last reported, and a channel closed at the next
// change.
func (l *Link) Health() (*ladulasv1.ChildHealth, <-chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.health, l.changed
}

// Listener is where ladulasd's calls to this child's own services arrive.
func (l *Link) Listener() net.Listener {
	return l.ch.Listener(TagCalls)
}

// Transport carries this child's calls to ladulasd.
func (l *Link) Transport() *http.Transport {
	return l.ch.Transport(TagCalls)
}

// Serve serves handler to ladulasd's calls until ctx is done or the
// channel closes, speaking what the channel's transports speak.
func (l *Link) Serve(ctx context.Context, handler http.Handler) error {
	return l.ch.Serve(ctx, TagCalls, handler, nil)
}

// ShutdownRequested is closed when ladulasd asks the child to stop, or the
// channel to it is gone.
func (l *Link) ShutdownRequested() <-chan struct{} {
	return l.shutdown
}

// Context is ctx, cancelled when ShutdownRequested is closed.
func (l *Link) Context(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)

	go func() {
		select {
		case <-l.shutdown:
			cancel()
		case <-ctx.Done():
		}
	}()

	return ctx, cancel
}

func (l *Link) requestShutdown() {
	l.shutdownOnce.Do(func() {
		close(l.shutdown)
	})
}

// Close closes the channel.
func (l *Link) Close() error {
	return l.ch.Close()
}

// Block reports a state restarting cannot fix and waits for ladulasd to
// stop the child, or for ctx. It returns err, so that a child's run ends
// with the reason it was blocked.
func (l *Link) Block(ctx context.Context, err error, reason string) error {
	l.Report(ladulasv1.ChildState_CHILD_BLOCKED, reason)

	select {
	case <-l.shutdown:
	case <-ctx.Done():
	}

	return &BlockedError{Reason: reason, Err: err}
}

// BlockedError is a child's run ended by a state restarting cannot fix.
// The child exits with ExitBlocked on it.
type BlockedError struct {
	Reason string
	Err    error
}

func (e *BlockedError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}

	return e.Reason
}

func (e *BlockedError) Unwrap() error {
	return e.Err
}

// ExitBlocked is the exit status of a child that stopped on a state
// restarting cannot fix: ladulas-sync's unit's RestartPreventExitStatus=3,
// kept so that the parent reads the status the same way whether or not the
// child said why first.
const ExitBlocked = 3

// ExitStatus is the exit status a child's run ends with.
func ExitStatus(err error) int {
	if err == nil {
		return 0
	}

	if _, ok := errors.AsType[*BlockedError](err); ok {
		return ExitBlocked
	}

	return 1
}

// childService is ChildService.
type childService struct {
	link *Link
}

func (s childService) Hello(
	_ context.Context, _ *connect.Request[ladulasv1.HelloRequest],
) (*connect.Response[ladulasv1.HelloResponse], error) {
	return connect.NewResponse(&ladulasv1.HelloResponse{
		Version: s.link.version,
		Name:    s.link.name,
		Pid:     int32(os.Getpid()), //nolint:gosec // a pid fits.
	}), nil
}

func (s childService) WatchHealth(
	ctx context.Context, _ *connect.Request[ladulasv1.WatchHealthRequest],
	stream *connect.ServerStream[ladulasv1.WatchHealthResponse],
) error {
	for {
		health, changed := s.link.Health()

		err := stream.Send(&ladulasv1.WatchHealthResponse{Health: health})
		if err != nil {
			return fmt.Errorf("send the health: %w", err)
		}

		select {
		case <-ctx.Done():
			return nil
		case <-changed:
		}
	}
}

func (s childService) Heartbeat(
	_ context.Context, _ *connect.Request[ladulasv1.HeartbeatRequest],
) (*connect.Response[ladulasv1.HeartbeatResponse], error) {
	health, _ := s.link.Health()

	return connect.NewResponse(&ladulasv1.HeartbeatResponse{Health: health}), nil
}

func (s childService) Shutdown(
	_ context.Context, _ *connect.Request[ladulasv1.ShutdownRequest],
) (*connect.Response[ladulasv1.ShutdownResponse], error) {
	s.link.requestShutdown()

	return connect.NewResponse(&ladulasv1.ShutdownResponse{}), nil
}
