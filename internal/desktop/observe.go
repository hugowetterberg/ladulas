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

// Observed is an Observe event, as the desktop hands it to the screen once it
// has taken its own part: the tray is redrawn before the screen hears of it.
type Observed struct {
	// Topic is the topic the event was for.
	Topic Topic
	// Arrived is when the event came off the stream, which the window
	// measures its painting against.
	Arrived time.Time
	// Instance is everything the desktop has been told, as the window draws
	// it, with this event in it: GET /api/v1/instance, assembled a topic at
	// a time (frontend.ApplyObserved). Its lists are replaced, never
	// changed in place, so it may be held as it is.
	Instance bridge.InstanceView
	// Tools is the tools topic's counts, on an event for it.
	Tools frontend.ToolCounts
	// Lost says the stream broke, so nothing it said holds any more. The
	// instance's lock is then what the desktop knows without it — the
	// daemon not running, or what a Status read said.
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

// Watch says what the window shows, so that the desktop asks the daemon for
// what it draws (TopicsFor): the global topics alone while it is hidden, and
// the window's and the page's as well while it is on screen. A topic that
// joins arrives at once; one already watched is not sent again.
func (d *Desktop) Watch(route Route, shown bool) {
	if d.observer == nil {
		return
	}

	d.observer.SetTopics(TopicsFor(route, shown), "")
}

// observerState is the stream coming up or breaking.
//
// Coming up does not make the desktop observing: the first lock event does,
// which says the store's state. Marking it on connecting, or on any event,
// left a gap in which the approval stream attaching read no state, kept the
// placeholder "not running", and sent a store that was open to the gate.
func (d *Desktop) observerState(connected bool, err error) {
	if connected {
		return
	}

	d.mu.Lock()
	was := d.observing
	d.observing = false
	d.mu.Unlock()

	if !was {
		return
	}

	d.log.Debug("the observe stream broke", "error", errString(err))

	d.tellLock(true)
}

// tellLock hands the screen the store's state the desktop holds now, for a
// change it learnt without the stream: the stream breaking, or the approval
// stream saying the daemon came or went while the stream was down.
//
// While the stream is up it is the only word on the store's state, so a
// change noticed elsewhere is not told: the approval stream attaching reads
// a state that may already be older than the stream's.
func (d *Desktop) tellLock(lost bool) {
	d.tellMu.Lock()
	defer d.tellMu.Unlock()

	d.mu.Lock()
	if d.observing && !lost {
		d.mu.Unlock()

		return
	}

	lock := d.lock
	d.model.Lock = &lock
	d.model.Away = d.away
	instance := d.model
	d.mu.Unlock()

	d.screen.Observed(Observed{
		Topic:    TopicLock,
		Arrived:  time.Now(),
		Instance: instance,
		Lost:     lost,
	})
}

// observed is an event off the stream. The model takes it and the tray is
// redrawn from here, on the stream's goroutine; the screen is told after, and
// does its own drawing on its own goroutine. Nothing here waits for a page.
func (d *Desktop) observed(event *ladulasv1.ObserveEvent) {
	arrived := time.Now()

	out := Observed{Topic: event.GetTopic(), Arrived: arrived}

	d.tellMu.Lock()
	defer d.tellMu.Unlock()

	d.mu.Lock()

	frontend.ApplyObserved(&d.model, event)

	tray := false

	switch state := event.GetState().(type) {
	case *ladulasv1.ObserveEvent_Lock:
		d.lock = frontend.LockViewOf(state.Lock)
		// The stream says the store's state from here on; until its
		// first lock event, a Status read still does (observerState).
		d.observing = true
		d.away = state.Lock.GetAway()
		tray = true

		if state.Lock.GetState() == ladulasv1.LockState_LOCK_STATE_SEALED {
			frontend.ForgetStore(&d.model)
		}
	case *ladulasv1.ObserveEvent_Children:
		d.children = ChildrenTray(d.model.Children)
		tray = true
	case *ladulasv1.ObserveEvent_Tools:
		out.Tools = frontend.ToolCountsOf(state.Tools)
	}

	out.Instance = d.model

	d.mu.Unlock()

	if tray {
		d.refreshTray()
	}

	d.screen.Observed(out)
}

func errString(err error) string {
	if err == nil {
		return ""
	}

	return err.Error()
}
