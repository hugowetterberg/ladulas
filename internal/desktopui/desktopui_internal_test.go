package desktopui

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/branding"
	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/pkg/approval"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// quiet is a logger for code that would otherwise log to the test output.
func quiet() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// fakeLock is a store with one passphrase.
type fakeLock struct {
	mu         sync.Mutex
	state      string
	passphrase string
	locks      []bool
}

func (l *fakeLock) State() bridge.LockView {
	l.mu.Lock()
	defer l.mu.Unlock()

	return bridge.LockView{State: l.state, Passphrase: true}
}

func (l *fakeLock) Unlock(passphrase []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if string(passphrase) != l.passphrase {
		return errors.New("that is not the passphrase")
	}

	l.state = bridge.StateUnlocked

	return nil
}

func (l *fakeLock) Lock(seal bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.locks = append(l.locks, seal)

	l.state = bridge.StateLocked
	if seal {
		l.state = bridge.StateSealed
	}

	return nil
}

func (l *fakeLock) calls() []bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	return slices.Clone(l.locks)
}

// fakeHost is the desktop over a stub bridge session: the same API and the
// same queue the real one has, without a daemon behind them.
type fakeHost struct {
	api     *frontend.API
	rules   desktop.Rules
	tools   desktop.Tools
	queue   *desktop.Queue
	session *bridge.Session

	// u is the window the host draws through, for pushing to it.
	u *UI

	mu       sync.Mutex
	observed []bridge.LockView
	quit     bool
	windows  []*testWindow
	// watching is the route and visibility the window last said it shows.
	watching *desktop.Route
	shown    bool
}

// testWindow is a popup's window on the test driver, with the two things
// the test driver's own window cannot do: be asked to stay on top, and be
// closed the way a window manager closes one, through its close intercept.
type testWindow struct {
	fyne.Window

	mu        sync.Mutex
	onTop     bool
	intercept func()
}

func (w *testWindow) RequestAlwaysOnTop() {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.onTop = true
}

func (w *testWindow) SetCloseIntercept(callback func()) {
	w.mu.Lock()
	w.intercept = callback
	w.mu.Unlock()

	w.Window.SetCloseIntercept(callback)
}

// userClose is the window manager's close button.
func (w *testWindow) userClose() {
	w.mu.Lock()
	intercept := w.intercept
	w.mu.Unlock()

	if intercept == nil {
		w.Close()

		return
	}

	intercept()
}

func (w *testWindow) alwaysOnTop() bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.onTop
}

// popups are the popup windows made so far, oldest first.
func (h *fakeHost) popups() []*testWindow {
	h.mu.Lock()
	defer h.mu.Unlock()

	return slices.Clone(h.windows)
}

func (h *fakeHost) API() *frontend.API {
	return h.api
}

func (h *fakeHost) Rules() desktop.Rules {
	return h.rules
}

func (h *fakeHost) Tools() desktop.Tools {
	return h.tools
}

func (h *fakeHost) Queue() *desktop.Queue {
	return h.queue
}

func (h *fakeHost) SetQuiet(_ time.Duration) {
	h.queue.Hold(true)
}

func (h *fakeHost) EndQuiet() {
	h.queue.Hold(false)
}

func (h *fakeHost) Tray() desktop.Tray {
	h.mu.Lock()
	defer h.mu.Unlock()

	lock := bridge.LockView{}
	if len(h.observed) > 0 {
		lock = h.observed[len(h.observed)-1]
	}

	return desktop.Combine(desktop.CoreTray(true, lock, false, h.queue.Waiting()))
}

func (h *fakeHost) Unlock(passphrase desktop.Passphrase) (bridge.LockView, error) {
	defer passphrase.Wipe()

	view, err := h.api.Unlock(passphrase)
	if err != nil {
		return bridge.LockView{}, err
	}

	h.record(view)

	return view, nil
}

func (h *fakeHost) Lock(seal bool) (bridge.LockView, error) {
	view, err := h.api.Lock(bridge.LockBody{Seal: seal})
	if err != nil {
		return bridge.LockView{}, err
	}

	h.record(view)

	return view, nil
}

// record keeps a store state an unlock or a lock answered with, as the
// desktop puts it on the tray.
func (h *fakeHost) record(lock bridge.LockView) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.observed = append(h.observed, lock)
}

// Watch is the window saying what it shows. Showing it is the daemon's cue to
// send what it draws, which here is everything (push).
func (h *fakeHost) Watch(route desktop.Route, shown bool) {
	h.mu.Lock()
	h.watching = &route
	joined := shown && !h.shown
	h.shown = shown
	h.mu.Unlock()

	if joined {
		h.u.Go(h.push)
	}
}

// pushedTopics are the topics the stub daemon pushes, the lock first, as the
// window's own set opens with it.
var pushedTopics = []desktop.Topic{
	desktop.TopicLock, desktop.TopicChildren, desktop.TopicPending,
	desktop.TopicPeers, desktop.TopicPairings, desktop.TopicKeys,
	desktop.TopicGrants, desktop.TopicEndorsements, desktop.TopicActivity,
	desktop.TopicSettings, desktop.TopicTools,
}

// push is the stub daemon telling the window everything: every topic's state,
// as the stub session's instance view says it. It is what the real daemon's
// Observe stream does when a topic joins the set or changes (decision CE),
// with the instance view standing in for the stream's own conversion of it.
func (h *fakeHost) push() {
	in, err := h.api.Instance()
	if err != nil {
		return
	}

	counts := h.toolCounts()

	for _, topic := range pushedTopics {
		h.u.Observed(desktop.Observed{
			Topic:    topic,
			Arrived:  time.Now(),
			Instance: in,
			Tools:    counts,
		})
	}
}

// toolCounts is the tools topic as the stub's tools say it.
func (h *fakeHost) toolCounts() frontend.ToolCounts {
	if h.tools == nil {
		return frontend.ToolCounts{Sealed: true}
	}

	counts := frontend.ToolCounts{Servers: -1, Commands: -1, Secrets: -1}

	if config, err := h.tools.ToolsConfig(); err == nil {
		counts.Servers = len(config.Servers)
		counts.Commands = len(config.Commands)
	}

	if names, err := h.tools.SecretNames(); err == nil {
		counts.Secrets = len(names)
	}

	if h.rules != nil {
		if rules, err := h.rules.ToolRules("", nil); err == nil {
			counts.RuleProblems = len(rules.Problems)
		}
	}

	return counts
}

// pushing is the stub daemon's half of a write: whatever a call through the
// bridge changed is pushed once it has answered, as the real daemon's
// producers touch their topics after a write.
func (h *fakeHost) pushing(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)

		if r.Method != http.MethodGet && h.u != nil {
			h.u.Go(h.push)
		}
	})
}

func (h *fakeHost) Quit() {
	h.mu.Lock()
	h.quit = true
	h.mu.Unlock()

	h.queue.Quit()
}

func (h *fakeHost) quitted() bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.quit
}

// newUI builds the window on Fyne's test driver over a stub session made
// from opts. The test driver runs fyne.Do on the calling goroutine, where
// the real one runs it on the UI goroutine; so the window's updates are
// serialised with the test's own interactions, which go through onUI.
//
// The window counts as started: the app's loop running is the ordinary
// case, and the test of the other one says so.
func newUI(t *testing.T, opts bridge.Options) (*UI, *fakeHost, func(func())) {
	t.Helper()

	a := test.NewTempApp(t)
	u := New(t.Context(), a, quiet())

	var mu sync.Mutex

	onUI := func(f func()) {
		mu.Lock()
		defer mu.Unlock()

		f()
	}

	u.do, u.doWait = onUI, onUI
	u.started = true

	h := &fakeHost{u: u}

	u.newWindow = func(title string) fyne.Window {
		w := &testWindow{Window: a.NewWindow(title)}

		h.mu.Lock()
		h.windows = append(h.windows, w)
		h.mu.Unlock()

		return w
	}

	h.queue = desktop.NewQueue(desktop.QueueOptions{
		Popups: u,
		Deny: func(id, reason string) {
			h.session.Deny(id, reason)
		},
	})

	if opts.Name == "" {
		opts.Name = "workstation"
	}

	opts.Presenter = desktop.NewPresenter(h.queue, desktop.PresenterOptions{})
	opts.Logger = quiet()

	h.session = bridge.NewSession(opts)
	h.api = frontend.NewAPI(h.pushing(h.session.Handler()))

	u.bind(h)

	// Fyne keeps some drawing state globally: what this window started
	// has to be over before the next test draws.
	t.Cleanup(u.Wait)

	return u, h, onUI
}

// read reads window state on the UI goroutine.
func read[T any](onUI func(func()), f func() T) T {
	var out T

	onUI(func() {
		out = f()
	})

	return out
}

// pressable is a button of any kind: Fyne's, the kit's, or one that embeds
// either.
type pressable interface {
	fyne.Tappable
	Disabled() bool
}

// tap taps a button and waits for what it started.
func tap[B pressable](t *testing.T, u *UI, onUI func(func()), b B) {
	t.Helper()

	if v := reflect.ValueOf(b); !v.IsValid() || v.IsNil() {
		t.Fatal("no button to tap")
	}

	disabled := read(onUI, b.Disabled)
	if disabled {
		t.Fatalf("button %v is disabled", b)
	}

	onUI(func() {
		test.Tap(b)
	})

	u.Wait()
}

// poll is the stub daemon pushing every topic, as it does when they join the
// set or change, and waits for what that started.
func poll(u *UI) {
	h, ok := u.host.(*fakeHost)
	if !ok {
		return
	}

	h.push()
	u.Wait()
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

// walk visits every object under o, scrolls included.
func walk(o fyne.CanvasObject, visit func(fyne.CanvasObject)) {
	if o == nil {
		return
	}

	visit(o)

	switch c := o.(type) {
	case *fyne.Container:
		for _, child := range c.Objects {
			walk(child, visit)
		}
	case *container.Scroll:
		walk(c.Content, visit)
	case *chipFlow:
		for _, child := range c.objs {
			walk(child, visit)
		}
	case *kit.NavRow:
		walk(c.Content, visit)
	case *clip:
		walk(c.content, visit)
	case *container.ThemeOverride:
		walk(c.Content, visit)
	}
}

// asButton is o as Fyne's button: one itself, or the one inside the kit's
// (kit.Button.Base) and what embeds it.
func asButton(o fyne.CanvasObject) (*widget.Button, bool) {
	switch b := o.(type) {
	case *widget.Button:
		return b, true
	case interface{ Base() *widget.Button }:
		return b.Base(), true
	}

	return nil, false
}

// drawnButton finds a button on a page by its text, as the object drawn —
// the kit's button rather than the Fyne one inside it — for asking where
// it is.
func drawnButton(o fyne.CanvasObject, text string) fyne.CanvasObject {
	var found fyne.CanvasObject

	walk(o, func(o fyne.CanvasObject) {
		if b, ok := asButton(o); ok && b.Text == text && found == nil {
			found = o
		}
	})

	return found
}

// button finds a button on a page by its text.
func button(o fyne.CanvasObject, text string) *widget.Button {
	var found *widget.Button

	walk(o, func(o fyne.CanvasObject) {
		if found != nil {
			return
		}

		if b, ok := asButton(o); ok && b.Text == text {
			found = b
		}
	})

	return found
}

// navRow is the first row that goes somewhere with a label saying text.
func navRow(o fyne.CanvasObject, text string) *kit.NavRow {
	var found *kit.NavRow

	walk(o, func(o fyne.CanvasObject) {
		if r, ok := o.(*kit.NavRow); ok && found == nil && strings.Contains(texts(r.Content), text) {
			found = r
		}
	})

	return found
}

// texts is every label's text on a page.
func texts(o fyne.CanvasObject) string {
	var out []string

	walk(o, func(o fyne.CanvasObject) {
		switch l := o.(type) {
		case *widget.Label:
			out = append(out, l.Text)
		case *kit.TapLabel:
			out = append(out, l.Text)
		case *kit.GroupLabel:
			out = append(out, l.Text)
		case *chip:
			out = append(out, l.text)
		}
	})

	return strings.Join(out, "\n")
}

// TestSealedShowsTheGate: a sealed store puts the gate over the window with
// desktop.GateOf's words; a wrong passphrase says so and clears the field,
// and the right one leaves the gate for the page somebody was on.
func TestSealedShowsTheGate(t *testing.T) {
	lock := &fakeLock{state: bridge.StateSealed, passphrase: "correct horse"}
	u, h, onUI := newUI(t, bridge.Options{Lock: lock})

	poll(u)

	gate := read(onUI, func() *gatePage {
		return u.gate
	})
	if gate == nil {
		t.Fatal("a sealed store did not show the gate")
	}

	if !read(onUI, func() bool {
		return u.gateLayer.Visible() && len(u.gateLayer.Objects) == 1 && u.gateLayer.Objects[0] == gate.obj
	}) {
		t.Fatal("the gate is not what the window shows")
	}

	want := desktop.GateOf(bridge.LockView{State: bridge.StateSealed, Passphrase: true})
	if !strings.Contains(read(onUI, func() string { return texts(gate.obj) }), want.Words) {
		t.Errorf("the gate does not say %q", want.Words)
	}

	onUI(func() {
		test.Type(gate.entry, "hunter2")
	})
	tap(t, u, onUI, gate.unlock)

	message := read(onUI, func() string { return gate.message.Text })
	if !strings.Contains(message, "not the passphrase") {
		t.Errorf("a wrong passphrase says %q", message)
	}

	if text := read(onUI, func() string { return gate.entry.Text }); text != "" {
		t.Errorf("the field still holds %q after it was sent", text)
	}

	if read(onUI, func() *gatePage { return u.gate }) != gate {
		t.Fatal("the gate was rebuilt for a wrong passphrase")
	}

	onUI(func() {
		test.Type(gate.entry, "correct horse")
	})
	tap(t, u, onUI, gate.unlock)

	if read(onUI, func() *gatePage { return u.gate }) != nil {
		t.Fatal("the gate is still up after unlocking")
	}

	if route := u.Route(); route != desktop.Home {
		t.Errorf("unlocking left the window on %+v", route)
	}

	if !strings.Contains(read(onUI, func() string { return texts(u.page) }), desktop.HomeMachinesHeading) {
		t.Error("the pane is not Home after unlocking")
	}

	h.mu.Lock()
	last := h.observed[len(h.observed)-1]
	h.mu.Unlock()

	if last.State != bridge.StateUnlocked {
		t.Errorf("the desktop was last told the store is %q", last.State)
	}
}

// TestGateSurvivesThePoll: a reading that says the same about the store
// does not rebuild the gate, which is what keeps a half-typed passphrase in
// its field (decision AF).
func TestGateSurvivesThePoll(t *testing.T) {
	lock := &fakeLock{state: bridge.StateSealed, passphrase: "x"}
	u, _, onUI := newUI(t, bridge.Options{Lock: lock})

	poll(u)

	gate := read(onUI, func() *gatePage { return u.gate })

	onUI(func() {
		test.Type(gate.entry, "half")
	})

	poll(u)

	if read(onUI, func() *gatePage { return u.gate }) != gate {
		t.Fatal("the poll rebuilt the gate")
	}

	if text := read(onUI, func() string { return gate.entry.Text }); text != "half" {
		t.Errorf("the field holds %q after the poll", text)
	}
}

func pairingRequest(id string) *approval.Request {
	msg := &ladulasv1.ApprovalRequest{
		RequestId: id,
		Kind:      ladulasv1.RequestKind_REQUEST_KIND_PAIRING,
		Operation: &ladulasv1.ApprovalRequest_Pairing{
			Pairing: &ladulasv1.PairingRequest{
				PeerName:         "builder",
				PeerFingerprint:  "SHA256:thepeer",
				RemoteAddress:    "100.64.0.9:52104",
				PeerMayRequest:   true,
				LocalName:        "workstation",
				LocalFingerprint: "SHA256:ourselves",
			},
		},
	}

	return &approval.Request{Msg: msg, Prompt: approval.RenderPrompt(msg)}
}

// TestSidebar: the sidebar counts what is waiting and lists the paired
// machines with their state, and a request arriving brings the window to
// its page.
func TestSidebar(t *testing.T) {
	lock := &fakeLock{state: bridge.StateUnlocked}
	u, h, onUI := newUI(t, bridge.Options{
		Lock: lock,
		Peers: func() []bridge.PeerView {
			return []bridge.PeerView{
				{Name: "guppy", Fingerprint: "SHA256:guppy", State: "connected"},
				{Name: "phone", Fingerprint: "SHA256:phone", State: "away"},
			}
		},
	})

	decided := make(chan struct{})

	go func() {
		defer close(decided)

		_, err := h.session.Decide(t.Context(), pairingRequest("pair-1"))
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Logf("decide: %v", err)
		}
	}()

	t.Cleanup(func() {
		<-decided
	})

	eventually(t, "the request is in the queue", func() bool {
		return h.queue.Showing() == "pair-1"
	})

	poll(u)

	if badge := read(onUI, u.nav.home.Badge); badge != "1" {
		t.Errorf("Home's count is %q", badge)
	}

	peers := read(onUI, func() map[string]string {
		out := map[string]string{}

		for fingerprint, item := range u.nav.peers {
			tone, _ := item.Dot()
			out[fingerprint] = item.Text() + " " + strconv.Itoa(int(tone))
		}

		return out
	})

	good, away := strconv.Itoa(int(kit.ToneGood)), strconv.Itoa(int(kit.ToneOf("away")))

	if peers["SHA256:guppy"] != "guppy "+good || peers["SHA256:phone"] != "phone "+away ||
		len(peers) != 2 {
		t.Errorf("the machines are %v", peers)
	}

	if label := read(onUI, func() string { return u.nav.machinesLabel.Text }); label != "MACHINES · 2" {
		t.Errorf("the machines are headed %q", label)
	}

	// The request opened a popup of its own and left the main window where
	// it was: nothing navigates on its own (decision AA).
	if route := u.Route(); route != desktop.Home {
		t.Errorf("the request moved the main window to %+v", route)
	}

	popups := h.popups()
	if len(popups) != 1 || popups[0].Title() != "Ladulås — Pairing request" {
		t.Fatalf("the popups are %v", popups)
	}

	h.session.Deny("pair-1", "the test is over")
}

// TestUnchangedStampKeepsThePage: a reading that changes nothing a page
// draws leaves the page object alone; one that changes something it draws
// replaces it.
func TestUnchangedStampKeepsThePage(t *testing.T) {
	var (
		mu    sync.Mutex
		peers []bridge.PeerView
	)

	lock := &fakeLock{state: bridge.StateUnlocked}
	u, _, onUI := newUI(t, bridge.Options{
		Lock: lock,
		Peers: func() []bridge.PeerView {
			mu.Lock()
			defer mu.Unlock()

			return slices.Clone(peers)
		},
		Locations: []bridge.Location{{Label: "Agent socket", Path: "/run/agent.sock"}},
	})

	poll(u)

	first := read(onUI, func() fyne.CanvasObject { return u.page })

	poll(u)

	if read(onUI, func() fyne.CanvasObject { return u.page }) != first {
		t.Fatal("an unchanged reading rebuilt Home")
	}

	mu.Lock()
	peers = []bridge.PeerView{{Name: "guppy", Fingerprint: "SHA256:guppy", State: "connected"}}
	mu.Unlock()

	poll(u)

	second := read(onUI, func() fyne.CanvasObject { return u.page })
	if second == first {
		t.Fatal("a new machine did not repaint Home, which lists machines")
	}

	// Settings does not list machines: a machine changing state leaves it
	// where it is.
	onUI(func() {
		u.navigate(desktop.Route{Name: desktop.RouteSettings})
	})

	settings := read(onUI, func() fyne.CanvasObject { return u.page })

	mu.Lock()
	peers[0].State = "away"
	mu.Unlock()

	poll(u)

	if read(onUI, func() fyne.CanvasObject { return u.page }) != settings {
		t.Fatal("a machine's state repainted Settings, which does not draw it")
	}
}

// TestLockSealReload: the Settings buttons call through to the store and
// the daemon, and say how it went in a toast.
func TestLockSealReload(t *testing.T) {
	var (
		mu      sync.Mutex
		reloads int
	)

	lock := &fakeLock{state: bridge.StateUnlocked}
	u, _, onUI := newUI(t, bridge.Options{
		Lock: lock,
		Reload: func() error {
			mu.Lock()
			defer mu.Unlock()

			reloads++

			return nil
		},
	})

	poll(u)

	onUI(func() {
		u.navigate(desktop.Route{Name: desktop.RouteSettings})
	})

	settings := read(onUI, func() fyne.CanvasObject { return u.page })

	tap(t, u, onUI, read(onUI, func() *widget.Button {
		return button(settings, "Reload the store and the policy")
	}))

	mu.Lock()
	reloaded := reloads
	mu.Unlock()

	if reloaded != 1 {
		t.Errorf("Reload reached the daemon %d times", reloaded)
	}

	if msg := read(onUI, u.toaster.Message); !strings.Contains(msg, "re-read") {
		t.Errorf("Reload toasted %q", msg)
	}

	tap(t, u, onUI, read(onUI, func() *widget.Button {
		return button(settings, "Lock")
	}))

	if calls := lock.calls(); !slices.Equal(calls, []bool{false}) {
		t.Fatalf("Lock made the calls %v", calls)
	}

	// Locked: the page was repainted for the new state, with Seal and
	// Unlock where Lock was.
	locked := read(onUI, func() fyne.CanvasObject { return u.page })
	if locked == settings {
		t.Fatal("locking did not repaint Settings")
	}

	if read(onUI, func() *widget.Button { return button(locked, "Lock") }) != nil {
		t.Error("a locked store still offers Lock")
	}

	tap(t, u, onUI, read(onUI, func() *widget.Button {
		return button(locked, "Seal")
	}))

	if calls := lock.calls(); !slices.Equal(calls, []bool{false, true}) {
		t.Fatalf("Seal made the calls %v", calls)
	}

	if read(onUI, func() *gatePage { return u.gate }) == nil {
		t.Error("sealing did not put the gate up")
	}
}

// fakeDesk is the tray, as the test draws it.
type fakeDesk struct {
	menu   *fyne.Menu
	icon   fyne.Resource
	window fyne.Window
}

func (d *fakeDesk) SetSystemTrayMenu(menu *fyne.Menu) {
	d.menu = menu
}

func (d *fakeDesk) SetSystemTrayIcon(icon fyne.Resource) {
	d.icon = icon
}

func (d *fakeDesk) SetSystemTrayWindow(w fyne.Window) {
	d.window = w
}

func labels(menu *fyne.Menu) []string {
	out := make([]string, 0, len(menu.Items))

	for _, item := range menu.Items {
		if item.IsSeparator {
			out = append(out, "—")

			continue
		}

		out = append(out, item.Label)
	}

	return out
}

// TestTray: the tray is drawn from desktop.Combine — the most urgent part's
// title and icon, every part's items — and its rank picks the icon. Quit
// goes through the desktop.
func TestTray(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	desk := &fakeDesk{}

	// The bar's shade is the desktop's, so the test says which it is: light,
	// until the end, where a dark bar gets the inverted glyph.
	dark := false
	u.readShade = func() bool { return dark }

	onUI(func() {
		StartTray(u, desk)
	})

	if desk.window != u.Window {
		t.Error("the tray's left click does not show the main window")
	}

	sealed := desktop.CoreTray(true, bridge.LockView{State: bridge.StateSealed}, false, nil)
	behind := desktop.TrayPart{
		Rank:  desktop.RankPeerBehind,
		Title: "Sync — guppy is behind",
		Items: []desktop.TrayItem{{Label: "guppy is behind", Route: desktop.Home}},
	}

	u.SetTray(desktop.Combine(behind, sealed))

	got := read(onUI, func() []string { return labels(desk.menu) })
	want := []string{
		"Ladulås — sealed", "Unlock…", "guppy is behind", "—",
		"Open Ladulås", "—", "Unlock…", "Lock", "Seal", "—",
		"Do not disturb", "—", "Reload store and policy", "—", "Quit",
	}

	if !slices.Equal(got, want) {
		t.Errorf("the menu is\n%q\nwant\n%q", got, want)
	}

	icon := read(onUI, func() fyne.Resource { return desk.icon })
	if !bytes.Equal(icon.Content(), branding.TrayIcon(desktop.RankSealed)) {
		t.Error("a sealed tray does not draw the sealed icon")
	}

	u.SetTray(desktop.Combine(sealed, desktop.TrayPart{
		Rank:  desktop.RankApproval,
		Title: "Ladulås — 1 waiting",
		Items: []desktop.TrayItem{{Label: "Sign a commit", Route: desktop.Route{Name: desktop.RouteRequest, ID: "r1"}}},
	}))

	approval := read(onUI, func() fyne.Resource { return desk.icon })
	if !bytes.Equal(approval.Content(), branding.TrayIcon(desktop.RankApproval)) {
		t.Error("an approval waiting does not draw its icon")
	}

	if approval.Name() == icon.Name() {
		t.Error("two ranks share a resource name, which Fyne caches by")
	}

	onUI(func() {
		dark = true
		u.barDark = u.readShade()
		u.drawTray(u.tray)
	})

	onDark := read(onUI, func() fyne.Resource { return desk.icon })
	if !bytes.Equal(onDark.Content(), branding.TrayIconFor(desktop.RankApproval, true)) {
		t.Error("a dark bar does not get the inverted glyph")
	}

	if onDark.Name() == approval.Name() {
		t.Error("the light and dark icons share a name, so Fyne's cache cannot tell them apart")
	}

	// An attention item deep-links.
	onUI(func() {
		desk.menu.Items[1].Action()
	})

	if route := u.Route(); route.Name != desktop.RouteRequest || route.ID != "r1" {
		t.Errorf("the attention item opened %+v", route)
	}

	quit := read(onUI, func() *fyne.MenuItem { return desk.menu.Items[len(desk.menu.Items)-1] })
	if !quit.IsQuit {
		t.Error("Quit is not marked as the menu's Quit, so Fyne adds its own")
	}

	onUI(quit.Action)

	if !h.quitted() || !h.queue.Quitting() {
		t.Error("Quit did not go through the desktop first")
	}
}

// TestSecondLaunchShowsHome: a later launch that finds the claim asks for
// Home and exits; the first shows its window there, whether the ask came
// before it had a window or after.
func TestSecondLaunchShowsHome(t *testing.T) {
	path := filepath.Join(t.TempDir(), "desktop.sock")

	handover, first, err := ClaimAt(path, quiet())
	if err != nil {
		t.Fatalf("claim: %v", err)
	}

	if !first {
		t.Fatal("the first claim handed over to nobody")
	}

	t.Cleanup(func() {
		if err := handover.Close(); err != nil {
			t.Errorf("close the claim: %v", err)
		}
	})

	// Before there is a window: remembered.
	_, again, err := desktop.Claim(path, desktop.Home, nil, quiet())
	if err != nil || again {
		t.Fatalf("the second claim: %v, first %v", err, again)
	}

	lock := &fakeLock{state: bridge.StateUnlocked}
	u, _, onUI := newUI(t, bridge.Options{Lock: lock})

	onUI(func() {
		u.navigate(desktop.Route{Name: desktop.RouteSettings})
	})

	handover.attach(u.ShowMain)

	if route := u.Route(); route != desktop.Home || !u.shown.Load() {
		t.Fatalf("a launch before the window left it on %+v, shown %v", route, u.shown.Load())
	}

	// After: shown at once.
	onUI(func() {
		u.navigate(desktop.Route{Name: desktop.RouteSettings})
		u.hideWindow()
	})

	_, again, err = desktop.Claim(path, desktop.Home, nil, quiet())
	if err != nil || again {
		t.Fatalf("the third claim: %v, first %v", err, again)
	}

	eventually(t, "the window shows Home", func() bool {
		return u.Route() == desktop.Home && u.shown.Load()
	})
}

// TestSealedBeforeStart: the front end attaching to a sealed store asks for
// the window before the app's loop has started, which is the ordinary way a
// desktop starts. Nothing is shown then; the window opens on the gate when
// the loop starts.
func TestSealedBeforeStart(t *testing.T) {
	lock := &fakeLock{state: bridge.StateSealed, passphrase: "x"}
	u, _, onUI := newUI(t, bridge.Options{Lock: lock})

	onUI(func() {
		u.started = false
	})

	u.ShowMain(desktop.Route{Name: desktop.RouteSettings})

	if u.shown.Load() {
		t.Fatal("the window was shown before the loop started")
	}

	onUI(u.onStarted)

	if !u.shown.Load() {
		t.Fatal("the window did not open when the loop started")
	}

	poll(u)

	if read(onUI, func() *gatePage { return u.gate }) == nil {
		t.Error("the window opened without the gate over a sealed store")
	}
}

// TestStart builds the shell the way Run does, against a control socket
// nobody listens on, and stops it: the desktop is bound, and the approval
// and Observe streams end with the context.
func TestStart(t *testing.T) {
	a := test.NewTempApp(t)

	ctx, cancel := context.WithCancel(t.Context())

	u, err := Start(ctx, a, Options{
		SyncSocket: "off",
		Client:     localapi.NewClient(filepath.Join(t.TempDir(), "control.sock")),
		Logger:     quiet(),
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	if u.host == nil {
		t.Fatal("Start did not bind the window to a desktop")
	}

	cancel()
	u.stopped()
	u.Wait()
}
