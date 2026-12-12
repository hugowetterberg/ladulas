package desktopui

import (
	"fmt"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
)

// The Vault view (decision BP, step 5): the Vault paths this instance has
// read, by address and then folder by folder from the mount down, each
// with the same Strict check as a local secret. Nothing here can list
// Vault, so the paths are the ones resolutions have read and the ones a
// mark names; desktop.VaultIn decides which.

// vaultLink is the row on the Secrets page that leads to the Vault view.
func (u *UI) vaultLink(d toolsData) fyne.CanvasObject {
	summary := desktop.VaultSummary(d.Seen, d.Strict)
	if d.SeenErr != nil {
		summary = sentence(d.SeenErr.Error())
	}

	row := listRow(kit.NewIconView(kit.IconFolder, theme.ColorNamePrimary, 18),
		rowName(kit.Bold(desktop.VaultTitle)), rowNotes(desktop.StrictState{}, kit.Muted(summary)),
		nil, nil, true)

	return kit.Card(nil, newTapRow(row, func() {
		u.navigate(desktop.Route{Name: desktop.RouteVault})
	}))
}

func (u *UI) vaultBody(d toolsData, id string) fyne.CanvasObject {
	title := kit.Heading(desktop.VaultTitle)

	if d.SeenErr != nil {
		return page(title, kit.Wrapped(sentence(d.SeenErr.Error())))
	}

	addr, folder := desktop.ParseVaultRouteID(id)

	crumbs := []fyne.CanvasObject{}

	for i, c := range desktop.VaultBreadcrumb(addr, folder) {
		if i > 0 {
			crumbs = append(crumbs, kit.Muted("/"))
		}

		if c.Route.Name == desktop.RouteVault && c.Route.ID == id {
			crumbs = append(crumbs, kit.Bold(c.Label))

			continue
		}

		route := c.Route
		crumbs = append(crumbs, kit.Hyperlink(c.Label, func() {
			u.navigate(route)
		}))
	}

	var rows []fyne.CanvasObject

	if addr == "" {
		for _, a := range desktop.VaultAddresses(d.Seen, d.Strict) {
			route := desktop.Route{Name: desktop.RouteVault, ID: desktop.VaultRouteID(a.Addr, "")}

			row := listRow(kit.NewIconView(kit.IconFolder, theme.ColorNamePrimary, 18),
				rowName(kit.Bold(a.Addr)), rowNotes(desktop.StrictState{}, kit.Muted(a.Summary())),
				nil, u.forgetButton(d, a.Addr, ""), true)

			rows = append(rows, newTapRow(row, func() { u.navigate(route) }))
		}

		if len(rows) == 0 {
			rows = append(rows, note(desktop.VaultNone))
		}

		return page(title, container.NewVBox(container.NewHBox(crumbs...), kit.Card(nil, rows...)))
	}

	folders, paths := desktop.VaultIn(d.Seen, d.Strict, addr, folder)

	for _, f := range folders {
		route := desktop.Route{Name: desktop.RouteVault, ID: desktop.VaultRouteID(addr, f.Path)}
		strict := desktop.VaultFolderStrict(d.Strict, addr, f.Path)

		var notes []fyne.CanvasObject
		if f.Secrets > 0 || f.Folders > 0 {
			notes = append(notes, kit.Muted(f.Summary()))
		}

		row := listRow(kit.NewIconView(kit.IconFolder, theme.ColorNamePrimary, 18),
			rowName(kit.Bold(f.Name)), rowNotes(strict, notes...),
			u.strictToggle(strict), u.forgetButton(d, addr, f.Path+"/"), true)

		rows = append(rows, newTapRow(row, func() { u.navigate(route) }))
	}

	now := time.Now()

	for _, p := range paths {
		strict := desktop.VaultPathStrict(d.Strict, addr, p.Name)

		rows = append(rows, listRow(strictLock(strict),
			rowName(kit.Mono(p.Leaf)), rowNotes(strict, kit.Muted(desktop.VaultReadLine(d.Seen, addr, p.Name, now))),
			u.strictToggle(strict), u.forgetButton(d, addr, p.Name), false))
	}

	if len(rows) == 0 {
		rows = append(rows, note("Nothing read here."))
	}

	return page(title, container.NewVBox(container.NewHBox(crumbs...), kit.Card(nil, rows...)))
}

// forgetButton drops what has been seen at target — a path, a folder
// ending in "/", or everything at the address for an empty one — from the
// list, after asking. It is nil where nothing has been seen, as for a path
// only a mark names: there is nothing to forget, and the mark is lifted
// with its check. Forgetting never touches a mark (§10).
func (u *UI) forgetButton(d toolsData, addr, target string) fyne.CanvasObject {
	if desktop.VaultSeenUnder(d.Seen, addr, target) == 0 {
		return nil
	}

	title, body := desktop.VaultForgetQuestion(d.Seen, d.Strict, addr, target)

	b := widget.NewButton(desktop.ForgetLabel, func() {
		u.Confirm(title, body, desktop.ForgetLabel, func() {
			tools := u.host.Tools()

			u.Go(func() {
				n, err := tools.ForgetSeenVaultPaths(addr, target)

				switch {
				case err != nil:
					u.toast(sentence(err.Error()))
				case n == 1:
					u.toast("Forgot 1 Vault path.")
				default:
					u.toast(fmt.Sprintf("Forgot %d Vault paths.", n))
				}

				u.do(u.repaintSecrets)
			})
		})
	})
	b.Importance = widget.LowImportance

	return b
}
