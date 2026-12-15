package desktopui

import (
	"fyne.io/fyne/v2"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// The main window's size at first. It has a sidebar and a pane beside it,
// so it is the shape of a small application window rather than of a dialog.
const (
	mainWidth  = 1340
	mainHeight = 940
)

// mainTitle is the application window's title, exactly, whatever instance
// it is drawing: the title is a contract with window-manager rules. A popup
// is always "Ladulås — ‹what is asked›" (popupTitle), and README's tiling
// rule floats the windows whose title starts that way — so an application
// window called "Ladulås — ‹instance›", as it was at first, floated with
// them. The instance is named inside the window, at the head of the
// sidebar.
const mainTitle = desktop.TrayTitle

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
	u.refreshSync()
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
//
// The tray is not told from here any more: the store's state and the
// children reach it from the Observe stream (decision CE), and a reading
// that set out before a seal would have put the old state back on it.
func (u *UI) deliver(snap desktop.Snapshot) {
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

	u.overlay(&snap.Instance)
	u.snap = snap
	u.read = true

	u.nav.set(snap.Instance)
	u.paint(false)

	// Home's feed follows the log between the readings that build Home
	// again, which leave the decisions out of what they compare.
	if u.home != nil {
		u.home.setPeople(snap.Instance)
		u.home.setRecent(snap.Instance.Recent)
		u.home.setUses(snap.Instance.Grants)
	}

	// The Tools counts are not in the instance view, so the sidebar reads
	// them once the store is open, and the Tools pages keep them current.
	if !u.toolsCounted && u.host != nil && u.host.Tools() != nil && !desktop.Gated(lockOf(snap.Instance)) {
		u.toolsCounted = true
		u.Go(u.refreshToolCounts)
	}
}

// navigate moves the pane to a route. Nothing navigates on its own: a route
// changes because somebody asked for one. Call it on the UI goroutine.
func (u *UI) navigate(route desktop.Route) {
	u.slideNext = desktop.SlideOf(u.route, route)
	u.route = route
	u.unlocking = false

	if route.Name == desktop.RouteSync {
		u.syncOpened = nil
	}

	u.nav.highlight(route)
	u.paint(true)
}

// paint puts the right thing in the pane. force is a navigation, which
// draws the page whatever its stamp; without it the page is drawn again only
// when desktop.Repaint says what it draws has changed, so the poll does not
// throw away somebody's scroll position to show them the same thing again.
//
// The gate replaces the pane wherever the reader is standing while the store
// is gated (paintGate). Call it on the UI goroutine.
func (u *UI) paint(force bool) {
	// The gate needs nothing but the store's state, which the stream says
	// before the first reading does.
	gated, lifted := u.paintGate()
	if gated {
		return
	}

	if !u.read {
		// Nothing to draw from yet: the first reading draws the page,
		// whether or not the poll would repaint it.
		u.stale = true

		return
	}

	if u.stale || lifted {
		u.stale = false
		force = true
	}

	if force || desktop.Repaint(u.route, u.painted, u.snap) {
		u.setPane(u.pageFor(u.route, u.snap.Instance))
		u.painted = u.snap.Stamp(u.route)
	}

	// A request page is never repainted by the poll, but it does learn
	// from it that the request it shows stopped waiting.
	if u.req != nil {
		u.req.observe(u.snap.Instance.Pending)
	}
}

// paintGate puts the gate up while the store is gated or somebody asked to
// unlock it, and takes it down otherwise. gated says it is up, lifted that it
// was just taken down, leaving the pane empty for the page to be drawn into.
//
// The gate is rebuilt only when what it says changes: it is the one page
// with a text field in it, and a poll that rebuilt it would wipe what
// somebody was typing (decision AF). Call it on the UI goroutine.
func (u *UI) paintGate() (gated, lifted bool) {
	if !u.read && u.live == nil {
		return false, false
	}

	lock := lockOf(u.snap.Instance)
	gate := desktop.GateOf(lock)

	if u.unlocking && gate.Open {
		u.unlocking = false
	}

	if desktop.Gated(lock) || u.unlocking {
		u.painted = desktop.Stamp{}
		// The gate goes up in place, and a page under it does not slide
		// in later as if it had just been asked for.
		u.slideNext = desktop.SlideNone

		if u.gate != nil && u.gate.shows == gate && u.gate.soft == !desktop.Gated(lock) {
			u.gate.identify(u.snap.Instance)

			return true, false
		}

		u.showGate(newGatePage(u, gate, !desktop.Gated(lock)))

		return true, false
	}

	if u.gate == nil {
		return false, false
	}

	u.hideGate()

	return false, true
}

// setPane replaces what the pane shows. Replacing Add a machine, with
// another page or with the gate, is leaving it. Call it on the UI goroutine.
func (u *UI) setPane(obj fyne.CanvasObject) {
	if u.pair != nil && obj != u.pair.obj {
		u.pair.leave()
		u.pair = nil
	}

	if u.home != nil && obj != u.home.obj {
		u.home.stop()
		u.home = nil
	}

	dir := u.slideNext
	u.slideNext = desktop.SlideNone

	u.page = obj
	u.slide.show(obj, dir)
}

// pageFor builds the page for a route. Call it on the UI goroutine.
func (u *UI) pageFor(route desktop.Route, in bridge.InstanceView) fyne.CanvasObject {
	u.req = nil

	switch route.Name {
	case desktop.RouteSettings:
		return u.settingsPage(in)
	case desktop.RouteKeys:
		return u.keysPage(in)
	case desktop.RouteActivity:
		if route.ID != "" {
			return u.decisionPage(route.ID)
		}

		return u.activityPage(in)
	case desktop.RouteRules:
		return u.rulesPage(in, route)
	case desktop.RoutePeer:
		return u.peerPage(in, route.ID)
	case desktop.RoutePair:
		// Asked for again while it is up — the sidebar pressed twice — it
		// stays: building it again would take the code off display and
		// throw away what somebody had typed.
		if u.pair == nil {
			u.pair = u.newPairPage()
		}

		return u.pair.obj
	case desktop.RouteRequest:
		u.req = u.newRequestPage(route.ID)

		return u.req.obj
	case desktop.RouteSync:
		return u.syncPage(route)
	case desktop.RouteMCP, desktop.RouteCommands, desktop.RouteSecrets, desktop.RouteVault, desktop.RouteProfile:
		return u.toolsPage(route)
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

// Notify implements desktop.Screen: a passive system notification.
func (u *UI) Notify(title, body string) {
	u.App.SendNotification(fyne.NewNotification(title, body))
}
