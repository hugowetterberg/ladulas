package desktopui

import (
	"testing"
	"time"

	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// lockEvent is the lock topic saying state, over what the window last drew
// from the stream.
func lockEvent(u *UI, onUI func(func()), state string) desktop.Observed {
	in := read(onUI, func() bridge.InstanceView { return u.in })
	in.Lock = &bridge.LockView{State: state, Passphrase: true}

	return desktop.Observed{
		Topic:    ladulasv1.ObserveTopic_OBSERVE_TOPIC_LOCK,
		Arrived:  time.Now(),
		Instance: in,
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
// stream reaches the gate and the sidebar in the same pass it arrives in
// (decision CE); unlocking takes the gate down and
// draws the page after it; and the stream breaking leaves the gate to what the
// desktop knows without it.
func TestALockEventPutsTheGateUpAtOnce(t *testing.T) {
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
	u.Observed(lockEvent(u, onUI, bridge.StateSealed))

	if read(onUI, func() *gatePage { return u.gate }) == nil {
		t.Fatal("a seal from the stream did not put the gate up")
	}

	if state := read(onUI, func() string { return sidebarState(u) }); state != bridge.StateSealed {
		t.Errorf("the sidebar says %q", state)
	}

	// Open again: the gate comes down, and the page is drawn after it.
	u.Observed(lockEvent(u, onUI, bridge.StateUnlocked))

	if read(onUI, func() *gatePage { return u.gate }) != nil {
		t.Fatal("an unlock from the stream left the gate up")
	}

	u.Wait()

	if page := read(onUI, func() string { return texts(u.page) }); page == "" {
		t.Error("no page was drawn once the gate came down")
	}

	// The stream breaking: the desktop says what it knows without it, the
	// daemon not running, and the gate says so.
	lost := lockEvent(u, onUI, bridge.StateNotRunning)
	lost.Lost = true

	u.Observed(lost)
	u.Wait()

	if read(onUI, func() *gatePage { return u.gate }) == nil {
		t.Error("with the stream gone and no daemon, the gate is down")
	}
}

// TestALockEventBeforeAnythingElse: a sealed store is gated from the lock
// topic alone, before any other topic has arrived.
func TestALockEventBeforeAnythingElse(t *testing.T) {
	lock := &fakeLock{state: bridge.StateSealed, passphrase: "x"}
	u, _, onUI := newUI(t, bridge.Options{Lock: lock})

	event := lockEvent(u, onUI, bridge.StateSealed)

	onUI(func() {
		u.observed(event)

		if u.gate == nil {
			t.Error("the gate waited for the other topics")
		}
	})

	u.Wait()
}

// TestAnEventBuildsOnlyThePagesThatLayItOut: an event for a topic a page lays
// out builds it again when it changed what the page shows; one it does not
// lay out, or one that changes nothing, leaves the page object alone.
func TestAnEventBuildsOnlyThePagesThatLayItOut(t *testing.T) {
	lock := &fakeLock{state: bridge.StateUnlocked, passphrase: "x"}
	u, _, onUI := newUI(t, bridge.Options{Lock: lock})

	poll(u)

	event := func(topic desktop.Topic, change func(*bridge.InstanceView)) {
		in := read(onUI, func() bridge.InstanceView { return u.in })
		change(&in)
		u.Observed(desktop.Observed{Topic: topic, Arrived: time.Now(), Instance: in})
		u.Wait()
	}

	page := func() any {
		return read(onUI, func() any { return u.page })
	}

	onUI(func() {
		u.navigate(desktop.Route{Name: desktop.RouteKeys})
	})

	keys := page()

	// The same keys again: nothing to build.
	event(desktop.TopicKeys, func(*bridge.InstanceView) {})

	if page() != keys {
		t.Fatal("an event that changed nothing built Keys again")
	}

	// A machine coming online is the sidebar's, not the Keys page's.
	event(desktop.TopicPeers, func(in *bridge.InstanceView) {
		in.Peers = []bridge.PeerView{{Name: "guppy", Fingerprint: "SHA256:guppy", State: "connected"}}
	})

	if page() != keys {
		t.Fatal("a machine built Keys again, which does not draw machines")
	}

	if got := read(onUI, func() int { return len(u.nav.drawn) }); got != 1 {
		t.Errorf("the sidebar lists %d machines", got)
	}

	// A key parked is the Keys page's.
	event(desktop.TopicKeys, func(in *bridge.InstanceView) {
		in.LocalKeys = []bridge.LocalKeyView{{Fingerprint: "SHA256:parked", Label: "parked"}}
	})

	if page() == keys {
		t.Fatal("a parked key did not build Keys again")
	}

	// On Home, a grant's uses move in place.
	onUI(func() {
		u.navigate(desktop.Home)
	})

	event(desktop.TopicGrants, func(in *bridge.InstanceView) {
		in.Grants = []bridge.GrantSummaryView{{ID: "g1", Description: "Sign commits", UseCount: 1}}
	})

	home := page()

	event(desktop.TopicGrants, func(in *bridge.InstanceView) {
		in.Grants = []bridge.GrantSummaryView{{ID: "g1", Description: "Sign commits", UseCount: 2}}
	})

	if page() != home {
		t.Error("a grant being used built Home again")
	}
}
