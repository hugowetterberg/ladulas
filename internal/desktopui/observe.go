package desktopui

import (
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/frontend"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// Observed implements desktop.Screen: an event off the Observe stream
// (decision CE), after the desktop has redrawn the tray from it. Everything
// the window draws arrives this way; nothing reads the instance on a timer.
func (u *UI) Observed(event desktop.Observed) {
	u.do(func() {
		u.observed(event)
	})
}

// observed is Observed on the UI goroutine.
//
// The sidebar and the gate take a lock event at once, ahead of any page:
// what a seal changes reaches the screen without waiting for a page to be
// built. Lifting the gate leaves the pane empty under the fade, and the page
// is built on a later pass, so that the gate and the sidebar are not held up
// by it. Any other event moves in place what a page can move, and builds the
// page again only when it changes what the page lays out (desktop.Repaint).
func (u *UI) observed(event desktop.Observed) {
	defer u.logPainted(event)

	u.in = event.Instance

	topic := event.Topic
	if event.Lost {
		// The desktop says what it knows of the store without the stream.
		topic = desktop.TopicLock
	}

	u.have[topic] = true

	if topic == desktop.TopicTools {
		u.setToolCounts(event.Tools)

		return
	}

	u.nav.set(u.in)

	if topic == desktop.TopicLock {
		gated, lifted := u.paintGate()
		if gated {
			return
		}

		if lifted {
			u.stale = true

			u.Go(func() {
				u.do(func() {
					u.paint(false)
				})
			})

			return
		}
	} else if u.gate != nil {
		return
	}

	u.repaint(topic)
}

// repaint draws a topic's event on the page on screen: by building the page
// again when the event changed what it lays out, or what somebody asked to
// see again, and by moving values in place otherwise. Call it on the UI
// goroutine.
func (u *UI) repaint(topic desktop.Topic) {
	if u.stale || !u.ready() {
		u.paint(false)

		return
	}

	again := u.redraw[topic]
	delete(u.redraw, topic)

	if again || desktop.Repaint(u.route, topic, u.drawn, u.in) {
		u.build()
	}

	// Home's feed, its counts of uses and the names on it move between the
	// events that build it again, which leave them out of what they
	// compare.
	if u.home != nil {
		u.home.setPeople(u.in)
		u.home.setRecent(u.in.Recent)
		u.home.setUses(u.in.Grants)
	}

	if u.req != nil {
		u.req.observe(u.in.Pending)
	}
}

// setToolCounts is the tools topic, which the sidebar counts. A sealed store
// has nothing to count, so the counts go rather than outliving the seal
// until the event after the unlock. Call it on the UI goroutine.
func (u *UI) setToolCounts(tools frontend.ToolCounts) {
	if tools.Sealed {
		u.nav.setTools(0, 0, 0)
		u.nav.setRuleProblems(0)

		return
	}

	u.nav.setTools(tools.Servers, tools.Commands, tools.Secrets)
	u.nav.setRuleProblems(tools.RuleProblems)
}

// logPainted logs how long an event took from the stream to the screen, which
// is where the 300 ms budget shows first if it is broken (decision CE).
func (u *UI) logPainted(event desktop.Observed) {
	u.log.Debug("observed event painted",
		"topic", topicName(event.Topic),
		"lost", event.Lost,
		"took", time.Since(event.Arrived))
}

// topicName is a topic as a log says it: "lock" rather than
// "OBSERVE_TOPIC_LOCK".
func topicName(topic ladulasv1.ObserveTopic) string {
	name, _ := strings.CutPrefix(topic.String(), "OBSERVE_TOPIC_")

	return strings.ToLower(name)
}
