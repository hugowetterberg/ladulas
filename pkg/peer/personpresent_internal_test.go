package peer

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// shortenWakeDelays makes the waits before a push short enough for a test, and
// puts them back afterwards.
func shortenWakeDelays(t *testing.T, delay, present time.Duration) {
	t.Helper()

	previousDelay, previousPresent := wakeDelay, presentWakeDelay
	wakeDelay, presentWakeDelay = delay, present

	t.Cleanup(func() {
		wakeDelay, presentWakeDelay = previousDelay, previousPresent
	})
}

// A laptop that says somebody is at it is heard by the machine it approves
// for, and so is its saying that they left (decision CA).
func TestAnApproversPresenceReachesTheRequester(t *testing.T) {
	laptop := newInstance(t, "laptop")
	requester := newInstance(t, "builder")

	pair(t, laptop, requester)
	waitLinked(t, requester, laptop.identity.Fingerprint())

	var here atomic.Bool

	laptop.node.SetPresence(here.Load)

	if requester.node.PersonPresent() {
		t.Fatal("nobody is at either machine, and the requester thinks somebody is")
	}

	here.Store(true)
	laptop.node.PresenceChanged()

	waitUntil(t, "the requester to hear somebody is at the laptop",
		requester.node.PersonPresent)

	here.Store(false)
	laptop.node.PresenceChanged()

	waitUntil(t, "the requester to hear they left", func() bool {
		return !requester.node.PersonPresent()
	})
}

// While somebody is at a screen that shows the request, the phone is not
// pushed at once — and it still is once the card has waited (decision CA).
func TestPresenceHoldsAPushBackWithoutCancellingIt(t *testing.T) {
	shortenWakeDelays(t, 20*time.Millisecond, 800*time.Millisecond)

	rig := newTestRelay(t)

	phone := newPhone(t, "phone")
	requester := newInstance(t, "builder")

	phoneWakeups := withWakeups(phone)
	requesterWakeups := withWakeups(requester)

	scanQR(t, requester, phone)
	registerPhone(t, phone, phoneWakeups, rig)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	phone.node.AnnounceWakeups(ctx)
	waitRoute(t, requesterWakeups, phone.identity.Fingerprint())

	requester.drop()
	requester.node.SetPresence(func() bool {
		return true
	})

	go func() {
		if _, err := requester.engine.Submit(ctx, gitRequest()); err != nil &&
			ctx.Err() == nil {
			t.Errorf("submit: %v", err)
		}
	}()

	rig.quiet(t, 500*time.Millisecond)

	rig.waitPush(t)
}

// A request settled before its push was due is not pushed at all: the second
// a push waits is for exactly the answers that need nobody (decision CA).
func TestARequestSettledBeforeItsPushIsNotPushed(t *testing.T) {
	shortenWakeDelays(t, 700*time.Millisecond, 700*time.Millisecond)

	rig := newTestRelay(t)

	phone := newPhone(t, "phone")
	requester := newInstance(t, "builder")

	phoneWakeups := withWakeups(phone)
	requesterWakeups := withWakeups(requester)

	scanQR(t, requester, phone)
	registerPhone(t, phone, phoneWakeups, rig)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	phone.node.AnnounceWakeups(ctx)
	waitRoute(t, requesterWakeups, phone.identity.Fingerprint())

	requester.drop()

	// The requester gives up a moment after asking, which unparks the request
	// the way an answer from elsewhere would.
	asked, giveUp := context.WithCancel(ctx)

	done := make(chan struct{})

	go func() {
		defer close(done)

		_, _ = requester.engine.Submit(asked, gitRequest())
	}()

	waitForParked(t, requester, phone.identity.Fingerprint())
	giveUp()
	<-done

	rig.quiet(t, 1500*time.Millisecond)
}
