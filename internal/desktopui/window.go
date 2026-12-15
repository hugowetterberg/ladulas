package desktopui

import (
	"slices"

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

// visible says whether the window is on screen, which is whether the daemon
// is asked for what it draws (desktop.TopicsFor). The tray's left click shows
// the window without asking this package, which is why entering the
// foreground says so too (see Start).
func (u *UI) visible(on bool) {
	if u.shown.Swap(on) == on {
		return
	}

	if !on {
		u.forgetPageTopics()
	}

	u.watch()
}

// forgetPageTopics is the window being hidden, after which it is told
// nothing a page draws. What those topics last said is forgotten: shown
// again, possibly hours later, the window waits for the state the topics
// joining bring rather than laying a page out from what it last saw and
// building it again a moment later. Moving between pages keeps what the page
// left behind; it is seconds old at worst, and the topic joining corrects it
// at once (desktop.Repaint). Call it on the UI goroutine.
func (u *UI) forgetPageTopics() {
	for topic := range u.have {
		if !slices.Contains(desktop.GlobalTopics, topic) {
			delete(u.have, topic)
		}
	}
}

// watch tells the desktop what the window shows now. Call it on the UI
// goroutine.
func (u *UI) watch() {
	if u.host == nil {
		return
	}

	u.host.Watch(u.route, u.shown.Load())
}

// ready says the stream has said everything the page at route draws, so
// that it can be drawn without a blank where a list goes.
func (u *UI) ready() bool {
	if !u.have[desktop.TopicLock] {
		return false
	}

	for _, topic := range desktop.PageTopics(u.route) {
		if !u.have[topic] {
			return false
		}
	}

	return true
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
	u.watch()
	u.paint(true)
}

// paint puts the right thing in the pane. force is a navigation, which
// builds the page whatever it shows; without it the page is built only when
// it is not on screen yet. An event that changes what a page lays out builds
// it through repaint instead.
//
// The gate replaces the pane wherever the reader is standing while the store
// is gated (paintGate). Call it on the UI goroutine.
func (u *UI) paint(force bool) {
	// The gate needs nothing but the store's state.
	gated, lifted := u.paintGate()
	if gated {
		return
	}

	if !u.ready() {
		// Nothing to draw from yet: the event that brings the last of
		// what the page draws builds it.
		u.stale = true

		return
	}

	if u.stale || lifted {
		u.stale = false
		force = true
	}

	if force {
		u.build()
	}

	// A request page is never built again by an event, but it does learn
	// from the pending topic that the request it shows stopped waiting.
	if u.req != nil {
		u.req.observe(u.in.Pending)
	}
}

// build builds the page at route from what the stream has said. Call it on
// the UI goroutine.
func (u *UI) build() {
	u.builds++
	u.setPane(u.pageFor(u.route, u.in))
	u.drawn = u.in
}

// paintGate puts the gate up while the store is gated or somebody asked to
// unlock it, and takes it down otherwise. gated says it is up, lifted that it
// was just taken down, leaving the pane empty for the page to be drawn into.
//
// The gate is rebuilt only when what it says changes: it is the one page
// with a text field in it, and an event that rebuilt it would wipe what
// somebody was typing (decision AF). Call it on the UI goroutine.
func (u *UI) paintGate() (gated, lifted bool) {
	if !u.have[desktop.TopicLock] {
		return false, false
	}

	lock := lockOf(u.in)
	gate := desktop.GateOf(lock)

	if u.unlocking && gate.Open {
		u.unlocking = false
	}

	if desktop.Gated(lock) || u.unlocking {
		u.drawn = bridge.InstanceView{}
		// The gate goes up in place, and a page under it does not slide
		// in later as if it had just been asked for.
		u.slideNext = desktop.SlideNone

		if u.gate != nil && u.gate.shows == gate && u.gate.soft == !desktop.Gated(lock) {
			u.gate.identify(u.in)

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

	u.startClocks()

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
