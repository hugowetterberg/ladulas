package desktop

import "github.com/hugowetterberg/ladulas/pkg/bridge"

// The gate, and the lock buttons that go with it (§10).
//
// The gate is deliberately plain: one field, one button, and a sentence
// saying what state the store is in and what that means — because the person
// reading it has just found that their agent stopped working and wants to
// know why before they want to know anything else.

// Gate is what the pane says for a store state.
type Gate struct {
	// Title is the pane's title bar, and Heading the panel's own.
	Title   string
	Heading string
	// Words say what the state means.
	Words string
	// Passphrase says there is a passphrase to type: a field and an Unlock
	// button. There is nothing to type one into before there is a store, or
	// with no daemon to hand it to, and no field is drawn then rather than
	// one that could only ever fail.
	Passphrase bool
	// Keychain offers the unlock that needs nothing typed, to an instance
	// enrolled for unlocking at login (decision I).
	Keychain bool
	// Warning is said in red when the store has no way in from here at all.
	Warning string
	// Open says there is nothing to unlock.
	Open bool
}

// The gate's words, per state. The desktop application is a client of a
// daemon (decision Z), so "there is nothing to be in a state" is a state it
// can be in — at login, before the user unit is up, and for as long as
// somebody has stopped it.
var gateWords = map[string]string{
	bridge.StateSealed: "The store is sealed. Its key is not in memory: the " +
		"agent offers no keys, and paired instances cannot reach this one.",
	bridge.StateLocked: "The store is locked. The keys are still here and a " +
		"paired approver can still answer for this machine; nothing here can.",
	bridge.StateUnlocked: "The store is unlocked.",
	bridge.StateNoStore: "This instance has no store yet. `ladulas init` " +
		"creates one, and the instance picks it up without restarting.",
	bridge.StateNotRunning: "No Ladulås daemon is listening on this machine. " +
		"The desktop application draws what a daemon tells it and answers " +
		"for it; it does not hold the keys itself. Start one with " +
		"`systemctl --user start ladulas`, and this window attaches to it " +
		"on its own.",
}

// GateOf is the panel for a store state.
func GateOf(lock bridge.LockView) Gate {
	gate := Gate{
		Title:   "Locked away",
		Heading: "Sealed",
		Words:   gateWords[lock.State],
	}

	switch lock.State {
	case bridge.StateNotRunning:
		gate.Title = "Nothing is running"
		gate.Heading = "Nothing is running"

		return gate
	case bridge.StateNoStore:
		gate.Heading = "No store yet"

		return gate
	case bridge.StateUnlocked:
		gate.Heading = "Unlocked"
		gate.Open = true

		return gate
	case bridge.StateLocked:
		gate.Heading = "Locked"
	}

	gate.Passphrase = true
	gate.Keychain = lock.KeyringEnrolled

	if !lock.Passphrase && !lock.KeyringEnrolled {
		gate.Warning = "This store has no passphrase wrapping and no " +
			"keychain entry. It cannot be opened here."
	}

	return gate
}

// LockActions are the buttons beside the store's state: lock, seal, or
// unlock, depending on where the store is now.
type LockActions struct {
	Lock   bool
	Seal   bool
	Unlock bool
}

// LockActionsOf is which of them a state allows. Nothing for a store not
// created yet, or a daemon not running: there is nothing to lock.
func LockActionsOf(lock bridge.LockView) LockActions {
	switch lock.State {
	case bridge.StateUnlocked:
		return LockActions{Lock: true, Seal: true}
	case bridge.StateLocked:
		return LockActions{Seal: true, Unlock: true}
	case bridge.StateSealed:
		return LockActions{Unlock: true}
	default:
		return LockActions{}
	}
}

// Passphrase is what was typed into the gate, as bytes so that it can be
// wiped once it has been sent.
//
// A Go string cannot be wiped, and the toolkit's entry holds one, which is
// no worse than the webview's input was. What this takes out is every copy
// this package makes: the bytes are wiped as soon as the call returns, and
// frontend.API wipes the encoded body it built from them.
type Passphrase []byte

// PassphraseOf copies typed text into bytes.
func PassphraseOf(text string) Passphrase {
	return Passphrase(text)
}

// Wipe overwrites the bytes.
func (p Passphrase) Wipe() {
	for i := range p {
		p[i] = 0
	}
}
