package desktopui

import (
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// liveLock is the store's state as the Observe stream said it.
type liveLock struct {
	lock bridge.LockView
	away bool
}

// Observed implements desktop.Screen: an event off the Observe stream
// (decision CE), after the desktop has redrawn the tray from it. The gate and
// the sidebar take it on the UI goroutine at once, ahead of any page: what a
// seal changes reaches the screen without waiting for the instance to be
// read, or for a page to be built from the reading.
func (u *UI) Observed(event desktop.Observed) {
	u.do(func() {
		u.observed(event)
	})
}

// observed is Observed on the UI goroutine.
func (u *UI) observed(event desktop.Observed) {
	defer u.logPainted(event)

	switch {
	case event.Lost:
		// What the stream said no longer holds; a reading says what does,
		// until the stream is back.
		u.live = nil

		u.Go(u.pollNow)

		return
	case event.Topic != ladulasv1.ObserveTopic_OBSERVE_TOPIC_LOCK:
		// The children are the tray's, which the desktop has drawn.
		return
	}

	next := liveLock{lock: event.Lock, away: event.Away}
	changed := u.live == nil || *u.live != next
	u.live = &next

	if !changed {
		return
	}

	u.overlay(&u.snap.Instance)

	u.nav.setLock(lockOf(u.snap.Instance))

	// The gate first, and nothing else in this pass: lifting it leaves
	// the pane empty under the fade, and the page is built on the next
	// one, so that the gate and the sidebar are not held up by it.
	gated, lifted := u.paintGate()
	if lifted && !u.read {
		u.stale = true
	}

	if !gated && u.read {
		u.Go(func() {
			u.do(func() {
				u.paint(lifted)
			})
		})
	}

	// What else the store's state changes — the keys, the grants, the
	// machines an unlock makes readable — is read at once rather than at
	// the next tick.
	u.Go(u.pollNow)
}

// logPainted logs how long an event took from the stream to the screen, which
// is where the 300 ms budget shows first if it is broken (decision CE).
func (u *UI) logPainted(event desktop.Observed) {
	u.log.Debug("observed event painted",
		"topic", topicName(event.Topic),
		"lost", event.Lost,
		"took", time.Since(event.Arrived))
}

// overlay puts the stream's word on the store's state over a reading's. The
// reading's own view is left alone, since the poller compares it with the
// next one.
func (u *UI) overlay(in *bridge.InstanceView) {
	if u.live == nil {
		return
	}

	lock := u.live.lock
	in.Lock = &lock
	in.Away = u.live.away
}

// topicName is a topic as a log says it: "lock" rather than
// "OBSERVE_TOPIC_LOCK".
func topicName(topic ladulasv1.ObserveTopic) string {
	name, _ := strings.CutPrefix(topic.String(), "OBSERVE_TOPIC_")

	return strings.ToLower(name)
}
