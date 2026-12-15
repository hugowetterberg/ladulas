package app

import (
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

// The hub itself is pkg/changes, since 2026-12-15, so that a phone's core
// can hold the same one (changes.Hub, changes.StoreTopics). What is here is
// how the daemon's producers reach it.

// Observers is how many Observe streams are open. It is for the tests and
// for a metric; nothing decides anything with it.
func (a *App) Observers() int {
	return a.hub.Subscribers()
}

// touch raises topics: what a producer that is not a write of the store calls
// after its change.
func (a *App) touch(topics ...ladulasv1.ObserveTopic) {
	a.hub.Touch(topics...)
}

// storeChanged is the store's word that it was written (keystore.Vault.OnChange).
func (a *App) storeChanged() {
	a.hub.TouchStore()
}

// ChildrenChanged is the children's supervisor saying a child's status moved
// (child.Options.OnChange). The daemon's command wires it up when it starts
// the supervisor.
func (a *App) ChildrenChanged() {
	a.hub.Touch(ladulasv1.ObserveTopic_OBSERVE_TOPIC_CHILDREN)
}
