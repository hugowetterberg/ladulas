package desktopui

import (
	"fyne.io/fyne/v2"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// The main window's size at first. It has a sidebar and a pane beside it,
// so it is the shape of a small application window rather than of a dialog.
const (
	mainWidth  = 1040
	mainHeight = 720
)

// windowTitle names the window after the instance, which is what tells two
// of them apart in a task switcher on a box that approves for another.
func windowTitle(name string) string {
	if name == "" {
		return desktop.TrayTitle
	}

	return desktop.TrayTitle + " — " + name
}

// ShowMain implements desktop.Screen: the window on a route, or brought to
// it. There is one window (decision AA), hidden rather than destroyed when
// it is closed, so showing it again is showing the same one.
//
// It is called from whichever goroutine asked — the front end attaching to
// a sealed store, a later launch handing over — and often before the app's
// loop has started, which is the ordinary way a desktop starts since
// decision I. So it hands itself to the UI goroutine, and a window asked
// for before the loop runs is remembered and opened by onStarted.
func (u *UI) ShowMain(route desktop.Route) {
	if u.host != nil && u.host.Queue().Quitting() {
		return
	}

	u.do(func() {
		u.show(route)
	})
}

// show is ShowMain on the UI goroutine.
func (u *UI) show(route desktop.Route) {
	if !u.started {
		u.wanted = &route

		return
	}

	u.navigate(route)
	u.showWindow()
}

// onStarted is the app's loop running: the window somebody asked for before
// it was can be opened now. Call it on the UI goroutine.
func (u *UI) onStarted() {
	u.started = true

	if u.wanted == nil {
		return
	}

	route := *u.wanted
	u.wanted = nil

	u.show(route)
}

// showWindow puts the window on screen and starts reading the instance.
// Call it on the UI goroutine.
func (u *UI) showWindow() {
	u.Window.Show()
	u.Window.RequestFocus()
	u.visible(true)
}

// hideWindow is the window's close button. The window is hidden rather than
// closed: the app lives in the tray, and a closed Fyne window cannot be
// shown again. Call it on the UI goroutine.
func (u *UI) hideWindow() {
	u.Window.Hide()
	u.visible(false)
}

// visible says whether the window is on screen, which is whether the poller
// runs. The tray's left click shows the window without asking this package,
// which is why entering the foreground says so too (see Start).
func (u *UI) visible(on bool) {
	if u.shown.Swap(on) == on {
		return
	}

	u.wantPoll.Store(on)

	// Off the UI goroutine: hiding waits for a reading in flight, and the
	// reading hands its result back to this goroutine.
	u.Go(u.syncPoller)
}

// syncPoller starts or stops the poller to match the window. Changes made
// in quick succession are applied in whatever order their goroutines run,
// and each applies the latest wish rather than its own, so the last one
// wins whichever that is.
func (u *UI) syncPoller() {
	u.pollMu.Lock()
	defer u.pollMu.Unlock()

	if u.poller == nil {
		return
	}

	if u.wantPoll.Load() {
		u.poller.Show(u.ctx)

		return
	}

	u.poller.Hide()
}

// deliver is a reading that differs from the last. It runs on the poller's
// goroutine: the store state goes to the desktop from here, because that
// redraws the tray, which comes back to the UI goroutine by itself.
func (u *UI) deliver(snap desktop.Snapshot) {
	if snap.Err == nil && snap.Instance.Lock != nil && u.host != nil {
		u.host.Observe(*snap.Instance.Lock)
	}

	u.do(func() {
		u.apply(snap)
	})
}

// apply draws a reading: the title, the sidebar, and the pane if what it
// draws changed. Call it on the UI goroutine.
func (u *UI) apply(snap desktop.Snapshot) {
	if snap.Err != nil {
		// The bridge is this process's own handler, so this is the
		// window's half broken rather than a daemon that is down — that
		// arrives as a lock state (decision Z). What was drawn stays.
		u.say(sentence(snap.Err.Error()))

		return
	}

	u.say("")

	u.snap = snap
	u.read = true

	u.Window.SetTitle(windowTitle(snap.Instance.Name))
	u.nav.set(snap.Instance)
	u.paint(false)
}

// navigate moves the pane to a route. Nothing navigates on its own: a route
// changes because somebody asked for one. Call it on the UI goroutine.
func (u *UI) navigate(route desktop.Route) {
	u.route = route
	u.unlocking = false

	u.nav.highlight(route)
	u.paint(true)
}

// paint puts the right thing in the pane. force is a navigation, which
// draws the page whatever its stamp; without it the page is drawn again only
// when desktop.Repaint says what it draws has changed, so the poll does not
// throw away somebody's scroll position to show them the same thing again.
//
// The gate replaces the pane wherever the reader is standing while the store
// is gated, and is rebuilt only when what it says changes: it is the one
// page with a text field in it, and a poll that rebuilt it would wipe what
// somebody was typing (decision AF). Call it on the UI goroutine.
func (u *UI) paint(force bool) {
	if !u.read {
		// Nothing to draw from yet: the first reading draws the page,
		// whether or not the poll would repaint it.
		u.stale = true

		return
	}

	if u.stale {
		u.stale = false
		force = true
	}

	lock := lockOf(u.snap.Instance)
	gate := desktop.GateOf(lock)

	if u.unlocking && gate.Open {
		u.unlocking = false
	}

	if desktop.Gated(lock) || u.unlocking {
		u.painted = desktop.Stamp{}

		if u.gate != nil && u.gate.shows == gate && u.gate.soft == !desktop.Gated(lock) {
			return
		}

		u.gate = newGatePage(u, gate, !desktop.Gated(lock))
		u.setPane(u.gate.obj)
		u.focus(u.gate.entry)

		return
	}

	if u.gate != nil {
		u.gate = nil
		force = true
	}

	if !force && !desktop.Repaint(u.route, u.painted, u.snap) {
		return
	}

	u.setPane(u.pageFor(u.route, u.snap.Instance))
	u.painted = u.snap.Stamp(u.route)
}

// setPane replaces what the pane shows. Call it on the UI goroutine.
func (u *UI) setPane(obj fyne.CanvasObject) {
	u.page = obj
	u.pane.Objects = []fyne.CanvasObject{obj}
	u.pane.Refresh()
}

// pageFor builds the page for a route. Call it on the UI goroutine.
func (u *UI) pageFor(route desktop.Route, in bridge.InstanceView) fyne.CanvasObject {
	switch route.Name {
	case desktop.RouteSettings:
		return u.settingsPage(in)
	case desktop.RouteKeys:
		return laterPage("Keys", "The keys this instance holds and the ones "+
			"it can reach for on a paired machine.",
			"`ladulas keys list` shows them meanwhile.")
	case desktop.RouteActivity:
		return laterPage("Activity", "What was asked for lately, and what "+
			"was decided.", "`ladulas log` shows it meanwhile.")
	case desktop.RoutePeer:
		return laterPage(peerName(in, route.ID), "A paired machine's facts, "+
			"its keys and ending the pairing.", "`ladulas peers` shows it meanwhile.")
	case desktop.RoutePair:
		return laterPage("Add a machine", "Displaying a pairing code, joining "+
			"one, and the machines nearby.", "`ladulas pair` does it meanwhile.")
	case desktop.RouteRequest:
		return requestPage(in, route.ID)
	default:
		return u.homePage(in)
	}
}

// lockOf is the store's state from a reading. A host that manages no store
// reports none, which is not a gate.
func lockOf(in bridge.InstanceView) bridge.LockView {
	if in.Lock == nil {
		return bridge.LockView{}
	}

	return *in.Lock
}

// OpenPopup implements desktop.Popups. The popup is phase 5's; until then
// the request is brought up in the main window, on a page that says it is
// waiting and where it can be answered, and a notification says it arrived.
//
// The queue calls it with its lock held, so it hands the work over and
// returns.
func (u *UI) OpenPopup(req *bridge.PendingRequest) {
	title := "A request is waiting"
	if req.Request != nil {
		title = req.Request.Prompt.Title
	}

	route := desktop.Route{Name: desktop.RouteRequest, ID: req.ID}

	u.do(func() {
		u.show(route)
	})

	u.Go(func() {
		u.Notify("Ladulås — waiting for you", title)
	})
}

// ClosePopup implements desktop.Popups: the request left, answered somewhere
// else or abandoned. The window leaves its page if it is on it, and the
// queue is told, which is what moves it up.
func (u *UI) ClosePopup(id string) {
	u.do(func() {
		if u.route.Name == desktop.RouteRequest && u.route.ID == id {
			u.navigate(desktop.Home)
		}
	})

	u.Go(func() {
		u.host.Queue().Closed(id)
	})
}

// Notify implements desktop.Screen: a passive system notification.
func (u *UI) Notify(title, body string) {
	u.App.SendNotification(fyne.NewNotification(title, body))
}
