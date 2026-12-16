package desktopui

import (
	"fmt"

	"fyne.io/fyne/v2"
	fynedesk "fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"

	"github.com/hugowetterberg/ladulas/internal/branding"
	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
)

// The tray: the icon, by rank, and a menu built from desktop.Tray.
//
// Fyne's tray has no label, which under Wails was where "not attached" and
// "something happened" showed; the icon's dot says it instead
// (branding.TrayIcon), and the title item says it in words.

// StartTray puts the tray up and keeps it there: the icon and menu for what
// the desktop says now, and the window as the one a left click shows.
//
// Fyne's SetSystemTrayWindow takes over the window's close button to hide
// it, which is what this window does anyway — but it does so without the
// window's topics being dropped from what the desktop watches (UI.visible),
// so the window's own intercept is put back after it.
// Call it on the UI goroutine, or before the app runs.
func StartTray(u *UI, desk fynedesk.App) {
	u.desk = desk

	desk.SetSystemTrayWindow(u.Window)
	u.Window.SetCloseIntercept(u.hideWindow)

	// The tray sits on the system's bar, so it follows what the desktop
	// says about its own shade rather than the window's appearance setting
	// (barshade.go): the glyph is drawn dark for a light bar and inverted
	// for a dark one. The desktop is read off the UI goroutine — it is a
	// D-Bus round trip — at the start and whenever the portal or Fyne says
	// a setting moved, and the icon is put up again only when the answer
	// changed.
	watch := u.readShade == nil
	if watch {
		u.readShade = func() bool { return darkBarFrom(readBarShade(fyneDark())) }
	}

	u.barDark = u.readShade()
	u.applyTheme()

	reread := func() {
		dark := u.readShade()

		u.do(func() {
			moved := dark != u.barDark
			u.barDark = dark

			// An automatic window follows the same reading: Fyne's
			// own is the portal's color-scheme alone (kit.Theme).
			if moved {
				u.applyTheme()
			}

			if dark != u.trayDark {
				u.drawTray(u.tray)
			}
		})
	}

	// A reader put in place beforehand is a test's, and the desktop it
	// would watch is not the one under test.
	if watch {
		watchBarShade(u.ctx, func() { go reread() })

		if app := fyne.CurrentApp(); app != nil {
			app.Settings().AddListener(func(fyne.Settings) { go reread() })
		}
	}

	tray := desktop.Combine()
	if u.host != nil {
		tray = u.host.Tray()
	}

	u.drawTray(tray)
}

// SetTray implements desktop.Screen. It is called from whichever goroutine
// noticed, and hands the drawing to the UI goroutine.
func (u *UI) SetTray(tray desktop.Tray) {
	u.do(func() {
		u.drawTray(tray)
	})
}

// drawTray draws a tray. Call it on the UI goroutine.
func (u *UI) drawTray(tray desktop.Tray) {
	u.tray = tray

	if u.desk == nil {
		return
	}

	u.trayDark = u.darkBar()

	u.desk.SetSystemTrayMenu(u.trayMenu(tray))
	u.desk.SetSystemTrayIcon(trayIconFor(tray.Rank, u.trayDark))
}

// darkBar is the best guess at whether the bar the tray is drawn on is
// dark, as last read from the desktop.
func (u *UI) darkBar() bool {
	return u.barDark
}

// fyneDark is Fyne's own reading of the system's variant, which is the
// portal's color-scheme where there is one.
func fyneDark() bool {
	app := fyne.CurrentApp()
	if app == nil {
		return false
	}

	return app.Settings().ThemeVariant() == theme.VariantDark
}

// TrayIcon is the tray icon for a rank on a light bar, as a resource.
func TrayIcon(rank desktop.Rank) fyne.Resource {
	return trayIconFor(rank, false)
}

// trayIconFor is the tray icon for a rank on a light or dark bar. The name
// carries both, so that Fyne's cache tells the variants apart.
func trayIconFor(rank desktop.Rank, dark bool) fyne.Resource {
	variant := "light"
	if dark {
		variant = "dark"
	}

	return fyne.NewStaticResource(fmt.Sprintf("ladulas-tray-%s-%d.png", variant, int(rank)),
		branding.TrayIconFor(rank, dark))
}

// trayMenu is the menu for a tray: the title, which opens the window; the
// attention items, which open it where they point; then the standing items.
// Fyne runs a menu item's action on the UI goroutine.
func (u *UI) trayMenu(tray desktop.Tray) *fyne.Menu {
	items := []*fyne.MenuItem{
		fyne.NewMenuItem(tray.Title, func() {
			u.show(desktop.Home)
		}),
	}

	for _, item := range tray.Items {
		route := item.Route

		items = append(items, fyne.NewMenuItem(item.Label, func() {
			u.show(route)
		}))
	}

	quit := fyne.NewMenuItem("Quit", u.quit)
	// Marked, so that Fyne takes it as the menu's Quit rather than adding
	// one of its own that would skip the desktop's.
	quit.IsQuit = true

	items = append(items,
		fyne.NewMenuItemSeparator(),
		fyne.NewMenuItem("Open Ladulås", func() {
			u.show(desktop.Home)
		}),
		fyne.NewMenuItemSeparator(),
		// Unlocking is a page in the window rather than a window of its
		// own: the gate goes wherever the reader is standing (§10).
		fyne.NewMenuItem("Unlock…", u.startUnlock),
		fyne.NewMenuItem("Lock", func() {
			u.lockStore(false)
		}),
		fyne.NewMenuItem("Seal", func() {
			u.lockStore(true)
		}),
		fyne.NewMenuItemSeparator(),
	)

	items = append(items, u.quietItems(tray.Quiet)...)

	items = append(items,
		fyne.NewMenuItemSeparator(),
		fyne.NewMenuItem("Reload store and policy", u.reload),
		fyne.NewMenuItemSeparator(),
		quit,
	)

	return fyne.NewMenu(desktop.TrayTitle, items...)
}

// quietItems is do-not-disturb on the menu: a submenu of spans while it is
// off, and what it is and the way out while it is on. The host's calls are
// made off the UI goroutine, because turning it off can open a popup and
// the front end tells the daemon over the socket.
func (u *UI) quietItems(quiet desktop.Quiet) []*fyne.MenuItem {
	if u.host == nil {
		return nil
	}

	host := u.host

	if quiet.On {
		state := fyne.NewMenuItem(desktop.QuietTitle(quiet), nil)
		state.Disabled = true

		return []*fyne.MenuItem{
			state,
			fyne.NewMenuItem("Turn off do not disturb", func() {
				go host.EndQuiet()
			}),
		}
	}

	spans := make([]*fyne.MenuItem, 0, len(desktop.QuietSpans))

	for _, span := range desktop.QuietSpans {
		spans = append(spans, fyne.NewMenuItem(desktop.QuietLabel(span), func() {
			go host.SetQuiet(span)
		}))
	}

	item := fyne.NewMenuItem("Do not disturb", nil)
	item.ChildMenu = fyne.NewMenu("", spans...)

	return []*fyne.MenuItem{item}
}

// quit ends the application. The desktop is told first: what that stops is
// a popup being opened while the windows are being closed, which under
// Wails was the whole of a hang (desktop.Queue's quitting). Call it on the
// UI goroutine.
func (u *UI) quit() {
	if u.host != nil {
		u.host.Quit()
	}

	u.App.Quit()
}

// applyTheme puts the window's theme up with the appearance chosen in
// Settings, and the desktop's shade as last read for an automatic one. Call
// it on the UI goroutine.
func (u *UI) applyTheme() {
	if u.App == nil {
		return
	}

	desktopShade := kit.ShadeUnknown
	if u.readShade != nil {
		desktopShade = kit.ShadeOf(u.barDark)
	}

	u.App.Settings().SetTheme(kit.Theme{
		Appearance: kit.SavedAppearance(u.App),
		Desktop:    desktopShade,
	})
}

// setAppearance is the choice in Settings: kept, and the window drawn in it
// at once. Call it on the UI goroutine.
func (u *UI) setAppearance(ap kit.Appearance) {
	if u.App == nil {
		return
	}

	u.App.Preferences().SetString(kit.PrefAppearance, string(ap))
	u.applyTheme()
}
