package tui

import (
	"slices"

	tea "charm.land/bubbletea/v2"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/frontend"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// The terminal on the Observe stream (decision CE).
//
// Until 2026-12-15 this screen asked the bridge for the lock state and the
// settings every fourth tick of its clock (statePoll), so a store sealed in
// another window reached it up to four seconds late, and the two reads ran
// for as long as the terminal was open whether anything had changed or not.
// Now it says which topics its screens draw (topics), the daemon sends each
// one whole when it joins and again whenever it changes, and nothing here
// reads them on a clock. Answers, unlocking and every other write still go
// through the bridge (decision AK); the stream is for reading.

// The messages the stream comes in as.
type (
	// observedMsg is an event off the stream.
	observedMsg struct{ event *ladulasv1.ObserveEvent }
	// observeLostMsg is the stream breaking, or failing to come up.
	observeLostMsg struct{}
)

// cardTopics are what every screen of this program draws: the store's state,
// which decides what the idle screen says and whether `u` is offered, and the
// settings, for how long a request waits.
var cardTopics = []desktop.Topic{desktop.TopicLock, desktop.TopicSettings}

// topics is the set the screen on view draws. The Tools pages add the tools
// topic, which says that what they read has changed; they read the rest of
// their page themselves, as the window's do.
func (m *model) topics() []desktop.Topic {
	topics := slices.Clone(cardTopics)

	if m.mode == modeTools || (m.mode == modeHelp && m.helpFrom == modeTools) {
		topics = append(topics, desktop.TopicTools)
	}

	return topics
}

// watchTopics tells the stream what the screen now draws, when that changed.
// The daemon sends a topic that joins at once and sends nothing for one that
// was already watched, so a set sent again would be harmless; it is not sent
// again only because there is nothing to say.
func (m *model) watchTopics() {
	if m.watch == nil {
		return
	}

	topics := m.topics()
	if slices.Equal(topics, m.watching) {
		return
	}

	m.watching = topics
	m.watch(topics)
}

// observed is an event off the stream: the instance as this program holds it
// takes it, and the screen draws from that.
func (m *model) observed(event *ladulasv1.ObserveEvent) tea.Cmd {
	frontend.ApplyObserved(&m.in, event)

	switch event.GetState().(type) {
	case *ladulasv1.ObserveEvent_Lock:
		// From the first lock event the stream is the only word on the
		// store's state: a read that set out before a seal and came back
		// after it would otherwise open the screen again.
		m.observing = true
		m.lock = m.in.Lock
	case *ladulasv1.ObserveEvent_Settings:
		// A sealed store still says its signing timeout, but a settings
		// event that carries no policy is not a reason to forget it.
		if m.in.Settings != nil {
			m.settings = m.in.Settings
		}
	case *ladulasv1.ObserveEvent_Tools:
		return m.toolsChanged()
	}

	return nil
}

// toolsChanged reads the Tools pages again when something they show has
// changed — a rule or an entry written from the window, the CLI or another
// terminal. A reading already on its way will see the change.
func (m *model) toolsChanged() tea.Cmd {
	if m.screen == nil || m.screen.loading || m.mode != modeTools {
		return nil
	}

	return m.readTools("")
}

// observeLost is the stream gone. What it said about the store no longer
// holds, so the store's state is read once from the bridge, as it is when the
// approval stream attaches while this one is down — never on a clock. A
// stream that keeps failing to come up is told here on every attempt, and
// only the first, the one that ends observing, reads.
func (m *model) observeLost() tea.Cmd {
	was := m.observing
	m.observing = false

	if !was || !m.attached {
		return nil
	}

	return m.stateCmd()
}
