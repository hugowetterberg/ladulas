package app

import (
	"context"
	"errors"
	"testing"

	"github.com/hugowetterberg/ladulas/pkg/approval"
)

// screen is a front end somebody at this machine answers on, for presence's
// purposes: it never answers anything.
type screen struct{}

func (screen) ID() string {
	return "desktop"
}

func (screen) LocalPrompt() {}

func (screen) Decide(context.Context, *approval.Request) (*approval.Answer, error) {
	return nil, errors.New("the test does not answer")
}

// Somebody is here while a screen is attached and its person has not gone
// idle, and not while local approval is suspended or the session is locked
// or idle (decision CA).
func TestWhoIsAtThisMachine(t *testing.T) {
	a := newConfiguredApp(t)

	if a.PersonHere() {
		t.Fatal("nobody is attached, and somebody is here")
	}

	unregister := a.RegisterApprover(screen{})
	defer unregister()

	first, detachFirst := a.attach()
	defer detachFirst()

	if !a.PersonHere() {
		t.Fatal("a screen that has said nothing counts as somebody")
	}

	if err := a.reportPresence(first, true); err != nil {
		t.Fatal(err)
	}

	if a.PersonHere() {
		t.Error("the only screen's person went idle, and somebody is still here")
	}

	second, detachSecond := a.attach()

	if !a.PersonHere() {
		t.Error("a second screen that has said nothing is somebody")
	}

	detachSecond()

	if err := a.reportPresence(second, false); !errors.Is(err, errNoSuchAttachment) {
		t.Errorf("a report about a detached stream: %v", err)
	}

	if err := a.reportPresence(first, false); err != nil {
		t.Fatal(err)
	}

	a.SessionPresence(true, false)

	if a.PersonHere() {
		t.Error("the session is locked, and somebody is here")
	}

	a.SessionPresence(false, true)

	if a.PersonHere() {
		t.Error("the session is idle, and somebody is here")
	}

	a.SessionPresence(false, false)

	if err := a.SoftLock("the test"); err != nil {
		t.Fatal(err)
	}

	if a.PersonHere() {
		t.Error("local approval is suspended, and somebody is here")
	}
}
