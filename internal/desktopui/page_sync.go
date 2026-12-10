package desktopui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	syncapp "github.com/hugowetterberg/ladulas/internal/sync/app"
	"github.com/hugowetterberg/ladulas/internal/sync/appui"
)

// syncPage is sync's pages, psync's window as it was, mounted in the pane
// (step 4 of one Ladulås). They are built the first time somebody asks for
// them and kept: they hold their own place — the folder or project open,
// the settings tab — which going to Keys and back should not lose. They
// draw in Ladulås's theme and never touch the app's (appui.New), and talk
// to ladulas-sync over its local API, as `ladulas sync` does.
//
// A route with an ID opens that sync page on this machine (the tray's
// conflicts line); one without shows where they were, reloaded. Call it on
// the UI goroutine.
func (u *UI) syncPage(route desktop.Route) fyne.CanvasObject {
	if u.syncSocket == "" {
		return kit.Pad(24, 24, kit.PageMargin, kit.PageMargin, container.NewVBox(
			kit.Heading("Sync"),
			kit.Muted("This window is not watching ladulas-sync."),
		))
	}

	if u.syncUI == nil {
		u.syncUI = appui.New(u.ctx, u.App, u.Window, syncapp.NewBackend(u.syncSocket))
		u.syncUI.UseDo(u.do, u.doWait)
		// The sync pages' first load: Show loads what it shows.
		u.syncUI.Show(appui.PageHome)
	}

	if route.ID != "" {
		u.syncUI.SetTargetLocal()
		u.syncUI.Show(route.ID)
	} else {
		u.syncUI.Go(u.syncUI.Refresh)
	}

	return u.syncUI.Content()
}
