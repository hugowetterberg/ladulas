// Package desktopui is the desktop application drawn with Fyne: one main
// window with a sidebar and a pane, the gate a sealed store puts over the
// pane, Home, Activity, Add a machine and Settings, a popup per request with
// its card, its diff and its grant picker, the tray, and the toasts and
// dialogs that go with them (§12, decision AA).
//
// It draws and decides nothing. Every decision the window makes — the popup
// queue, the gate's words, which buttons a store state allows, when a page is
// repainted, what the tray says — is internal/desktop's, reached through
// Host and desktop.Screen, so that this package lays out what it is told.
//
// It imports Fyne but never its GL driver (fyne.io/fyne/v2/app), so it
// builds, lints and tests on Fyne's test driver without a display; only
// cmd/ladulas's `gui`-tagged file supplies a real app (decision BB).
package desktopui

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	fynedesk "fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/branding"
	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/internal/sync/appui"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// Host is the desktop without its window: what the window reads from and
// calls. *desktop.Desktop is the one there is; a test hands in a fake over a
// stub bridge session.
type Host interface {
	// API is the bridge, typed: what every page reads and every button
	// calls.
	API() *frontend.API
	// Rules is the tool rules (decision BC).
	Rules() desktop.Rules
	// Tools is what the Tools pages edit: the published MCP servers and
	// commands, and the secrets (decision BQ).
	Tools() desktop.Tools
	// Queue is the popup queue (decision AA).
	Queue() *desktop.Queue
	// Tray is what the tray shows now.
	Tray() desktop.Tray
	// Unlock hands a passphrase to the daemon and wipes it.
	Unlock(passphrase desktop.Passphrase) (bridge.LockView, error)
	// Lock suspends approval here, or with seal wipes the store key.
	Lock(seal bool) (bridge.LockView, error)
	// Observe takes a store state the window read, so that the tray says
	// what the window says.
	Observe(lock bridge.LockView, away bool)
	// ObserveChildren takes the daemon's children the window read, so
	// that the tray says when one is down (decision BO).
	ObserveChildren(children []bridge.ChildView)
	// Quit says the application is on its way out.
	Quit()
}

var _ Host = (*desktop.Desktop)(nil)

// UI is the main window, and the desktop.Screen the desktop draws through.
//
// Everything it holds about what is on screen is used on the UI goroutine;
// what is called from elsewhere hands itself over with do.
type UI struct {
	App    fyne.App
	Window fyne.Window

	// Confirm asks before something that cannot be taken back, and runs
	// yes on the UI goroutine if the answer is yes. It shows a dialog
	// unless a test replaces it. Call it on the UI goroutine.
	Confirm func(title, message, action string, yes func())

	ctx  context.Context //nolint:containedctx // the window's lifetime
	host Host
	log  *slog.Logger

	// do runs a function on the UI goroutine, and doWait waits for it
	// too: fyne.Do and fyne.DoAndWait, unless a test serialises them with
	// its own interaction. doWait is never used on the UI goroutine, and
	// never where the loop may have stopped.
	do, doWait func(func())

	wg sync.WaitGroup
	// stopped waits for the approval stream Start attached to end.
	stopped func()

	// desk is the tray, when the app has one.
	desk fynedesk.App

	poller   *desktop.Poller
	toaster  *kit.Toaster
	relayout *kit.Relayout

	// pollMu orders starting and stopping the poller, and wantPoll is
	// whether it should be running: the window is shown. The wish is an
	// atomic so that the UI goroutine never waits on pollMu, which is held
	// while stopping the poller waits for a reading that is handing itself
	// to the UI goroutine.
	pollMu   sync.Mutex
	wantPoll atomic.Bool

	// shown says the window is on screen, and is read off the UI
	// goroutine to decide whether a result is worth a notification too.
	shown atomic.Bool

	// newWindow makes a popup's window: the app's NewWindow, unless a test
	// hands in windows of its own.
	newWindow func(title string) fyne.Window
	// clock is the time an answer's arming is measured by (decision BT):
	// time.Now, unless a test stands it still.
	clock func() time.Time

	// The rest is used on the UI goroutine.

	// started says the app's loop is running, the earliest moment a
	// window can be shown; wanted is the route somebody asked for before
	// it was, opened the moment it is.
	started bool
	wanted  *desktop.Route

	route desktop.Route
	// unlocking says somebody asked for the gate over a store that does
	// not force it: a soft lock, lifted with the passphrase.
	unlocking bool

	// snap is the last reading of the instance and read whether there
	// has been one; painted is the stamp the page on screen was drawn
	// from.
	snap    desktop.Snapshot
	read    bool
	painted desktop.Stamp
	// stale says the pane does not show the page for route yet.
	stale bool

	gate *gatePage
	page fyne.CanvasObject
	// gateLayer is where the gate is drawn: over the whole window, sidebar
	// included, and hidden while there is no gate. cover is what the window
	// fades through when the gate comes or goes.
	gateLayer *fyne.Container
	cover     *fader

	pane  *fyne.Container
	slide *slider
	// slideNext is how the next page put in the pane arrives
	// (desktop.SlideOf), set by navigate and spent by setPane.
	slideNext  int
	message    *widget.Label
	messageBox fyne.CanvasObject
	nav        *sidebar
	split      *kit.SideSplit

	tray desktop.Tray

	// popup is the request window on screen (decision AA), and req the
	// request page in the pane, when the window is on one.
	popup *popup
	req   *requestPage
	// serverEdit is an MCP server's page, while the pane shows one.
	serverEdit *serverEditor
	// handedOut is when each secret was last handed out, as the Secrets
	// page on screen read it, for its rows; nil when it could not be read.
	handedOut map[string]time.Time
	// listProjects, when set, lists the synced projects in place of
	// asking ladulas-sync: a test's.
	listProjects func() ([]string, error)
	// pair is Add a machine, while the pane shows it.
	pair *pairPage
	// sheet is the sheet up over the window, if one is (decision AF).
	sheet *sheet

	// syncSocket is ladulas-sync's local API, empty when the window does
	// not watch it; syncUI is sync's pages, once anything needed them;
	// drawnSync is the sync card the machine page on screen shows.
	syncSocket string
	syncUI     *appui.UI
	drawnSync  drawnSync
	// toolsCounted says the sidebar's Tools counts have been read since
	// the window first saw an open store.
	toolsCounted bool
	// syncOpened is the route the sync pages were last opened at, or
	// moved to by a link of their own; nil after a navigation to Sync,
	// which opens them again whatever they show.
	syncOpened *desktop.Route
}

var _ desktop.Screen = (*UI)(nil)

// New builds the main window. It shows nothing and starts nothing: Start
// binds it to a desktop, and showing it is ShowMain's.
func New(ctx context.Context, a fyne.App, logger *slog.Logger) *UI {
	if logger == nil {
		logger = slog.Default()
	}

	u := UI{
		App:      a,
		ctx:      ctx,
		log:      logger,
		do:       fyne.Do,
		doWait:   fyne.DoAndWait,
		relayout: kit.NewRelayout(),
	}

	u.Confirm = u.dialogConfirm
	u.newWindow = a.NewWindow

	a.Settings().SetTheme(kit.Theme{Appearance: kit.SavedAppearance(a)})
	a.SetIcon(fyne.NewStaticResource("ladulas.png", branding.AppIcon()))

	u.Window = a.NewWindow(mainTitle)
	u.Window.Resize(fyne.NewSize(mainWidth, mainHeight))
	u.Window.SetCloseIntercept(u.hideWindow)

	u.toaster = kit.NewToaster(u.Window, kit.WithToastDo(u.runOnUI))

	u.message = widget.NewLabel("")
	u.message.Wrapping = fyne.TextWrapWord
	u.message.Importance = widget.DangerImportance
	u.messageBox = kit.Pad(8, 8, kit.PageMargin, kit.PageMargin, u.message)
	u.messageBox.Hide()

	u.pane = container.NewStack()
	_, animated := u.Window.Canvas().(fynedesk.Canvas)
	u.slide = &slider{pane: u.pane, animated: animated}
	u.nav = newSidebar(&u)

	body := container.NewBorder(u.messageBox, nil, nil, nil, newClip(u.pane))
	u.split = kit.NewSideSplit(a, u.nav.obj, body)

	u.gateLayer = container.NewStack()
	u.gateLayer.Hide()
	u.cover = newFader(u.Window)

	u.Window.SetContent(kit.WithTips(u.Window, container.NewStack(u.split.Object(), u.gateLayer, u.cover.rect)))

	u.route = desktop.Home
	u.setPane(starting())

	u.relayout.Set(func() {
		u.Go(func() {
			u.do(u.pane.Refresh)
		})
	})

	return &u
}

// bind gives the window the desktop it draws, and the poller that reads it.
func (u *UI) bind(host Host) {
	u.host = host
	u.poller = desktop.NewPoller(0, host.API().Instance, u.deliver)
}

// runOnUI is do, late-bound, so that a test that replaces do after New
// replaces it for the toaster too.
func (u *UI) runOnUI(fn func()) {
	u.do(fn)
}

// Go runs fn off the UI goroutine. Wait waits for everything started with
// it.
func (u *UI) Go(fn func()) {
	u.wg.Go(fn)
}

// Wait waits until every call started with Go has finished.
func (u *UI) Wait() {
	u.wg.Wait()
}

// Route is the screen the window is on. Call it off the UI goroutine.
func (u *UI) Route() desktop.Route {
	var route desktop.Route

	u.doWait(func() {
		route = u.route
	})

	return route
}

// act runs a call off the UI goroutine, says how it went in a toast, and
// reads the instance again either way, since a call is what moves it. done
// is the toast for a call that worked; the error is the toast for one that
// did not.
//
// A call made from the tray while the window is hidden says so in a
// notification as well, since a toast on a hidden window says nothing.
func (u *UI) act(done string, fn func() error) {
	u.Go(func() {
		say := done
		if err := fn(); err != nil {
			say = sentence(err.Error())
		}

		u.toast(say)

		if !u.shown.Load() {
			u.Notify("Ladulås", say)
		}

		u.pollNow()
	})
}

// toast shows a short message at the foot of the window. Call it from any
// goroutine.
func (u *UI) toast(msg string) {
	u.toaster.Show(msg, nil)
}

// pollNow reads the instance at once, outside the timer. Call it off the UI
// goroutine.
func (u *UI) pollNow() {
	if u.poller == nil {
		return
	}

	u.poller.Now()
}

// say shows an error over the pane, or clears it. Call it on the UI
// goroutine.
func (u *UI) say(text string) {
	u.message.SetText(text)
	kit.ShowIf(u.messageBox, text != "")
}

// confirmWidth is the width a question asks for: enough for its sentence
// to wrap into a short paragraph.
const confirmWidth = 460

// dialogConfirm asks with a dialog on the window, laid out as a sheet is:
// the sentence, and a footer with Cancel, which Escape also presses, and
// the action named for what it does (docs/architecture.md §12, "Where a page
// keeps its buttons"). Fyne's own confirmation centres its buttons and puts
// an icon on each, which no other dialog in the window does.
func (u *UI) dialogConfirm(title, message, action string, yes func()) {
	var d *dialog.CustomDialog

	canvas := u.Window.Canvas()
	prev := canvas.OnTypedKey()

	// TODO(delight): the pressable button, once the kit has one.
	cancel := widget.NewButton("Cancel", func() { d.Hide() })
	act := widget.NewButton(action, func() {
		d.Hide()
		yes()
	})

	foot := kit.NewFooter(kit.SecondaryAction(cancel, "Esc"), kit.PrimaryAction(act, ""))
	foot.SetSides(0, 0)

	text := kit.Wrapped(message)

	d = dialog.NewCustomWithoutButtons(title, container.NewBorder(nil, foot.Object(), nil, nil, text), u.Window)
	d.SetOnClosed(func() {
		canvas.SetOnTypedKey(prev)
	})

	canvas.SetOnTypedKey(func(ev *fyne.KeyEvent) {
		if ev.Name == fyne.KeyEscape {
			d.Hide()
		}
	})

	d.Resize(fyne.NewSize(confirmWidth, text.MinSize().Height+foot.Object().MinSize().Height))
	d.Show()
}

// starting is the pane before the first reading: a blank window that turns
// into an application a moment later is worse than one that says it is
// starting.
func starting() fyne.CanvasObject {
	return kit.Pad(24, 24, kit.PageMargin, kit.PageMargin, kit.Muted("Asking the daemon…"))
}

// now is the time by the window's clock.
func (u *UI) now() time.Time {
	if u.clock != nil {
		return u.clock()
	}

	return time.Now()
}

// refocused is the application getting the focus back from another one:
// whatever answer is on screen arms again (decision BT), since a key meant
// for the window that just lost the focus is what arming is for. Call it
// on the UI goroutine.
func (u *UI) refocused() {
	if u.popup != nil && u.popup.view != nil {
		u.popup.view.rearm()
	}

	if u.req != nil && u.req.view != nil {
		u.req.view.rearm()
	}
}

// sentence capitalises the first letter of an error for a toast, which is
// where an error stops being a clause and becomes something said.
func sentence(text string) string {
	first, size := utf8.DecodeRuneInString(text)
	if size == 0 {
		return text
	}

	return string(unicode.ToUpper(first)) + text[size:]
}
