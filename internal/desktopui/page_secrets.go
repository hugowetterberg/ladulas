package desktopui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/internal/frontend"
)

// Secrets (decision BQ): the store's local:// secrets, one folder at a time.
// A secret's name is its path — tt/elephant-stream/stage/relay_password —
// so the folders are the slashes in the names, at any depth, and a folder
// is a route of its own that slides in over its parent. Search looks
// through every folder. A value is never drawn: it is typed into a sheet
// that hides it, replaced, or deleted with its secret.
//
// Beside the secrets, the resolver's own configuration: the Vault address
// and cache, the api:// endpoint template, and the profiles.

// The words on the Secrets page.
const (
	addSecretLabel = "Add secret"
	replaceLabel   = "Replace"
	searchLabel    = "Find a secret"
)

func (u *UI) secretsBody(d toolsData, folder string) fyne.CanvasObject {
	add := widget.NewButtonWithIcon(addSecretLabel, kit.ThemedIcon(kit.IconPlus, theme.ColorNameForeground), func() {
		name := ""
		if folder != "" {
			name = folder + "/"
		}

		u.openSecretSheet(secretSheetFor{name: name, saved: u.repaintSecrets})
	})
	add.Importance = widget.HighImportance

	title := titleBar(desktop.SecretsTitle, add)

	if d.nameErr != nil {
		return page(title, kit.Wrapped(sentence(d.nameErr.Error())))
	}

	used := desktop.UsedBy(d.cfg)

	search := widget.NewEntry()
	search.SetPlaceHolder(searchLabel)
	search.ActionItem = widget.NewIcon(kit.ThemedIcon(kit.IconSearch, theme.ColorNamePlaceHolder))

	browse := u.secretsFolder(d.names, folder, used)
	found := container.NewVBox()
	found.Hide()

	search.OnChanged = func(q string) {
		if q == "" {
			found.Hide()
			browse.Show()

			return
		}

		rows := []fyne.CanvasObject{}
		for _, row := range desktop.SearchSecrets(d.names, q) {
			rows = append(rows, u.secretRow(row, used))
		}

		if len(rows) == 0 {
			rows = append(rows, note("No secret holds that."))
		}

		found.Objects = []fyne.CanvasObject{kit.Card(nil, rows...)}
		found.Refresh()
		found.Show()
		browse.Hide()
	}

	main := container.NewVBox(search, browse, found)

	aside := container.NewVBox(u.secretsConfigCards()...)

	return page(title, kit.NewAdaptive(u.relayout, false, 16, 0, main, kit.NewPreferred(300, aside)))
}

// repaintSecrets draws the Secrets page again after a change, if it is
// the page on screen.
func (u *UI) repaintSecrets() {
	if u.route.Name == desktop.RouteSecrets {
		u.navigate(u.route)
	}
}

// secretsFolder is one folder: the way back up, its folders, then its
// secrets.
func (u *UI) secretsFolder(names []string, folder string, used map[string][]desktop.SecretUse) fyne.CanvasObject {
	crumbs := []fyne.CanvasObject{}

	for i, c := range desktop.Breadcrumb(folder) {
		if i > 0 {
			crumbs = append(crumbs, kit.Muted("/"))
		}

		if c.Path == folder {
			crumbs = append(crumbs, kit.Bold(c.Label))

			continue
		}

		route := desktop.Route{Name: desktop.RouteSecrets, ID: c.Path}
		crumbs = append(crumbs, kit.Hyperlink(c.Label, func() {
			u.navigate(route)
		}))
	}

	folders, secrets := desktop.SecretsIn(names, folder)
	rows := make([]fyne.CanvasObject, 0, len(folders)+len(secrets))

	for _, f := range folders {
		route := desktop.Route{Name: desktop.RouteSecrets, ID: f.Path}

		// A Strict toggle for the folder (sqlite-state step 3) goes on
		// this row, beside the count.
		row := container.NewBorder(nil, nil,
			kit.InsetLeading(container.NewCenter(kit.NewIconView(kit.IconFolder, theme.ColorNamePrimary, 18))),
			kit.InsetTrailing(container.NewHBox(
				container.NewCenter(kit.Muted(f.Summary())),
				container.NewCenter(widget.NewIcon(theme.NavigateNextIcon())))),
			kit.Bold(f.Name))

		rows = append(rows, newTapRow(row, func() {
			u.navigate(route)
		}))
	}

	for _, s := range secrets {
		rows = append(rows, u.secretRow(s, used))
	}

	if len(rows) == 0 {
		rows = append(rows, note("No secrets here."))
	}

	return container.NewVBox(container.NewHBox(crumbs...), kit.Card(nil, rows...))
}

// secretRow is one secret: its name, where it is configured, and what can
// be done to it.
func (u *UI) secretRow(s desktop.SecretRow, used map[string][]desktop.SecretUse) fyne.CanvasObject {
	name := kit.Mono(s.Leaf)
	name.Truncation = fyne.TextTruncateEllipsis

	uses := []fyne.CanvasObject{}
	for _, use := range used[s.Name] {
		uses = append(uses, container.NewCenter(kit.NewPill(use.Label())))
	}

	if len(uses) == 0 {
		quiet := kit.Muted(desktop.NotUsed)
		quiet.SizeName = theme.SizeNameCaptionText
		uses = append(uses, container.NewCenter(quiet))
	}

	replace := widget.NewButton(replaceLabel, func() {
		u.openSecretSheet(secretSheetFor{name: s.Name, replace: true, saved: u.repaintSecrets})
	})
	replace.Importance = widget.LowImportance

	remove := widget.NewButton("Delete", func() {
		u.Confirm("Delete "+s.Name+"?", "Anything that references it stops resolving.", "Delete", func() {
			u.act("Deleted "+s.Name+".", func() error {
				err := u.host.Tools().DeleteSecret(s.Name)
				if err == nil {
					u.do(u.repaintSecrets)
				}

				return err
			})
		})
	})
	remove.Importance = widget.DangerImportance

	// A Strict toggle for the secret (sqlite-state step 3) goes with
	// these actions.
	actions := container.NewHBox(replace, remove)

	return container.NewBorder(nil, nil,
		kit.InsetLeading(container.NewCenter(kit.NewIconView(kit.IconLock, theme.ColorNamePlaceHolder, 16))),
		kit.InsetTrailing(container.NewHBox(container.NewHBox(uses...), actions)),
		name)
}

// secretsConfigCards are the resolver's configuration, read when drawn:
// Vault, the api:// template and the profiles.
func (u *UI) secretsConfigCards() []fyne.CanvasObject {
	tools := u.host.Tools()

	addr := widget.NewEntry()
	addr.SetPlaceHolder("https://vault.example")

	cache := widget.NewCheck("Keep reads until locked", nil)

	template := widget.NewEntry()
	template.SetPlaceHolder("https://{name}.api.example")

	profiles := container.NewVBox(kit.Muted("Reading…"))
	said := newSaid()

	save := widget.NewButton("Save", nil)
	save.Disable()

	draw := func(cfg frontend.SecretsConfig) {
		addr.SetText(cfg.VaultAddr)
		cache.SetChecked(cfg.Cache)
		template.SetText(cfg.APITemplate)

		rows := []fyne.CanvasObject{}

		for _, p := range cfg.Profiles {
			rows = append(rows, container.New(kit.HeadBody{}, kit.Bold(p.Name), kit.Muted(desktop.ProfileSummary(p))))
		}

		if len(rows) == 0 {
			rows = append(rows, note("No profiles."))
		}

		profiles.Objects = rows
		profiles.Refresh()

		setSaid(said, sentence(cfg.Error))
		save.Enable()
	}

	save.OnTapped = func() {
		save.Disable()

		a, c, t := addr.Text, cache.Checked, template.Text

		u.Go(func() {
			cfg, err := tools.SetSecretsConfig(a, c, t)

			u.do(func() {
				save.Enable()

				if err != nil {
					setSaid(said, sentence(err.Error()))

					return
				}

				draw(cfg)
			})

			if err == nil {
				u.toast("Saved.")
			}
		})
	}

	holder := u.page

	u.Go(func() {
		cfg, err := tools.SecretsConfig()

		u.do(func() {
			if u.page != holder {
				return
			}

			if err != nil {
				setSaid(said, sentence(err.Error()))

				return
			}

			draw(cfg)
		})
	})

	return []fyne.CanvasObject{
		kit.Section("Vault", "",
			field("Address", addr),
			kit.InsetLeading(cache)),
		kit.Section("API endpoints", "",
			field("Template for api://name", template)),
		container.NewHBox(save),
		said,
		kit.Section("Profiles", "", profiles),
	}
}
