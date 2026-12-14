package app

import (
	"crypto/rand"
	"errors"
	"sync"
)

// Whether somebody is at this machine (decision CA), which holds back a
// phone's push here and, through the peer channel, at every machine this one
// approves for.
//
// Somebody is here when a front end that prompts is attached, local approval
// is not suspended, the login session is neither locked nor idle by logind's
// word, and at least one attached front end has not said its person has gone
// idle. A front end that never says anything — a terminal, or a window on a
// desktop without the idle protocol — counts as somebody, because a push held
// back is only ever held back: it still goes out once the card has waited.

// attendance is what the front ends and the login session have said.
type attendance struct {
	mu sync.Mutex
	// idle is each attached stream's last word, by attachment.
	idle map[string]bool
	// sessionLocked and sessionIdle are logind's hints.
	sessionLocked bool
	sessionIdle   bool
}

// errNoSuchAttachment is a report about a stream that is not attached.
var errNoSuchAttachment = errors.New("no front end is attached under that name")

// attach names a new stream, which starts out with its person present.
func (a *App) attach() (string, func()) {
	id := rand.Text()

	a.attendance.mu.Lock()

	if a.attendance.idle == nil {
		a.attendance.idle = make(map[string]bool)
	}

	a.attendance.idle[id] = false
	a.attendance.mu.Unlock()

	a.presenceChanged()

	return id, func() {
		a.attendance.mu.Lock()
		delete(a.attendance.idle, id)
		a.attendance.mu.Unlock()

		a.presenceChanged()
	}
}

// reportPresence records a front end's word about its person.
func (a *App) reportPresence(attachment string, idle bool) error {
	a.attendance.mu.Lock()

	was, ok := a.attendance.idle[attachment]
	if ok {
		a.attendance.idle[attachment] = idle
	}

	a.attendance.mu.Unlock()

	if !ok {
		return errNoSuchAttachment
	}

	if was != idle {
		a.log.Debug("a front end's person changed", "idle", idle)
		a.presenceChanged()
	}

	return nil
}

// SessionPresence implements logind.PresenceTarget.
func (a *App) SessionPresence(locked, idle bool) {
	a.attendance.mu.Lock()
	a.attendance.sessionLocked = locked
	a.attendance.sessionIdle = idle
	a.attendance.mu.Unlock()

	a.presenceChanged()
}

// PersonHere is whether somebody is at this machine.
func (a *App) PersonHere() bool {
	current := a.currentCore()
	if current == nil || current.engine.Away() {
		return false
	}

	a.attendance.mu.Lock()
	defer a.attendance.mu.Unlock()

	if a.attendance.sessionLocked || a.attendance.sessionIdle {
		return false
	}

	for _, idle := range a.attendance.idle {
		if !idle {
			return true
		}
	}

	return false
}

// presenceChanged tells the peer channel, so that the machines watching this
// one hear it at once.
func (a *App) presenceChanged() {
	if current := a.currentCore(); current != nil && current.peer != nil {
		current.peer.PresenceChanged()
	}
}
