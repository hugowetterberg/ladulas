package desktopui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	syncapp "github.com/hugowetterberg/ladulas/internal/sync/app"
	"github.com/hugowetterberg/ladulas/internal/sync/appui"
)

// syncPage is sync's pages, mounted in the pane (step 4 of one Ladulås,
// laid out again by decision BN): Sync in the sidebar is their Home, each
// parent folder in the sidebar is its folder's page, and the pages link to
// the rest. They have no sidebar of their own. They are built the first time
// anything needs them and kept, draw in Ladulås's theme and never touch the
// app's (appui.New), and talk to ladulas-sync over its local API, as
// `ladulas sync` does.
//
// A route with no ID is Home, of whichever machine the pages manage; one
// with an ID opens that place on this machine (a folder in the sidebar, the
// tray's conflicts line). Call it on the UI goroutine.
func (u *UI) syncPage(route desktop.Route) fyne.CanvasObject {
	s := u.syncPages()
	if s == nil {
		return kit.Pad(24, 24, kit.PageMargin, kit.PageMargin, container.NewVBox(
			kit.Heading("Sync"),
			kit.Muted("This window is not watching ladulas-sync."),
		))
	}

	// A repaint of the route the pages are already on — the gate passing,
	// the window drawn again — leaves them where they are, on whichever
	// machine they manage; only a new route moves them. Opened afresh, a
	// route with an ID would take them back to this machine from the
	// machine they were managing.
	if u.syncOpened != nil && *u.syncOpened == route {
		s.Go(s.Refresh)

		return s.Content()
	}

	opened := route
	u.syncOpened = &opened

	if route.ID != "" {
		s.SetTargetLocal()
	}

	s.Open(route.ID)

	return s.Content()
}

// syncPages is sync's pages, built the first time something needs them,
// or nil when the window does not watch ladulas-sync. Call it on the UI
// goroutine.
func (u *UI) syncPages() *appui.UI {
	if u.syncSocket == "" {
		return nil
	}

	if u.syncUI == nil {
		s := appui.New(u.ctx, u.App, u.Window, syncapp.NewBackend(u.syncSocket))
		s.UseDo(u.do, u.doWait)
		s.OnPlace = u.syncPlaced
		s.OnChange = u.syncChanged
		s.OpenMachine = func(id string) {
			u.navigate(desktop.Route{Name: desktop.RoutePeer, ID: id})
		}

		u.syncUI = s
	}

	return u.syncUI
}

// refreshSync reads sync's folders and peers again, for the sidebar and the
// machine pages. Call it on the UI goroutine.
func (u *UI) refreshSync() {
	if s := u.syncPages(); s != nil {
		s.Go(s.LoadOverview)
	}
}

// syncPlaced is the sync pages moving to another place by a link of their
// own: the route follows, so that the sidebar marks the folder a project
// page is in, or Sync. Add a folder stays marked while Settings is on the
// tab it opened. While the pages manage another machine the route stays
// Sync's: a route's ID is a place on this machine, and the other
// machine's folders are not the ones in the sidebar, even where they share
// an ID. Call it on the UI goroutine.
func (u *UI) syncPlaced(place string) {
	if u.route.Name != desktop.RouteSync {
		return
	}

	switch {
	case place == appui.PlaceSettings && u.route.ID == appui.PageFolders:
	case u.syncUI != nil && u.syncUI.Target().Remote():
		u.route.ID = ""
	default:
		u.route.ID = place
	}

	opened := u.route
	u.syncOpened = &opened
	u.nav.highlight(u.route)
}

// syncChanged is new word of sync's folders and peers: the sidebar lists
// the folders, and a machine page whose sync card would read differently is
// drawn again. Call it on the UI goroutine.
func (u *UI) syncChanged() {
	s := u.syncUI
	if s == nil {
		return
	}

	u.nav.setFolders(s.Folders())

	if u.route.Name != desktop.RoutePeer || u.sheet != nil {
		return
	}

	m, ok := s.Machine(u.route.ID)
	if ok != u.drawnSync.ok || m != u.drawnSync.machine {
		u.paint(true)
	}
}

// drawnSync is the sync card a machine page was drawn with, so that new word
// from sync that says the same thing does not draw it again.
type drawnSync struct {
	machine appui.Machine
	ok      bool
}

// syncCard is how sync stands with a paired machine, on its page: the
// machines are Ladulås's, so sync has no list of them of its own (decision
// BN). Manage opens the machine's own sync pages, through remote admin,
// where its tier lets this machine administer it. Call it on the UI
// goroutine.
func (u *UI) syncCard(fingerprint string) fyne.CanvasObject {
	s := u.syncUI
	if s == nil {
		u.drawnSync = drawnSync{}

		return nil
	}

	m, ok := s.Machine(fingerprint)
	u.drawnSync = drawnSync{machine: m, ok: ok}

	if !ok {
		return nil
	}

	icon := kit.NewIconView(kit.IconSync, theme.ColorNameForeground, 24)

	detail := note(m.Detail)
	title := kit.Bold("Sync")

	advanced := widget.NewLabel(m.Advanced)
	advanced.Wrapping = fyne.TextWrapWord
	advanced.Selectable = true

	rows := []fyne.CanvasObject{
		container.NewBorder(nil, nil, besideHeading(icon, title, 24), cornerPill(kit.NewPill(m.State), title),
			container.New(kit.HeadBody{}, title, detail)),
	}

	if m.Manageable {
		manage := kit.NewButton("Manage its sync", kit.ButtonSecondary, func() {
			s.Manage(fingerprint)
			u.navigate(desktop.Route{Name: desktop.RouteSync})
		})

		// An unfilled button is the card's own white, and reads as a line
		// of text; the secondary button's grey is what makes it a button.
		rows = append(rows, kit.Pad(0, 0, kit.TextInset(), 0, container.NewHBox(manage)))
	}

	rows = append(rows, widget.NewAccordion(widget.NewAccordionItem("Advanced", advanced)))

	return kit.Card(nil, container.NewVBox(rows...))
}
