package desktopui

import (
	"testing"
	"time"

	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

func lockEvent(state string) desktop.Observed {
	return desktop.Observed{
		Topic:   ladulasv1.ObserveTopic_OBSERVE_TOPIC_LOCK,
		Arrived: time.Now(),
		Lock:    bridge.LockView{State: state, Passphrase: true},
	}
}

// sidebarState is the line under the instance's name.
func sidebarState(u *UI) string {
	seg, ok := u.nav.state.Segments[0].(*widget.TextSegment)
	if !ok {
		return ""
	}

	return seg.Text
}

// TestALockEventPutsTheGateUpAtOnce: the store's state from the Observe
// stream reaches the gate and the sidebar in the same pass it arrives in,
// without the instance being read or a page being built (decision CE). And a
// reading that set out before the seal does not take the gate down again: the
// stream's word wins until the stream breaks.
func TestALockEventPutsTheGateUpAtOnce(t *testing.T) {
	// The stub's store says open throughout: every reading below is one
	// that set out before the seal the stream reports.
	lock := &fakeLock{state: bridge.StateUnlocked, passphrase: "x"}
	u, _, onUI := newUI(t, bridge.Options{Lock: lock})

	onUI(func() {
		u.navigate(desktop.Home)
	})
	poll(u)

	if read(onUI, func() *gatePage { return u.gate }) != nil {
		t.Fatal("the gate is up over an open store")
	}

	// Observed hands itself to the UI goroutine, which in these tests is
	// the calling one: when it returns, what it drew is drawn.
	u.Observed(lockEvent(bridge.StateSealed))

	if read(onUI, func() *gatePage { return u.gate }) == nil {
		t.Fatal("a seal from the stream did not put the gate up")
	}

	if state := read(onUI, func() string { return sidebarState(u) }); state != bridge.StateSealed {
		t.Errorf("the sidebar says %q", state)
	}

	// The reading the event asked for, and another, both from before.
	u.Wait()
	poll(u)

	if read(onUI, func() *gatePage { return u.gate }) == nil {
		t.Fatal("a reading older than the stream took the gate down")
	}

	// Open again: the gate comes down, and the page is drawn after it.
	u.Observed(lockEvent(bridge.StateUnlocked))

	if read(onUI, func() *gatePage { return u.gate }) != nil {
		t.Fatal("an unlock from the stream left the gate up")
	}

	u.Wait()

	if page := read(onUI, func() string { return texts(u.page) }); page == "" {
		t.Error("no page was drawn once the gate came down")
	}

	// The stream breaking hands the store's state back to the readings.
	u.Observed(lockEvent(bridge.StateSealed))

	if read(onUI, func() *gatePage { return u.gate }) == nil {
		t.Fatal("a second seal did not put the gate up")
	}

	u.Observed(desktop.Observed{Topic: ladulasv1.ObserveTopic_OBSERVE_TOPIC_LOCK, Arrived: time.Now(), Lost: true})
	u.Wait()

	if read(onUI, func() *gatePage { return u.gate }) != nil {
		t.Error("with the stream gone, the reading's open store left the gate up")
	}
}

// TestALockEventBeforeAnyReading: a sealed store is gated from the stream
// alone, before the first reading has come back.
func TestALockEventBeforeAnyReading(t *testing.T) {
	lock := &fakeLock{state: bridge.StateSealed, passphrase: "x"}
	u, _, onUI := newUI(t, bridge.Options{Lock: lock})

	// No reading may land during the check: the poller is not running,
	// and this keeps the event's own request for one from being answered
	// first.
	onUI(func() {
		u.observed(lockEvent(bridge.StateSealed))

		if u.read {
			t.Fatal("the test read the instance")
		}

		if u.gate == nil {
			t.Error("the gate waited for a reading")
		}
	})

	u.Wait()
}
