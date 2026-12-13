package desktop_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// fakePairing is a host that displays codes: one at a time, its PIN counted
// up so that a new one is told from the last.
type fakePairing struct {
	mu      sync.Mutex
	current *bridge.Invitation
	pins    int
	intents []trust.Tier
	stops   int
}

func (f *fakePairing) Invite(_ context.Context, intent trust.Tier, _ bool) (bridge.Invitation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.pins++
	f.intents = append(f.intents, intent)
	f.current = &bridge.Invitation{
		PIN:      []string{"123456", "654321", "111222"}[(f.pins-1)%3],
		Code:     "ABCDE-FGHJK",
		FullCode: "ladulas-pair:full-code",
		Intent:   intent,
		Expires:  time.Date(2026, 12, 8, 15, 4, 0, 0, time.UTC),
	}

	return *f.current, nil
}

func (f *fakePairing) Invitation() (bridge.Invitation, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.current == nil {
		return bridge.Invitation{}, false
	}

	return *f.current, true
}

func (f *fakePairing) Stop() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.stops++
	f.current = nil
}

// spend is the attempts at the code on display running out.
func (f *fakePairing) spend() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.current.Attempts = append(f.current.Attempts,
		bridge.PairingAttempt{Source: "192.168.1.9", Outcome: "wrong PIN"})
	f.current.Ended = "Five wrong PINs: something is guessing."
}

// fakeNearby is a host's list of machines showing a PIN.
type fakeNearby struct {
	mu      sync.Mutex
	entries []bridge.NearbyView
	lists   int
	stops   int
	joins   []string
}

func (f *fakeNearby) List(context.Context) ([]bridge.NearbyView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.lists++

	return slices.Clone(f.entries), nil
}

func (f *fakeNearby) Join(_ context.Context, id, pin string) (bridge.JoinView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.joins = append(f.joins, id+"/"+pin)

	return bridge.JoinView{Message: "desk answered."}, nil
}

func (f *fakeNearby) Stop() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.stops++
}

func (f *fakeNearby) counts() (lists, stops int, joins []string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.lists, f.stops, slices.Clone(f.joins)
}

func pairingAPI(pairing *fakePairing, nearby bridge.Nearby) *frontend.API {
	opts := bridge.Options{
		Name:    "workstation",
		Pairing: pairing,
		Join: func(context.Context, string, string) (bridge.JoinView, error) {
			return bridge.JoinView{}, nil
		},
	}
	if nearby != nil {
		opts.Nearby = nearby
	}

	return frontend.NewAPI(bridge.NewSession(opts).Handler())
}

func TestPairingStages(t *testing.T) {
	host := &fakePairing{}
	p := desktop.NewPairing(pairingAPI(host, nil), nil)

	if err := p.Load(); err != nil {
		t.Fatalf("load with nothing on display: %v", err)
	}

	if stage := p.View().Stage; stage != desktop.PairChoosing {
		t.Fatalf("nothing on display is stage %v", stage)
	}

	if err := p.Invite("mutual", true); err != nil {
		t.Fatalf("invite: %v", err)
	}

	view := p.View()
	if view.Stage != desktop.PairDisplaying || view.Invitation.PIN != "123 456" {
		t.Fatalf("after inviting: %+v", view)
	}

	if groups := desktop.PINGroups(view.Invitation); !slices.Equal(groups, []string{"123", "456"}) {
		t.Errorf("the PIN is grouped %q", groups)
	}

	if got := desktop.Expiry(view.Invitation, time.UTC); got != "Good until 15:04, once, and then it is spent." {
		t.Errorf("the expiry says %q", got)
	}

	// A screen reopened over a live code shows it rather than spending
	// another.
	again := desktop.NewPairing(pairingAPI(host, nil), nil)
	if err := again.Load(); err != nil || again.View().Invitation.PIN != "123 456" {
		t.Fatalf("a reopened screen: %v, %+v", err, again.View())
	}

	// Nothing that changes the screen is no change.
	if changed, err := p.Refresh(); changed || err != nil {
		t.Errorf("an unchanged invitation refreshed %v, %v", changed, err)
	}

	host.spend()

	changed, err := p.Refresh()
	if !changed || err != nil {
		t.Fatalf("spent attempts refreshed %v, %v", changed, err)
	}

	view = p.View()
	if view.Stage != desktop.PairEnded || len(view.Invitation.Attempts) != 1 {
		t.Fatalf("spent attempts: %+v", view)
	}

	// The way on is a new PIN for the same pairing.
	if err := p.Again(); err != nil {
		t.Fatalf("again: %v", err)
	}

	view = p.View()
	if view.Stage != desktop.PairDisplaying || view.Invitation.PIN != "654 321" {
		t.Fatalf("a new PIN: %+v", view)
	}

	if !slices.Equal(host.intents, []trust.Tier{trust.TierTrusted, trust.TierTrusted}) {
		t.Errorf("the intents asked for were %v", host.intents)
	}

	if err := p.Stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}

	if p.View().Stage != desktop.PairChoosing {
		t.Error("Stop did not go back to the question")
	}

	// Withdrawn elsewhere: the next reading goes back to the question.
	if err := p.Invite("approver", true); err != nil {
		t.Fatalf("invite: %v", err)
	}

	host.Stop()

	if changed, err := p.Refresh(); !changed || err != nil || p.View().Stage != desktop.PairChoosing {
		t.Errorf("a code withdrawn elsewhere: %v, %v, %+v", changed, err, p.View())
	}
}

func TestPairingNearby(t *testing.T) {
	host := &fakePairing{}
	nearby := &fakeNearby{entries: []bridge.NearbyView{
		{ID: "a", Name: "desk", Address: "192.168.1.20:7443", Interface: "wlan0"},
	}}
	p := desktop.NewPairing(pairingAPI(host, nearby), nil)

	if !p.RefreshNearby() {
		t.Fatal("the first list was no change")
	}

	if p.RefreshNearby() {
		t.Error("the same list again was a change")
	}

	p.Pick("a")

	if picked := p.View().Picked; picked == nil || picked.ID != "a" {
		t.Fatalf("picked %+v", picked)
	}

	// A second machine claims the name: both are marked, and neither is
	// chosen for anybody.
	nearby.mu.Lock()
	nearby.entries = []bridge.NearbyView{
		{ID: "a", Name: "desk", Address: "192.168.1.20:7443", Duplicate: true},
		{ID: "b", Name: "desk", Address: "192.168.1.66:7443", Duplicate: true},
	}
	nearby.mu.Unlock()

	if !p.RefreshNearby() {
		t.Fatal("a duplicate appearing was no change")
	}

	view := p.View()
	if !view.Duplicates() || view.Picked == nil || view.Picked.ID != "a" {
		t.Fatalf("with a duplicate: %+v", view)
	}

	if where := desktop.Where(view.Nearby[1]); where != "192.168.1.66:7443 — another machine has this name" {
		t.Errorf("a duplicate's line is %q", where)
	}

	joined, err := p.JoinNearby(" 123456 ")
	if err != nil || desktop.JoinedSays(joined) != "desk answered." {
		t.Fatalf("join: %v, %+v", err, joined)
	}

	if _, _, joins := nearby.counts(); !slices.Equal(joins, []string{"a/123456"}) {
		t.Errorf("the joins were %v", joins)
	}

	// The picked entry leaving the list unpicks it.
	nearby.mu.Lock()
	nearby.entries = nearby.entries[1:]
	nearby.mu.Unlock()

	p.RefreshNearby()

	if p.View().Picked != nil {
		t.Error("an entry gone from the list is still picked")
	}

	// A PIN on display takes the list away, and the host stops looking.
	if err := p.Invite("approver", true); err != nil {
		t.Fatalf("invite: %v", err)
	}

	lists, stops, _ := nearby.counts()
	if stops != 1 {
		t.Errorf("showing a PIN stopped the list %d times", stops)
	}

	if p.RefreshNearby() {
		t.Error("the list was read with a PIN on display")
	}

	if again, _, _ := nearby.counts(); again != lists {
		t.Error("the list was asked for with a PIN on display")
	}

	// Leaving stops the invitation, and asks nothing afterwards.
	p.Leave()
	p.Leave()

	host.mu.Lock()
	hostStops := host.stops
	host.mu.Unlock()

	if hostStops != 1 {
		t.Errorf("leaving stopped the invitation %d times", hostStops)
	}

	if p.RefreshNearby() {
		t.Error("the list was read after leaving")
	}
}

func TestPairingLeaveStopsTheLease(t *testing.T) {
	nearby := &fakeNearby{}
	p := desktop.NewPairing(pairingAPI(&fakePairing{}, nearby), nil)

	p.RefreshNearby()
	p.Leave()

	if _, stops, _ := nearby.counts(); stops != 1 {
		t.Errorf("leaving the question stopped the list %d times", stops)
	}
}

func TestPairingWithoutNearby(t *testing.T) {
	p := desktop.NewPairing(pairingAPI(&fakePairing{}, nil), nil)

	if !p.RefreshNearby() {
		t.Fatal("a host that cannot list was no change")
	}

	if p.View().NearbyAvailable {
		t.Error("a host that cannot list still draws a list")
	}

	if p.RefreshNearby() {
		t.Error("a host that cannot list was asked again")
	}

	if _, err := p.JoinNearby("123456"); err == nil {
		t.Error("a join with nothing picked was sent")
	}
}

func TestPairingJoinIsOnePress(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{})

	var calls int

	var mu sync.Mutex

	api := frontend.NewAPI(bridge.NewSession(bridge.Options{
		Name: "workstation",
		Join: func(context.Context, string, string) (bridge.JoinView, error) {
			mu.Lock()
			calls++
			mu.Unlock()

			close(entered)
			<-release

			return bridge.JoinView{}, nil
		},
	}).Handler())

	p := desktop.NewPairing(api, nil)

	done := make(chan error, 1)

	go func() {
		_, err := p.Join("123456", "desk:7443")
		done <- err
	}()

	<-entered

	if _, err := p.Join("123456", "desk:7443"); !errors.Is(err, desktop.ErrJoining) {
		t.Errorf("a second press during a join: %v", err)
	}

	close(release)

	if err := <-done; err != nil {
		t.Fatalf("join: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()

	if calls != 1 {
		t.Errorf("two presses dialled %d times", calls)
	}
}
