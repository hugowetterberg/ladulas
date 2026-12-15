package frontend

import (
	"github.com/hugowetterberg/ladulas/internal/child"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// LockViewOf is the lock topic of an Observe stream (decision CE) as the
// window draws a store state: the same view Status gives the gate, so that a
// state pushed and a state asked for read alike.
func LockViewOf(lock *ladulasv1.ObservedLock) bridge.LockView {
	return bridge.LockView{
		State:           bridge.StateWord(lock.GetState()),
		Reason:          lock.GetReason(),
		Passphrase:      lock.GetPassphraseWrapping(),
		KeyringEnrolled: lock.GetKeyringEnrolled(),
	}
}

// ChildViews is the daemon's children as the window and the tray draw them
// (decision BO), from Status or from the children topic.
func ChildViews(children []*ladulasv1.ChildStatus) []bridge.ChildView {
	var out []bridge.ChildView

	for _, c := range children {
		out = append(out, bridge.ChildView{
			Name:     c.GetName(),
			State:    child.StateWord(c.GetState()),
			Reason:   c.GetReason(),
			Pid:      c.GetPid(),
			Restarts: c.GetRestarts(),
			LastExit: c.GetLastExit(),
		})
	}

	return out
}
