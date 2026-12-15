// Package changes is the change hub: how whatever draws an instance learns
// that something it draws has changed (decision CE, §14).
//
// Every topic of ladulasv1.ObserveTopic has a version, and whatever changes a
// topic's source raises it with Touch after the write. A watcher is woken,
// compares the versions of the topics it cares about with the ones it last
// saw, and looks again only at those that moved. The hub carries no state of
// its own beyond the versions: what a topic says is worked out by whoever is
// watching, in the same process, from the same sources the rest of the
// instance reads. The hub only says when to look.
//
// Two instances hold one. The daemon's (internal/app) serves the control
// socket's Observe stream from it; a phone's core (ladulas-apps' mobilecore)
// has no control socket, because its management surface is its own screen,
// and hands Watch's calls to the shell instead. It is in pkg/ for the phone,
// and it depends on nothing but the protocol's topic enum so that it stays
// buildable for one.
package changes

import (
	"slices"
	"strings"
	"sync"
	"time"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// StoreTopics are what a write of the store can move: a key, a grant or a use
// of one, a peer's record, a pairing, an endorsement, a secret, a stored
// setting, the instance's own name. The store says it was written, not what
// was written (keystore.Vault.OnChange), so a write touches them all, and
// each watcher works out again only the ones it watches and passes on only
// the ones that differ.
var StoreTopics = []ladulasv1.ObserveTopic{
	ladulasv1.ObserveTopic_OBSERVE_TOPIC_LOCK,
	ladulasv1.ObserveTopic_OBSERVE_TOPIC_PEERS,
	ladulasv1.ObserveTopic_OBSERVE_TOPIC_PAIRINGS,
	ladulasv1.ObserveTopic_OBSERVE_TOPIC_KEYS,
	ladulasv1.ObserveTopic_OBSERVE_TOPIC_GRANTS,
	ladulasv1.ObserveTopic_OBSERVE_TOPIC_GRANT_USES,
	ladulasv1.ObserveTopic_OBSERVE_TOPIC_ENDORSEMENTS,
	ladulasv1.ObserveTopic_OBSERVE_TOPIC_SETTINGS,
	ladulasv1.ObserveTopic_OBSERVE_TOPIC_TOOLS,
}

// AllTopics is every topic there is, in the enum's order.
func AllTopics() []ladulasv1.ObserveTopic {
	topics := make([]ladulasv1.ObserveTopic, 0, len(ladulasv1.ObserveTopic_name))

	for value := range ladulasv1.ObserveTopic_name {
		topic := ladulasv1.ObserveTopic(value)
		if topic == ladulasv1.ObserveTopic_OBSERVE_TOPIC_UNSPECIFIED {
			continue
		}

		topics = append(topics, topic)
	}

	slices.Sort(topics)

	return topics
}

// Hub is the versions and the watchers. The zero value is ready to use.
//
// One wake-up for every watcher rather than a channel per topic is
// deliberate: watchers are few — a window, a terminal, a phone's shell — and
// one that is woken for a topic it does not watch costs a map lookup, where a
// select over a set of channels that changes with the page would cost a
// goroutine per topic.
type Hub struct {
	mu       sync.Mutex
	versions map[ladulasv1.ObserveTopic]uint64
	subs     map[*Subscriber]struct{}
}

// Subscriber is one watcher's doorbell. It holds at most one ring: a watcher
// that is busy is woken once afterwards however many touches arrived
// meanwhile, and then compares versions, which is what it would have done
// for each of them.
type Subscriber struct {
	notify chan struct{}
}

// C is the doorbell.
func (s *Subscriber) C() <-chan struct{} {
	return s.notify
}

// Touch raises the versions of the topics and wakes every watcher.
func (h *Hub) Touch(topics ...ladulasv1.ObserveTopic) {
	h.mu.Lock()

	if h.versions == nil {
		h.versions = map[ladulasv1.ObserveTopic]uint64{}
	}

	for _, topic := range topics {
		h.versions[topic]++
	}

	subs := make([]*Subscriber, 0, len(h.subs))
	for sub := range h.subs {
		subs = append(subs, sub)
	}

	h.mu.Unlock()

	for _, sub := range subs {
		select {
		case sub.notify <- struct{}{}:
		default:
		}
	}
}

// TouchStore raises StoreTopics: what keystore.Vault.OnChange is pointed at.
func (h *Hub) TouchStore() {
	h.Touch(StoreTopics...)
}

// TouchAll raises every topic. A lock transition does: what a topic that
// needs the store says depends on whether the store is open, and unsealing
// has to put the real state in front of the watchers at once.
func (h *Hub) TouchAll() {
	h.Touch(AllTopics()...)
}

// Version is the topic's version now.
func (h *Hub) Version(topic ladulasv1.ObserveTopic) uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.versions[topic]
}

// Subscribe adds a watcher, and returns the function that takes it out
// again. The function must be called however the watcher ends; one that is
// not taken out is woken for ever.
func (h *Hub) Subscribe() (*Subscriber, func()) {
	sub := &Subscriber{notify: make(chan struct{}, 1)}

	h.mu.Lock()

	if h.subs == nil {
		h.subs = map[*Subscriber]struct{}{}
	}

	h.subs[sub] = struct{}{}

	h.mu.Unlock()

	return sub, func() {
		h.mu.Lock()
		delete(h.subs, sub)
		h.mu.Unlock()
	}
}

// Subscribers is how many watchers there are. It is for the tests and for a
// metric; nothing decides anything with it.
func (h *Hub) Subscribers() int {
	h.mu.Lock()
	defer h.mu.Unlock()

	return len(h.subs)
}

// Watch calls fn with the topics whose versions moved since the last call,
// for a watcher that wants to be told rather than to hold a doorbell: a
// phone's shell, which reads the instance again for the topics it draws.
//
// Calls are made one at a time on Watch's own goroutine, never with an empty
// list, and at most one per spacing: touches arriving while fn runs or
// during the spacing after it are gathered into the next call. The first
// change after a quiet spell is passed on at once, which is what keeps a
// seal inside the perception limit (decision CE); the spacing only caps a
// burst, such as an agent using a grant many times a second. A spacing of
// zero or less means no cap.
//
// The returned function stops it. A call already under way is let finish;
// none starts after stop has returned. Stop waits for that call, so it must
// not be called from fn, or from anything fn waits on: a shell whose
// callback synchronously takes its listener away deadlocks its own watch.
func (h *Hub) Watch(
	fn func(changed []ladulasv1.ObserveTopic), spacing time.Duration,
) (stop func()) {
	sub, unsubscribe := h.Subscribe()

	all := AllTopics()
	seen := make(map[ladulasv1.ObserveTopic]uint64, len(all))

	for _, topic := range all {
		seen[topic] = h.Version(topic)
	}

	done := make(chan struct{})

	var (
		once    sync.Once
		calling sync.Mutex
		stopped bool
	)

	go func() {
		defer unsubscribe()

		for {
			select {
			case <-done:
				return
			case <-sub.C():
			}

			var changed []ladulasv1.ObserveTopic

			for _, topic := range all {
				if version := h.Version(topic); version != seen[topic] {
					seen[topic] = version

					changed = append(changed, topic)
				}
			}

			if len(changed) == 0 {
				continue
			}

			calling.Lock()

			if stopped {
				calling.Unlock()

				return
			}

			fn(changed)
			calling.Unlock()

			if spacing <= 0 {
				continue
			}

			timer := time.NewTimer(spacing)

			select {
			case <-done:
				timer.Stop()

				return
			case <-timer.C:
			}
		}
	}()

	return func() {
		once.Do(func() {
			close(done)

			calling.Lock()
			stopped = true
			calling.Unlock()
		})
	}
}

// Name is a topic's short name, as a shell that is handed topics as text
// spells them: "lock", "grant_uses". The enum's name without its prefix, in
// lower case; an unknown value is its number.
func Name(topic ladulasv1.ObserveTopic) string {
	return strings.ToLower(strings.TrimPrefix(topic.String(), "OBSERVE_TOPIC_"))
}
