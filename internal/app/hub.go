package app

import (
	"sync"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// The change hub: how an Observe stream learns that something it watches has
// changed (decision CE, §14).
//
// It is stateWaiters made general. Every topic has a version, and whatever
// changes a topic's source raises it with Touch after the write; every stream
// open on the control socket is woken, compares the versions of the topics it
// watches with the ones it last worked out, and works out again only those
// that moved. One wake-up for every stream rather than a channel per topic
// is deliberate: streams are few — a window and a terminal — and a stream
// that is woken for a topic it does not watch costs a map lookup, where a
// select over a set of channels that changes with the page would cost a
// goroutine per topic.
//
// The hub carries no state of its own beyond the versions. What a topic says
// is worked out by the stream, in this process, from the same sources the
// unary calls read; the hub only says when to look.

// Every topic is announced through the hub: a producer that changes one
// touches it after the write. Until 2026-12-15 a topic whose producers did not
// touch yet was worked out again on a slow tick, every 2 s
// (DefaultObserveSlowTick, Config.ObserveSlowTick), which let the stream ship
// with only the lock hooked; the tick went when the last producer was hooked.
// Do not bring it back for a new topic: hook the producer. A tick makes a
// topic up to a tick late, and every stream pay for working out topics that
// did not move.
//
// What changes with time alone rather than with a write — a grant running
// out, an ended grant leaving the list a day later — is not a producer to
// hook. The stream that worked such a topic out knows when it next changes by
// itself, and looks again then (observer.due).

// storeTopics are what a write of the store can move: a key, a grant or a use
// of one, a peer's record, a pairing, an endorsement, a secret, a stored
// setting, the instance's own name. The store says it was written, not what
// was written (keystore.Vault.OnChange), so a write touches them all, and
// each stream works out again only the ones it watches and sends only the
// ones that differ.
var storeTopics = []ladulasv1.ObserveTopic{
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

type changeHub struct {
	mu       sync.Mutex
	versions map[ladulasv1.ObserveTopic]uint64
	subs     map[*hubSubscriber]struct{}
}

// hubSubscriber is one stream's doorbell. It holds at most one ring: a
// stream that is busy sending is woken once afterwards however many touches
// arrived meanwhile, and then compares versions, which is what it would have
// done for each of them.
type hubSubscriber struct {
	notify chan struct{}
}

// Touch raises the versions of the topics and wakes every stream.
func (h *changeHub) Touch(topics ...ladulasv1.ObserveTopic) {
	h.mu.Lock()

	if h.versions == nil {
		h.versions = map[ladulasv1.ObserveTopic]uint64{}
	}

	for _, topic := range topics {
		h.versions[topic]++
	}

	subs := make([]*hubSubscriber, 0, len(h.subs))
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

// TouchAll raises every topic. A lock transition does: what a topic that
// needs the store says depends on whether the store is open, and unsealing
// has to put the real state on the stream at once rather than at the next
// tick.
func (h *changeHub) TouchAll() {
	topics := make([]ladulasv1.ObserveTopic, 0, len(ladulasv1.ObserveTopic_name))

	for value := range ladulasv1.ObserveTopic_name {
		topic := ladulasv1.ObserveTopic(value)
		if topic == ladulasv1.ObserveTopic_OBSERVE_TOPIC_UNSPECIFIED {
			continue
		}

		topics = append(topics, topic)
	}

	h.Touch(topics...)
}

// version is the topic's version now.
func (h *changeHub) version(topic ladulasv1.ObserveTopic) uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.versions[topic]
}

// subscribe adds a stream, and returns the function that takes it out again.
// The function must be called however the stream ends; a stream that is not
// taken out is woken for ever.
func (h *changeHub) subscribe() (*hubSubscriber, func()) {
	sub := &hubSubscriber{notify: make(chan struct{}, 1)}

	h.mu.Lock()

	if h.subs == nil {
		h.subs = map[*hubSubscriber]struct{}{}
	}

	h.subs[sub] = struct{}{}

	h.mu.Unlock()

	return sub, func() {
		h.mu.Lock()
		delete(h.subs, sub)
		h.mu.Unlock()
	}
}

// subscribers is how many streams are open.
func (h *changeHub) subscribers() int {
	h.mu.Lock()
	defer h.mu.Unlock()

	return len(h.subs)
}

// Observers is how many Observe streams are open. It is for the tests and
// for a metric; nothing decides anything with it.
func (a *App) Observers() int {
	return a.hub.subscribers()
}

// touch raises topics: what a producer that is not a write of the store calls
// after its change.
func (a *App) touch(topics ...ladulasv1.ObserveTopic) {
	a.hub.Touch(topics...)
}

// storeChanged is the store's word that it was written (keystore.Vault.OnChange).
func (a *App) storeChanged() {
	a.hub.Touch(storeTopics...)
}

// ChildrenChanged is the children's supervisor saying a child's status moved
// (child.Options.OnChange). The daemon's command wires it up when it starts
// the supervisor.
func (a *App) ChildrenChanged() {
	a.hub.Touch(ladulasv1.ObserveTopic_OBSERVE_TOPIC_CHILDREN)
}
