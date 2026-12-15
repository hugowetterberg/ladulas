package localapi

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
)

// Observer holds an Observe stream open on the control socket for a front
// end (decision CE): it sends the set of topics, sends it again whenever the
// set changes, reconnects with a backoff when the stream breaks — a daemon
// restarting is the ordinary case — and hands every event to a callback.
//
// Reconnecting is starting again: a new stream, the set again, and every
// topic's whole state again. There are no resume tokens to keep.
type Observer struct {
	client  ladulasv1connect.ControlServiceClient
	onEvent func(*ladulasv1.ObserveEvent)
	opts    observerOptions

	mu      sync.Mutex
	topics  []ladulasv1.ObserveTopic
	grantID string
	// changed is rung when the set changes, for the stream being served.
	changed chan struct{}
}

// DefaultObserverMinBackoff and DefaultObserverMaxBackoff bound the wait
// before opening the stream again after it broke.
const (
	DefaultObserverMinBackoff = 250 * time.Millisecond
	DefaultObserverMaxBackoff = 10 * time.Second
)

type observerOptions struct {
	minBackoff time.Duration
	maxBackoff time.Duration
	onState    func(connected bool, err error)
}

// ObserverOption configures an Observer.
type ObserverOption func(*observerOptions)

// WithObserverBackoff sets the least and the most time to wait before
// opening the stream again.
func WithObserverBackoff(least, most time.Duration) ObserverOption {
	return func(o *observerOptions) {
		o.minBackoff = least
		o.maxBackoff = most
	}
}

// WithObserverState is told when the stream opens (connected, nil) and when
// it breaks (false, and why), so a front end can say that the daemon is not
// there rather than showing the last state it was told as current.
func WithObserverState(fn func(connected bool, err error)) ObserverOption {
	return func(o *observerOptions) {
		o.onState = fn
	}
}

// NewObserver is an Observer on a control client that can carry a
// bidirectional stream: NewStreamingControlClient's. onEvent is called from
// the goroutine running Run, one event at a time.
func NewObserver(
	client ladulasv1connect.ControlServiceClient,
	onEvent func(*ladulasv1.ObserveEvent),
	opts ...ObserverOption,
) *Observer {
	o := observerOptions{
		minBackoff: DefaultObserverMinBackoff,
		maxBackoff: DefaultObserverMaxBackoff,
	}

	for _, opt := range opts {
		opt(&o)
	}

	return &Observer{
		client:  client,
		onEvent: onEvent,
		opts:    o,
		changed: make(chan struct{}, 1),
	}
}

// SetTopics replaces the set of topics, and the grant whose uses the
// grant-uses topic carries. It may be called at any time, before Run as
// well; the set is sent on the open stream at once, and on every stream
// opened after.
func (o *Observer) SetTopics(topics []ladulasv1.ObserveTopic, grantID string) {
	o.mu.Lock()
	o.topics = slices.Clone(topics)
	o.grantID = grantID
	o.mu.Unlock()

	select {
	case o.changed <- struct{}{}:
	default:
	}
}

func (o *Observer) request() *ladulasv1.ObserveRequest {
	o.mu.Lock()
	defer o.mu.Unlock()

	return &ladulasv1.ObserveRequest{
		Topics:  slices.Clone(o.topics),
		GrantId: o.grantID,
	}
}

// Run holds the stream open until ctx ends, and returns ctx's error.
func (o *Observer) Run(ctx context.Context) error {
	backoff := o.opts.minBackoff

	for {
		opened, err := o.serve(ctx)
		if ctx.Err() != nil {
			return ctx.Err() //nolint:wrapcheck // the caller's own context
		}

		if o.opts.onState != nil {
			o.opts.onState(false, err)
		}

		if opened {
			backoff = o.opts.minBackoff
		}

		select {
		case <-ctx.Done():
			return ctx.Err() //nolint:wrapcheck // the caller's own context
		case <-time.After(backoff):
		}

		backoff = min(backoff*2, o.opts.maxBackoff)
	}
}

// serve is one stream, from opening to breaking. opened says whether an
// event arrived on it — the first event is also when the stream is reported
// connected, since a set with any topic in it is answered at once — which is what resets the backoff: a daemon that
// accepts the stream and drops it at once should not be hammered.
func (o *Observer) serve(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	stream := o.client.Observe(ctx)

	// The set goes first, and goes again on every change until the stream
	// ends. Sending happens on its own goroutine because Receive blocks.
	sendErr := make(chan error, 1)

	go func() {
		// Drain a ring left from before this stream: the set sent now is
		// already the latest.
		select {
		case <-o.changed:
		default:
		}

		if err := stream.Send(o.request()); err != nil {
			sendErr <- err

			return
		}

		for {
			select {
			case <-ctx.Done():
				return
			case <-o.changed:
				if err := stream.Send(o.request()); err != nil {
					sendErr <- err

					return
				}
			}
		}
	}()

	// Cancelling the call's context is not enough to end it: while the
	// request body is open, the HTTP/2 transport does not notice, so neither
	// the daemon nor a Receive blocked here would hear of it until the
	// connection closed. Closing both directions is what hangs up.
	context.AfterFunc(ctx, func() {
		_ = stream.CloseRequest()
		_ = stream.CloseResponse()
	})

	opened := false

	for {
		event, err := stream.Receive()
		if err != nil {
			select {
			case serr := <-sendErr:
				if !errors.Is(serr, context.Canceled) {
					err = errors.Join(err, serr)
				}
			default:
			}

			return opened, err
		}

		if !opened {
			opened = true

			if o.opts.onState != nil {
				o.opts.onState(true, nil)
			}
		}

		o.onEvent(event)
	}
}
