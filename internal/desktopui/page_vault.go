package desktopui

import (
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

	row := container.NewBorder(nil, nil,
		kit.InsetLeading(container.NewCenter(kit.NewIconView(kit.IconFolder, theme.ColorNamePrimary, 18))),
		kit.InsetTrailing(container.NewHBox(
			container.NewCenter(kit.Muted(summary)),
			container.NewCenter(widget.NewIcon(theme.NavigateNextIcon())))),
		kit.Bold(desktop.VaultTitle))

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

			row := container.NewBorder(nil, nil,
				kit.InsetLeading(container.NewCenter(kit.NewIconView(kit.IconFolder, theme.ColorNamePrimary, 18))),
				kit.InsetTrailing(container.NewHBox(
					container.NewCenter(kit.Muted(a.Summary())),
					container.NewCenter(widget.NewIcon(theme.NavigateNextIcon())))),
				kit.Bold(a.Addr))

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

		trailing := []fyne.CanvasObject{}
		if f.Secrets > 0 || f.Folders > 0 {
			trailing = append(trailing, container.NewCenter(kit.Muted(f.Summary())))
		}

		trailing = append(trailing,
			container.NewCenter(u.strictToggle(desktop.VaultFolderStrict(d.Strict, addr, f.Path))),
			container.NewCenter(widget.NewIcon(theme.NavigateNextIcon())))

		row := container.NewBorder(nil, nil,
			kit.InsetLeading(container.NewCenter(kit.NewIconView(kit.IconFolder, theme.ColorNamePrimary, 18))),
			kit.InsetTrailing(container.NewHBox(trailing...)),
			kit.Bold(f.Name))

		rows = append(rows, newTapRow(row, func() { u.navigate(route) }))
	}

	for _, p := range paths {
		strict := desktop.VaultPathStrict(d.Strict, addr, p.Name)

		lock := theme.ColorNamePlaceHolder
		if strict.Strict() {
			lock = theme.ColorNameWarning
		}

		name := kit.Mono(p.Leaf)
		name.Truncation = fyne.TextTruncateEllipsis

		rows = append(rows, container.NewBorder(nil, nil,
			kit.InsetLeading(container.NewCenter(kit.NewIconView(kit.IconLock, lock, 16))),
			kit.InsetTrailing(container.NewCenter(u.strictToggle(strict))),
			name))
	}

	if len(rows) == 0 {
		rows = append(rows, note("Nothing read here."))
	}

	return page(title, container.NewVBox(container.NewHBox(crumbs...), kit.Card(nil, rows...)))
}
