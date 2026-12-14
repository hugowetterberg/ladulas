package peer

import (
	"context"
	"sync"
	"time"
)

// Whether somebody is at a screen, and what that does to a phone's push
// (decision CA).
//
// A push is the loudest thing Ladulås does, and it used to go out the moment a
// request was parked for a phone. Two things made most of those pushes noise.
// A request is usually answered within a second without anybody being asked —
// a grant on another device, a delegation, a laptop that holds a promise — and
// the push for it arrived after the answer. And the person was very often
// sitting in front of a card on a desk or a laptop already, so the phone
// buzzed for a question they were reading.
//
// So a push waits: a second in every case, and longer while somebody is at
// this machine or at an approver that says they are at it. It goes out only if
// the request is still parked when the wait is over. Presence holds the push
// back rather than cancelling it, because a person who walked away from an
// unlocked screen is the case presence cannot see.

// wakeDelay is how long a parked request waits before its push, so that an
// answer arriving without anybody being asked makes the push unnecessary.
//
// A var rather than a const only so that a test can shorten it.
var wakeDelay = time.Second

// presentWakeDelay is how long a parked request waits before its push while
// somebody is at a screen that shows it: long enough to read a card and answer
// it, short enough that a person who has walked away is reached well inside
// the shortest request budget (SSH's 90s).
var presentWakeDelay = 20 * time.Second

// presence is the instance's report of whether somebody is at this machine,
// and a signal for when that changes.
type presence struct {
	mu   sync.Mutex
	fn   func() bool
	edge chan struct{}
}

// here is whether somebody is at this machine, by the instance's word. An
// instance that says nothing has nobody.
func (p *presence) here() bool {
	p.mu.Lock()
	fn := p.fn
	p.mu.Unlock()

	if fn == nil {
		return false
	}

	return fn()
}

// changed is a channel closed at the next change.
func (p *presence) changed() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.edge == nil {
		p.edge = make(chan struct{})
	}

	return p.edge
}

func (p *presence) set(fn func() bool) {
	p.mu.Lock()
	p.fn = fn
	p.mu.Unlock()

	p.signal()
}

func (p *presence) signal() {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.edge != nil {
		close(p.edge)
	}

	p.edge = make(chan struct{})
}

// SetPresence gives the node the instance's answer to "is somebody at this
// machine": a screen that prompts is attached, it is not soft-locked, and
// nothing says the person is idle or has locked the session (decision CA).
func (n *Node) SetPresence(fn func() bool) {
	n.personHere.set(fn)
}

// PresenceChanged tells the node the answer may have changed, so that the
// requesters watching this instance hear it at once.
func (n *Node) PresenceChanged() {
	n.personHere.signal()
}

// PersonPresent is whether somebody is at this machine, or at an approver
// whose last beat said so.
func (n *Node) PersonPresent() bool {
	if n.personHere.here() {
		return true
	}

	n.mu.Lock()
	defer n.mu.Unlock()

	for _, l := range n.links {
		l.mu.Lock()
		present := l.online && l.present
		l.mu.Unlock()

		if present {
			return true
		}
	}

	return false
}

// wakeWhenNeeded sends a parked request's push once it has waited, and only if
// it is still parked then (decision CA).
func (n *Node) wakeWhenNeeded(entry *parked) {
	ctx := n.lifetime()

	go func() {
		if !n.waitParked(ctx, entry, wakeDelay) {
			return
		}

		if n.PersonPresent() {
			n.log.Debug("holding a wake-up back: somebody is at a screen that shows the request",
				"peer", entry.peer, "request_id", entry.id, "for", presentWakeDelay.String())

			if !n.waitParked(ctx, entry, presentWakeDelay-wakeDelay) {
				return
			}
		}

		n.wakePeer(entry.peer, entry.id, entry.thread)
	}()
}

// waitParked waits d and reports whether the request is still parked for the
// peer afterwards.
func (n *Node) waitParked(ctx context.Context, entry *parked, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
	}

	if n.parkedFor(entry.id, entry.peer) == nil {
		n.log.Debug("no wake-up was sent: the request was settled while it waited",
			"peer", entry.peer, "request_id", entry.id)

		return false
	}

	return true
}
