package desktop_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

func instance() bridge.InstanceView {
	return bridge.InstanceView{
		Name:        "guppy",
		Fingerprint: localFingerprint,
		Keys:        []bridge.KeyView{*testKey()},
		Peers:       []bridge.PeerView{{Name: "buildbox", State: "connected"}},
		Recent:      []bridge.ActivityView{{Title: "Sign a commit", Outcome: "approved"}},
		Lock:        &bridge.LockView{State: bridge.StateUnlocked},
	}
}

func TestStampIsStableAndFollowsWhatAScreenDraws(t *testing.T) {
	home := desktop.Route{Name: desktop.RouteHome}
	keys := desktop.Route{Name: desktop.RouteKeys}
	settings := desktop.Route{Name: desktop.RouteSettings}

	before := desktop.Snapshot{Instance: instance()}
	again := desktop.Snapshot{Instance: instance()}

	for _, route := range []desktop.Route{home, keys, settings} {
		if !before.Stamp(route).Equal(again.Stamp(route)) {
			t.Errorf("%s: two equal readings stamp differently", route.Name)
		}

		if desktop.Repaint(route, before.Stamp(route), again) {
			t.Errorf("%s: a reading that found nothing new repaints", route.Name)
		}
	}

	// A peer's state moving is Home's business and not the Keys screen's.
	moved := instance()
	moved.Peers[0].State = "offline"
	after := desktop.Snapshot{Instance: moved}

	if !desktop.Repaint(home, before.Stamp(home), after) {
		t.Error("Home did not repaint for a peer it lists")
	}

	if desktop.Repaint(keys, before.Stamp(keys), after) {
		t.Error("Keys repainted for a peer it does not draw")
	}

	if before.Equal(after) {
		t.Error("two different readings are equal")
	}

	// A stamp is of one screen.
	if before.Stamp(home).Equal(before.Stamp(keys)) {
		t.Error("two screens share a stamp")
	}
}

func TestHomeDoesNotRepaintForAGrantBeingUsed(t *testing.T) {
	home := desktop.Route{Name: desktop.RouteHome}

	in := instance()
	in.Grants = []bridge.GrantSummaryView{{ID: "g1", Description: "Sign commits", UseCount: 1}}
	before := desktop.Snapshot{Instance: in}

	used := instance()
	used.Grants = []bridge.GrantSummaryView{{
		ID: "g1", Description: "Sign commits", UseCount: 2,
		Uses: []bridge.GrantUseView{{RequestID: "r2", Kind: "git_sign"}},
	}}

	if desktop.Repaint(home, before.Stamp(home), desktop.Snapshot{Instance: used}) {
		t.Error("Home repainted for a grant's uses, which it moves in place")
	}

	// The reading still differs, so it is delivered and the count can move.
	if before.Equal(desktop.Snapshot{Instance: used}) {
		t.Error("a reading with a new use compares equal, so it would never be delivered")
	}

	extended := instance()
	extended.Grants = []bridge.GrantSummaryView{{ID: "g1", Description: "Sign commits", UseCount: 1, ExpiresAt: "later"}}

	if !desktop.Repaint(home, before.Stamp(home), desktop.Snapshot{Instance: extended}) {
		t.Error("Home did not repaint for a grant that changed otherwise")
	}
}

func TestStampNeverRepaintsTheScreensThatOwnTheirData(t *testing.T) {
	moved := instance()
	moved.Recent = nil
	moved.Peers = nil
	moved.Keys = nil

	before := desktop.Snapshot{Instance: instance()}
	after := desktop.Snapshot{Instance: moved}

	for _, route := range []desktop.Route{
		{Name: desktop.RoutePair},
		{Name: desktop.RouteRequest, ID: "req"},
		{Name: desktop.RouteActivity, ID: "decision"},
		{Name: desktop.RoutePeer, ID: peerFingerprint},
	} {
		if desktop.Live(route) {
			t.Errorf("%+v is live", route)
		}

		if desktop.Repaint(route, before.Stamp(route), after) {
			t.Errorf("%+v repainted", route)
		}
	}

	activity := desktop.Route{Name: desktop.RouteActivity}
	if !desktop.Repaint(activity, before.Stamp(activity), after) {
		t.Error("the activity list did not repaint for a new decision")
	}
}

// TestStampCoversTheSheetsCards: the settings cards and the parked keys
// repaint their screens when they move.
func TestStampCoversTheSheetsCards(t *testing.T) {
	keys := desktop.Route{Name: desktop.RouteKeys}
	settings := desktop.Route{Name: desktop.RouteSettings}
	before := desktop.Snapshot{Instance: instance()}

	parked := instance()
	parked.LocalKeys = []bridge.LocalKeyView{{Fingerprint: "SHA256:parked"}}

	if !desktop.Repaint(keys, before.Stamp(keys), desktop.Snapshot{Instance: parked}) {
		t.Error("Keys did not repaint for a parked key")
	}

	for name, change := range map[string]func(*bridge.InstanceView){
		"listen": func(in *bridge.InstanceView) {
			in.Listen = &bridge.ListenView{Spec: "auto"}
		},
		"tunnel": func(in *bridge.InstanceView) {
			in.Tunnel = &bridge.TunnelView{Enabled: true}
		},
		"unlock at login": func(in *bridge.InstanceView) {
			in.UnlockAtLogin = &bridge.UnlockAtLoginView{Enrolled: true}
		},
	} {
		moved := instance()
		change(&moved)

		if !desktop.Repaint(settings, before.Stamp(settings), desktop.Snapshot{Instance: moved}) {
			t.Errorf("Settings did not repaint for %s", name)
		}
	}
}

func TestSnapshotEqualComparesErrors(t *testing.T) {
	a := desktop.Snapshot{Err: errors.New("broken")}
	b := desktop.Snapshot{Err: errors.New("broken")}
	c := desktop.Snapshot{Err: errors.New("broken differently")}

	if !a.Equal(b) || a.Equal(c) || a.Equal(desktop.Snapshot{}) {
		t.Error("readings that failed compare wrongly")
	}
}

// recorder collects what a poller hands on.
type recorder struct {
	mu   sync.Mutex
	seen []desktop.Snapshot
	got  chan struct{}
}

func (r *recorder) deliver(s desktop.Snapshot) {
	r.mu.Lock()
	r.seen = append(r.seen, s)
	r.mu.Unlock()

	r.got <- struct{}{}
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return len(r.seen)
}

func TestPollerDeliversOnlyWhatChangedAndOnlyWhileShown(t *testing.T) {
	var (
		mu    sync.Mutex
		reads int
		name  = "guppy"
	)

	read := func() (bridge.InstanceView, error) {
		mu.Lock()
		defer mu.Unlock()

		reads++

		return bridge.InstanceView{Name: name}, nil
	}

	rec := &recorder{got: make(chan struct{}, 16)}
	poller := desktop.NewPoller(5*time.Millisecond, read, rec.deliver)

	poller.Show(context.Background())
	poller.Show(context.Background())

	wait(t, rec.got)

	// Several more readings of the same instance hand on nothing.
	time.Sleep(40 * time.Millisecond)

	if rec.count() != 1 {
		t.Errorf("%d readings handed on for one instance", rec.count())
	}

	mu.Lock()
	name = "guppy renamed"
	mu.Unlock()

	wait(t, rec.got)

	poller.Hide()

	mu.Lock()
	stopped := reads
	mu.Unlock()

	time.Sleep(30 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()

	if reads != stopped {
		t.Errorf("the poller read %d more times after it was hidden", reads-stopped)
	}

	// Hiding twice is nothing.
	poller.Hide()
}

func TestPollerNowDeliversEvenWhenNothingMoved(t *testing.T) {
	read := func() (bridge.InstanceView, error) {
		return bridge.InstanceView{Name: "guppy"}, nil
	}

	rec := &recorder{got: make(chan struct{}, 4)}
	poller := desktop.NewPoller(time.Hour, read, rec.deliver)

	poller.Now()
	poller.Now()

	if rec.count() != 2 {
		t.Errorf("%d readings handed on, want both", rec.count())
	}

	if desktop.NewPoller(0, read, rec.deliver) == nil {
		t.Error("no poller at the default interval")
	}
}

func wait(t *testing.T, ch <-chan struct{}) {
	t.Helper()

	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("nothing was handed on")
	}
}
