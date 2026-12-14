package desktopui

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

const fullCode = "ladulas-pair:v2:the-full-code-with-an-identity-key-and-addresses"

// fakeInviter is a host that displays codes, one at a time, each with a
// PIN of its own.
type fakeInviter struct {
	mu      sync.Mutex
	current *bridge.Invitation
	pins    int
	intents []trust.Tier
	meshes  []bool
	stops   int
}

func (f *fakeInviter) Invite(_ context.Context, intent trust.Tier, mesh bool) (bridge.Invitation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.pins++
	f.intents = append(f.intents, intent)
	f.meshes = append(f.meshes, mesh)
	f.current = &bridge.Invitation{
		PIN:          []string{"123456", "654321"}[(f.pins-1)%2],
		Code:         "ABCDE-FGHJK",
		FullCode:     fullCode,
		Addresses:    []string{"192.168.1.20:7443", "100.64.0.9:7443"},
		Expires:      time.Now().Add(5 * time.Minute),
		Intent:       intent,
		Announcement: "Announced on this network as workstation.",
		OffNetwork:   "The full code also works from another network.",
	}

	return *f.current, nil
}

func (f *fakeInviter) Invitation() (bridge.Invitation, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.current == nil {
		return bridge.Invitation{}, false
	}

	return *f.current, true
}

func (f *fakeInviter) Stop() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.stops++
	f.current = nil
}

func (f *fakeInviter) spend() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.current.Attempts = append(f.current.Attempts,
		bridge.PairingAttempt{Source: "192.168.1.9", Outcome: "wrong PIN"})
	f.current.Ended = "The PIN was tried five times and got wrong. Something is guessing."
}

func (f *fakeInviter) counts() (stops int, intents []trust.Tier) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.stops, slices.Clone(f.intents)
}

// fakeNearby is a host's list of the machines showing a PIN.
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

	return bridge.JoinView{Message: "desk answered. Compare the fingerprints on the card."}, nil
}

func (f *fakeNearby) Stop() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.stops++
}

func (f *fakeNearby) set(entries ...bridge.NearbyView) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.entries = entries
}

func (f *fakeNearby) counts() (lists, stops int, joins []string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.lists, f.stops, slices.Clone(f.joins)
}

// pairUI is the window over a host that pairs, on Add a machine.
func pairUI(t *testing.T) (*UI, *fakeInviter, *fakeNearby, func(func()), *pairPage) {
	t.Helper()

	inviter := &fakeInviter{}
	nearby := &fakeNearby{}

	u, _, onUI := newUI(t, bridge.Options{
		Lock:    &fakeLock{state: bridge.StateUnlocked},
		Pairing: inviter,
		Nearby:  nearby,
		Join: func(context.Context, string, string) (bridge.JoinView, error) {
			return bridge.JoinView{}, nil
		},
	})

	poll(u)

	onUI(func() {
		u.navigate(desktop.Route{Name: desktop.RoutePair})
	})

	u.Wait()

	p := read(onUI, func() *pairPage { return u.pair })
	if p == nil {
		t.Fatal("Add a machine is not on screen")
	}

	return u, inviter, nearby, onUI, p
}

// pinTexts is the large text on a page: the PIN's groups.
func pinTexts(o fyne.CanvasObject) []string {
	var out []string

	walk(o, func(o fyne.CanvasObject) {
		if text, ok := o.(*canvas.Text); ok && text.TextSize == pinTextSize {
			out = append(out, text.Text)
		}
	})

	return out
}

// TestPairShowsAnInvitation: choosing what the pairing is for starts one,
// and the PIN, the QR and the full code are on screen; Copy puts the full
// code on the clipboard.
func TestPairShowsAnInvitation(t *testing.T) {
	u, inviter, _, onUI, p := pairUI(t)

	start := read(onUI, func() *kit.Button { return p.start })
	if !read(onUI, start.Disabled) {
		t.Error("Show a PIN is offered before the question is answered")
	}

	tap(t, u, onUI, read(onUI, func() *widget.Button { return button(p.obj, "Both machines are trusted") }))
	tap(t, u, onUI, start)

	if _, intents := inviter.counts(); !slices.Equal(intents, []trust.Tier{trust.TierTrusted}) {
		t.Fatalf("the pairings asked for were %v", intents)
	}

	// Bringing in the other machines is the default (decision BV).
	inviter.mu.Lock()
	meshes := slices.Clone(inviter.meshes)
	inviter.mu.Unlock()

	if !slices.Equal(meshes, []bool{true}) {
		t.Errorf("the pairing asked to bring in the others: %v", meshes)
	}

	if got := read(onUI, func() []string { return pinTexts(p.obj) }); !slices.Equal(got, []string{"123", "456"}) {
		t.Errorf("the PIN is drawn as %q", got)
	}

	qr := read(onUI, func() *canvas.Image { return p.qr })
	if qr == nil {
		t.Fatal("no QR")
	}

	want, err := bridge.QRImage(fullCode)
	if err != nil {
		t.Fatalf("draw the code: %v", err)
	}

	if qr.Image.Bounds() != want.Bounds() || qr.ScaleMode != canvas.ImageScalePixels ||
		qr.FillMode != canvas.ImageFillContain {
		t.Errorf("the QR is %v, scaled %v, filled %v", qr.Image.Bounds(), qr.ScaleMode, qr.FillMode)
	}

	if side := qr.MinSize().Width; side < qrMinSide || int(side)%want.Bounds().Dx() != 0 {
		t.Errorf("the QR is drawn %v across, for %d modules", side, want.Bounds().Dx())
	}

	if text := read(onUI, func() string { return p.fullCode.Text }); text != fullCode {
		t.Errorf("the full code reads %q", text)
	}

	// Read-only: typing and pasting change nothing.
	onUI(func() {
		test.Type(p.fullCode, "x")
		p.fullCode.TypedShortcut(&fyne.ShortcutPaste{Clipboard: u.App.Clipboard()})
	})

	if text := read(onUI, func() string { return p.fullCode.Text }); text != fullCode {
		t.Errorf("the full code was edited to %q", text)
	}

	page := read(onUI, func() string { return texts(p.obj) })
	for _, line := range []string{
		"Announced on this network", "also works from another network",
		desktop.OlderCodeLabel, "ABCDE-FGHJK", "100.64.0.9:7443",
		desktop.TerminalJoin, "Good until",
	} {
		if !strings.Contains(strings.ToLower(page), strings.ToLower(line)) {
			t.Errorf("the invitation does not say %q", line)
		}
	}

	tap(t, u, onUI, read(onUI, func() *kit.CopyButton { return p.copy }))

	if !read(onUI, p.copy.Copied) {
		t.Error("Copy does not say it copied")
	}

	if got := u.App.Clipboard().Content(); got != fullCode {
		t.Errorf("Copy put %q on the clipboard", got)
	}

	// Stop goes back to the question, which is the one built before.
	chooser := read(onUI, func() fyne.CanvasObject { return p.chooser })

	tap(t, u, onUI, read(onUI, func() *kit.Button { return p.stop }))

	if stops, _ := inviter.counts(); stops != 1 {
		t.Errorf("Stop reached the host %d times", stops)
	}

	if read(onUI, func() fyne.CanvasObject { return p.body.Objects[0] }) != chooser {
		t.Error("Stop did not go back to the question")
	}
}

// TestLeavingPairStops: leaving the page takes the code off display and
// lets go of the list, whichever page it is left for.
func TestLeavingPairStops(t *testing.T) {
	u, inviter, nearby, onUI, p := pairUI(t)

	if lists, _, _ := nearby.counts(); lists != 1 {
		t.Fatalf("the list was read %d times on arrival", lists)
	}

	onUI(func() {
		u.navigate(desktop.Home)
	})
	u.Wait()

	if _, stops, _ := nearby.counts(); stops != 1 {
		t.Errorf("leaving the question stopped the list %d times", stops)
	}

	if read(onUI, func() *pairPage { return u.pair }) != nil {
		t.Error("the page is still held after leaving")
	}

	// Polls after leaving ask nothing.
	p.poll()

	if lists, _, _ := nearby.counts(); lists != 1 {
		t.Errorf("a poll after leaving read the list (%d reads)", lists)
	}

	// Again, with a code on display, left for Settings.
	onUI(func() {
		u.navigate(desktop.Route{Name: desktop.RoutePair})
	})
	u.Wait()

	p = read(onUI, func() *pairPage { return u.pair })

	onUI(func() {
		p.choose("this-agent")
	})
	tap(t, u, onUI, read(onUI, func() *kit.Button { return p.start }))

	if _, ok := inviter.Invitation(); !ok {
		t.Fatal("no code went on display")
	}

	// The sidebar pressed again keeps the page and the code.
	onUI(func() {
		test.Tap(u.nav.add)
	})
	u.Wait()

	if read(onUI, func() *pairPage { return u.pair }) != p {
		t.Error("pressing Add a machine again rebuilt the page")
	}

	onUI(func() {
		u.navigate(desktop.Route{Name: desktop.RouteSettings})
	})
	u.Wait()

	if _, ok := inviter.Invitation(); ok {
		t.Error("leaving left the code on display")
	}
}

// TestNearbyMarksDuplicatesAndJoinsOnce: two machines with one name are
// both listed and both marked, with the warning; picking one reveals the
// box for its PIN, and one press is one join.
func TestNearbyMarksDuplicatesAndJoinsOnce(t *testing.T) {
	u, _, nearby, onUI, p := pairUI(t)

	if !strings.Contains(read(onUI, func() string { return texts(p.obj) }), "Looking… nothing yet") {
		t.Error("an empty list does not say it is looking")
	}

	nearby.set(
		bridge.NearbyView{ID: "a", Name: "desk", Address: "192.168.1.20:7443", Interface: "wlan0", Duplicate: true},
		bridge.NearbyView{ID: "b", Name: "desk", Address: "192.168.1.66:7443", Interface: "wlan0", Duplicate: true},
	)

	p.poll()

	page := read(onUI, func() string { return texts(p.obj) })
	if !strings.Contains(page, desktop.DuplicateWarning) {
		t.Error("two machines with one name are not warned about")
	}

	if strings.Count(page, "another machine has this name") != 2 {
		t.Error("the duplicates are not both marked")
	}

	if read(onUI, func() bool { return p.nearbyForm.Visible() }) {
		t.Error("the PIN box is up before anything was picked")
	}

	tap(t, u, onUI, read(onUI, func() *kit.Button { return p.nearbyRows["b"] }))

	if !read(onUI, func() bool { return p.nearbyForm.Visible() }) {
		t.Fatal("picking a machine did not reveal the PIN box")
	}

	if read(onUI, func() fyne.Focusable { return u.Window.Canvas().Focused() }) != p.nearbyPIN {
		t.Error("the PIN box does not have the focus")
	}

	onUI(func() {
		test.Type(p.nearbyPIN, "654321")
	})

	join := read(onUI, func() *kit.Button { return p.nearbyJoin })

	tap(t, u, onUI, join)

	if !read(onUI, join.Disabled) {
		t.Error("Join is still offered after a join that reached the machine")
	}

	onUI(func() {
		test.Tap(join)
	})
	u.Wait()

	if _, _, joins := nearby.counts(); !slices.Equal(joins, []string{"b/654321"}) {
		t.Errorf("the joins were %v", joins)
	}

	if said := read(onUI, func() string { return p.nearbySaid.Text }); !strings.Contains(said, "desk answered") {
		t.Errorf("the join says %q", said)
	}
}

// TestExhaustedOffersANewPIN: a code withdrawn for its spent attempts says
// so, and the way on is a new PIN for the same pairing.
func TestExhaustedOffersANewPIN(t *testing.T) {
	u, inviter, _, onUI, p := pairUI(t)

	onUI(func() {
		p.choose("agent")
	})
	tap(t, u, onUI, read(onUI, func() *kit.Button { return p.start }))

	inviter.spend()
	p.poll()

	page := read(onUI, func() string { return texts(p.obj) })
	if !strings.Contains(page, "Something is guessing") || !strings.Contains(page, "192.168.1.9 — wrong PIN") {
		t.Errorf("the spent code says\n%s", page)
	}

	if read(onUI, func() []string { return pinTexts(p.obj) }) != nil {
		t.Error("a spent PIN is still on screen")
	}

	tap(t, u, onUI, read(onUI, func() *widget.Button { return button(p.obj, "Show a new PIN") }))

	if _, intents := inviter.counts(); !slices.Equal(intents,
		[]trust.Tier{trust.TierPeerAgent, trust.TierPeerAgent}) {
		t.Errorf("the pairings asked for were %v", intents)
	}

	if got := read(onUI, func() []string { return pinTexts(p.obj) }); !slices.Equal(got, []string{"654", "321"}) {
		t.Errorf("the new PIN is drawn as %q", got)
	}
}

// TestHalfTypedPINSurvivesThePoll: neither the page's own polling nor the
// window's takes away a PIN half typed (decision AF), whatever the list does
// meanwhile.
func TestHalfTypedPINSurvivesThePoll(t *testing.T) {
	u, _, nearby, onUI, p := pairUI(t)

	nearby.set(bridge.NearbyView{ID: "a", Name: "desk", Address: "192.168.1.20:7443"})
	p.poll()

	tap(t, u, onUI, read(onUI, func() *kit.Button { return p.nearbyRows["a"] }))

	onUI(func() {
		test.Type(p.nearbyPIN, "123")
		test.Type(p.joinCode, "65")
		test.Type(p.joinAddress, "desk:74")
	})

	entries := read(onUI, func() []*widget.Entry {
		return []*widget.Entry{p.nearbyPIN, p.joinCode, p.joinAddress}
	})

	nearby.set(
		bridge.NearbyView{ID: "a", Name: "desk", Address: "192.168.1.20:7443"},
		bridge.NearbyView{ID: "c", Name: "laptop", Address: "192.168.1.30:7443"},
	)

	p.poll()
	poll(u)
	p.poll()

	if read(onUI, func() *pairPage { return u.pair }) != p {
		t.Fatal("the poll rebuilt the page")
	}

	got := read(onUI, func() []string {
		return []string{p.nearbyPIN.Text, p.joinCode.Text, p.joinAddress.Text}
	})

	if !slices.Equal(got, []string{"123", "65", "desk:74"}) {
		t.Errorf("the fields hold %q after the polls", got)
	}

	now := read(onUI, func() []*widget.Entry {
		return []*widget.Entry{p.nearbyPIN, p.joinCode, p.joinAddress}
	})

	if !slices.Equal(now, entries) {
		t.Error("a field was replaced by a redraw")
	}

	if len(read(onUI, func() map[string]*kit.Button { return p.nearbyRows })) != 2 {
		t.Error("the list was not redrawn for the new machine")
	}

	if !read(onUI, func() bool { return p.nearbyForm.Visible() }) {
		t.Error("the PIN box went away while its machine is still listed")
	}
}

// TestHomeLinksToPair: Home's link opens the page, as the sidebar does.
func TestHomeLinksToPair(t *testing.T) {
	u, _, onUI := newUI(t, bridge.Options{Lock: &fakeLock{state: bridge.StateUnlocked}})

	poll(u)

	add := read(onUI, func() *kit.NavRow { return navRow(u.page, desktop.AddMachine) })
	if add == nil {
		t.Fatal("Home has no Add a machine")
	}

	onUI(func() { test.Tap(add) })
	u.Wait()

	if route := u.Route(); route.Name != desktop.RoutePair {
		t.Errorf("Home's Add a machine opened %+v", route)
	}

	if read(onUI, func() *pairPage { return u.pair }) == nil {
		t.Error("no Add a machine page")
	}
}
