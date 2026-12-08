package desktop_test

import (
	"testing"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

func TestGatedAndGate(t *testing.T) {
	cases := []struct {
		lock       bridge.LockView
		gated      bool
		passphrase bool
		keychain   bool
		warning    bool
	}{
		{bridge.LockView{State: bridge.StateSealed, Passphrase: true}, true, true, false, false},
		{bridge.LockView{State: bridge.StateSealed, KeyringEnrolled: true}, true, true, true, false},
		{bridge.LockView{State: bridge.StateSealed}, true, true, false, true},
		{bridge.LockView{State: bridge.StateNotRunning}, true, false, false, false},
		{bridge.LockView{State: bridge.StateNoStore}, true, false, false, false},
		{bridge.LockView{State: bridge.StateLocked, Passphrase: true}, false, true, false, false},
		{bridge.LockView{State: bridge.StateUnlocked}, false, false, false, false},
	}

	for _, tc := range cases {
		if desktop.Gated(tc.lock) != tc.gated {
			t.Errorf("%s: gated %v", tc.lock.State, !tc.gated)
		}

		gate := desktop.GateOf(tc.lock)

		if gate.Words == "" || gate.Heading == "" || gate.Title == "" {
			t.Errorf("%s: no words: %+v", tc.lock.State, gate)
		}

		if gate.Passphrase != tc.passphrase || gate.Keychain != tc.keychain ||
			(gate.Warning != "") != tc.warning {
			t.Errorf("%s: %+v", tc.lock.State, gate)
		}
	}

	if desktop.GateOf(bridge.LockView{State: bridge.StateNotRunning}).Title != "Nothing is running" {
		t.Error("a daemon that is not running is not said so")
	}
}

func TestLockActions(t *testing.T) {
	cases := map[string]desktop.LockActions{
		bridge.StateUnlocked:   {Lock: true, Seal: true},
		bridge.StateLocked:     {Seal: true, Unlock: true},
		bridge.StateSealed:     {Unlock: true},
		bridge.StateNoStore:    {},
		bridge.StateNotRunning: {},
	}

	for state, want := range cases {
		if got := desktop.LockActionsOf(bridge.LockView{State: state}); got != want {
			t.Errorf("%s: %+v", state, got)
		}
	}
}

func TestPassphraseWipe(t *testing.T) {
	passphrase := desktop.PassphraseOf("correct horse")
	passphrase.Wipe()

	for _, b := range passphrase {
		if b != 0 {
			t.Fatalf("the passphrase survived its wipe: %q", passphrase)
		}
	}
}
