package desktopui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/trust"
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

// What the window is told carries instants (decision CE), and a page says how
// long ago or how long left by its own clock, moving the words in place as
// the clock moves: a machine's "last seen" on Home and a parked key's time
// left on Keys, with no event and no page built again.
func TestAPageSaysItsTimesByTheClock(t *testing.T) {
	lock := &fakeLock{state: bridge.StateUnlocked, passphrase: "x"}
	u, _, onUI := newUI(t, bridge.Options{Lock: lock})

	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	onUI(func() {
		u.clock = func() time.Time { return now }
	})

	poll(u)

	in := read(onUI, func() bridge.InstanceView { return u.in })
	in.Peers = []bridge.PeerView{{
		Name: "phone", Fingerprint: "SHA256:phone", State: trust.LastSeenWords,
		LastSeenAt: now.Add(-4 * time.Minute).Format(time.RFC3339),
	}}
	in.LocalKeys = []bridge.LocalKeyView{{
		Fingerprint: "SHA256:parked", Label: "parked",
		Expires:   "Tue, 15 Dec 2026 12:31:00 UTC",
		ExpiresAt: now.Add(2*time.Hour + 31*time.Minute).Format(time.RFC3339),
	}}

	u.Observed(desktop.Observed{Topic: desktop.TopicPeers, Arrived: time.Now(), Instance: in})
	u.Observed(desktop.Observed{Topic: desktop.TopicKeys, Arrived: time.Now(), Instance: in})
	u.Wait()

	pills := func() string {
		return read(onUI, func() string {
			var out []string

			walk(u.page, func(o fyne.CanvasObject) {
				if p, ok := o.(*kit.Pill); ok {
					out = append(out, p.Text())
				}
			})

			return strings.Join(out, "\n")
		})
	}

	tick := func(by time.Duration) {
		onUI(func() {
			now = now.Add(by)
			u.clocks.tick(u.now())
		})
	}

	home := read(onUI, func() any { return u.page })

	if got := pills(); !strings.Contains(got, "last seen 4m ago") {
		t.Fatalf("Home's machine says %q", got)
	}

	tick(time.Hour)

	if got := pills(); !strings.Contains(got, "last seen 1h ago") {
		t.Errorf("an hour later Home's machine says %q", got)
	}

	if read(onUI, func() any { return u.page }) != home {
		t.Error("the clock built Home again")
	}

	onUI(func() {
		u.navigate(desktop.Route{Name: desktop.RouteKeys})
	})

	if got := read(onUI, func() string { return texts(u.page) }); !strings.Contains(got, "Goes in 1h 31m.") {
		t.Fatalf("Keys says %q", got)
	}

	tick(time.Hour)

	if got := read(onUI, func() string { return texts(u.page) }); !strings.Contains(got, "Goes in 31m.") {
		t.Errorf("an hour later Keys says %q", got)
	}
}

// TestASealBuildsNoPageBeforeTheGate: Home is up, and the seal's emptied lists
// and the lock arrive as the daemon sends them, lock first. The gate goes up
// on the lock, and the emptied lists after it build nothing under it.
func TestASealBuildsNoPageBeforeTheGate(t *testing.T) {
	lock := &fakeLock{state: bridge.StateUnlocked, passphrase: "x"}
	u, _, onUI := newUI(t, bridge.Options{Lock: lock})

	onUI(func() {
		u.navigate(desktop.Home)
	})
	poll(u)

	before := read(onUI, func() int { return u.builds })

	sealed := lockEvent(u, onUI, bridge.StateSealed)
	frontend.ForgetStore(&sealed.Instance)

	u.Observed(sealed)

	for _, topic := range []desktop.Topic{
		desktop.TopicPending, desktop.TopicPeers, desktop.TopicPairings,
		desktop.TopicKeys, desktop.TopicGrants,
	} {
		u.Observed(desktop.Observed{Topic: topic, Arrived: time.Now(), Instance: sealed.Instance})
	}

	u.Wait()

	if read(onUI, func() *gatePage { return u.gate }) == nil {
		t.Fatal("the seal did not put the gate up")
	}

	if built := read(onUI, func() int { return u.builds }) - before; built != 0 {
		t.Errorf("the seal built %d pages", built)
	}
}

// TestHidingTheWindowForgetsWhatAPageDraws: hidden, the window is told only
// the global topics, so what the others last said is not kept as if it were
// current; shown again, the page waits for them.
func TestHidingTheWindowForgetsWhatAPageDraws(t *testing.T) {
	lock := &fakeLock{state: bridge.StateUnlocked, passphrase: "x"}
	u, _, onUI := newUI(t, bridge.Options{Lock: lock})

	poll(u)

	onUI(func() {
		u.visible(true)
		u.visible(false)
	})

	have := read(onUI, func() []desktop.Topic {
		var out []desktop.Topic

		for topic := range u.have {
			out = append(out, topic)
		}

		return out
	})

	for _, topic := range have {
		if !slices.Contains(desktop.GlobalTopics, topic) {
			t.Errorf("a hidden window still holds %v", topic)
		}
	}

	if !slices.Contains(have, desktop.TopicLock) {
		t.Error("a hidden window forgot the lock")
	}
}
