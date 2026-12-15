package app

import (
	"sync"
	"time"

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

// DefaultObserveSlowTick is how often a stream works out again the topics
// whose producers are not hooked to the hub yet, and sends any that changed.
// It is a migration aid: each topic leaves it as its producers learn to
// Touch, and it goes when the last one has.
const DefaultObserveSlowTick = 2 * time.Second

// hookedTopics are the topics whose every change is announced through the
// hub, so the slow tick leaves them alone.
var hookedTopics = map[ladulasv1.ObserveTopic]bool{
	ladulasv1.ObserveTopic_OBSERVE_TOPIC_LOCK: true,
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
