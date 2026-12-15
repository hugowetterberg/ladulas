package desktop

import (
	"context"
	"errors"
	"time"

	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// GlobalTopics are the Observe topics the desktop watches whatever the window
// shows, and whether or not it is on screen (decision CE): the store's state,
// which the gate, the tray and the sidebar draw, and the daemon's children,
// which the tray draws. A page's own topics join them in phase 3.
var GlobalTopics = []ladulasv1.ObserveTopic{
	ladulasv1.ObserveTopic_OBSERVE_TOPIC_LOCK,
	ladulasv1.ObserveTopic_OBSERVE_TOPIC_CHILDREN,
}

// Observed is an Observe event, as the desktop hands it to the screen once it
// has taken its own part: the tray is redrawn before the screen hears of it.
type Observed struct {
	// Topic is the topic the event was for.
	Topic ladulasv1.ObserveTopic
	// Arrived is when the event came off the stream, which the window
	// measures its painting against.
	Arrived time.Time
	// Lock and Away are the store's state, for the lock topic.
	Lock bridge.LockView
	Away bool
	// Lost says the stream broke, so nothing it said holds any more: the
	// window goes back to what it reads for itself until it is told again.
	Lost bool
}

// observe holds the Observe stream open until ctx ends. It runs beside the
// approval stream for as long as the desktop does.
func (d *Desktop) observe(ctx context.Context) {
	if d.observer == nil {
		return
	}

	err := d.observer.Run(ctx)
	if err != nil && !errors.Is(err, context.Canceled) {
		d.log.Error("the observe stream stopped", "error", err.Error())
	}
}

// newObserver is the desktop's Observe stream on the control socket, which
// has to be the streaming client: a bidirectional stream over the ordinary
// one would not end when the desktop hangs up (decision CE).
func (d *Desktop) newObserver(socket string) *localapi.Observer {
	o := localapi.NewObserver(localapi.NewStreamingControlClient(socket), d.observed,
		localapi.WithObserverState(d.observerState))
	o.SetTopics(GlobalTopics, "")

	return o
}

// observerState is the stream coming up or breaking.
func (d *Desktop) observerState(connected bool, err error) {
	d.mu.Lock()
	was := d.observing
	d.observing = connected
	d.mu.Unlock()

	if connected || !was {
		return
	}

	d.log.Debug("the observe stream broke", "error", errString(err))

	d.screen.Observed(Observed{
		Topic:   ladulasv1.ObserveTopic_OBSERVE_TOPIC_LOCK,
		Arrived: time.Now(),
		Lost:    true,
	})
}

// observed is an event off the stream. The tray is redrawn from here, on the
// stream's goroutine; the screen is told after, and does its own drawing on
// its own goroutine. Nothing here waits for a page.
func (d *Desktop) observed(event *ladulasv1.ObserveEvent) {
	arrived := time.Now()

	switch state := event.GetState().(type) {
	case *ladulasv1.ObserveEvent_Lock:
		lock := frontend.LockViewOf(state.Lock)
		away := state.Lock.GetAway()

		d.mu.Lock()
		d.observing = true
		d.lock = lock
		d.away = away
		d.mu.Unlock()

		d.refreshTray()

		d.screen.Observed(Observed{
			Topic:   event.GetTopic(),
			Arrived: arrived,
			Lock:    lock,
			Away:    away,
		})
	case *ladulasv1.ObserveEvent_Children:
		d.mu.Lock()
		d.children = ChildrenTray(frontend.ChildViews(state.Children.GetChildren()))
		d.mu.Unlock()

		d.refreshTray()

		d.screen.Observed(Observed{Topic: event.GetTopic(), Arrived: arrived})
	default:
		d.log.Debug("an observe event for a topic the desktop does not draw",
			"topic", event.GetTopic().String())
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}

	return err.Error()
}
