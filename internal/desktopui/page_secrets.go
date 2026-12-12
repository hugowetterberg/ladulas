package desktopui

import (
	"maps"
	"time"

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

	if d.NamesErr != nil {
		return page(title, kit.Wrapped(sentence(d.NamesErr.Error())))
	}

	used := desktop.UsedBy(d.Config)

	u.handedOut = nil
	if d.HandedOutKnown() {
		u.handedOut = map[string]time.Time{}
		maps.Copy(u.handedOut, d.Status.HandedOut)
	}

	search := widget.NewEntry()
	search.SetPlaceHolder(searchLabel)
	search.ActionItem = widget.NewIcon(kit.ThemedIcon(kit.IconSearch, theme.ColorNamePlaceHolder))

	browse := u.secretsFolder(d.Names, folder, used, d.Strict)
	found := container.NewVBox()
	found.Hide()

	search.OnChanged = func(q string) {
		if q == "" {
			found.Hide()
			browse.Show()

			return
		}

		rows := []fyne.CanvasObject{}
		for _, row := range desktop.SearchSecrets(d.Names, q) {
			rows = append(rows, u.secretRow(row, used, d.Strict))
		}

		if len(rows) == 0 {
			rows = append(rows, note("No secret holds that."))
		}

		found.Objects = []fyne.CanvasObject{kit.Card(nil, rows...)}
		found.Refresh()
		found.Show()
		browse.Hide()
	}

	main := container.NewVBox(search, browse, found, u.vaultLink(d))

	aside := container.NewVBox(u.secretsConfigCards()...)

	return page(title, kit.NewAdaptive(u.relayout, false, 16, 0, main, kit.NewPreferred(300, aside)))
}

// repaintSecrets draws the Secrets page again after a change, if it is
// the page on screen.
func (u *UI) repaintSecrets() {
	if u.route.Name == desktop.RouteSecrets || u.route.Name == desktop.RouteVault {
		u.navigate(u.route)
	}
}

// secretsFolder is one folder: the way back up, its folders, then its
// secrets.
func (u *UI) secretsFolder(
	names []string, folder string, used map[string][]desktop.SecretUse, marks frontend.StrictMarks,
) fyne.CanvasObject {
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

		row := container.NewBorder(nil, nil,
			kit.InsetLeading(container.NewCenter(kit.NewIconView(kit.IconFolder, theme.ColorNamePrimary, 18))),
			kit.InsetTrailing(container.NewHBox(
				container.NewCenter(kit.Muted(f.Summary())),
				container.NewCenter(u.strictToggle(desktop.FolderStrict(marks, f.Path))),
				container.NewCenter(widget.NewIcon(theme.NavigateNextIcon())))),
			kit.Bold(f.Name))

		rows = append(rows, newTapRow(row, func() {
			u.navigate(route)
		}))
	}

	for _, s := range secrets {
		rows = append(rows, u.secretRow(s, used, marks))
	}

	if len(rows) == 0 {
		rows = append(rows, note("No secrets here."))
	}

	return container.NewVBox(container.NewHBox(crumbs...), kit.Card(nil, rows...))
}

// secretRow is one secret: its name, where it is configured, and what can
// be done to it.
func (u *UI) secretRow(s desktop.SecretRow, used map[string][]desktop.SecretUse, marks frontend.StrictMarks) fyne.CanvasObject {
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

	if line := desktop.HandedOutLine(u.handedOut, s.Name, u.handedOut != nil, time.Now()); line != "" {
		last := kit.Muted(line)
		last.SizeName = theme.SizeNameCaptionText
		uses = append(uses, container.NewCenter(last))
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

	strict := desktop.SecretStrict(marks, s.Name)
	actions := container.NewHBox(container.NewCenter(u.strictToggle(strict)), replace, remove)

	// A strict secret's lock is drawn in the warning colour: a person
	// hands it over every time.
	lock := theme.ColorNamePlaceHolder
	if strict.Strict() {
		lock = theme.ColorNameWarning
	}

	return container.NewBorder(nil, nil,
		kit.InsetLeading(container.NewCenter(kit.NewIconView(kit.IconLock, lock, 16))),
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

	vaultPill := kit.NewPill("")

	checkVault := func() {
		u.Go(func() {
			h, err := tools.VaultHealth()

			word, tone := desktop.VaultPill(h)
			if err != nil {
				word, tone = "", desktop.ToneNeutral
			}

			u.do(func() {
				vaultPill.Set(word)
				vaultPill.SetTone(pillTone(tone))
			})
		})
	}

	checkVault()

	draw := func(cfg frontend.SecretsConfig) {
		addr.SetText(cfg.VaultAddr)
		cache.SetChecked(cfg.Cache)
		template.SetText(cfg.APITemplate)

		rows := []fyne.CanvasObject{}

		for _, p := range cfg.Profiles {
			route := desktop.Route{Name: desktop.RouteProfile, ID: p.Name}
			body := container.New(kit.HeadBody{}, kit.Bold(p.Name), kit.Muted(desktop.ProfileSummary(p)))

			rows = append(rows, newTapRow(container.NewBorder(nil, nil, nil,
				container.NewCenter(widget.NewIcon(theme.NavigateNextIcon())), body), func() {
				u.navigate(route)
			}))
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
				checkVault()
			})

			if err == nil {
				u.toast("Saved.")
			}
		})
	}

	addProfile := widget.NewButtonWithIcon(addProfileLabel, kit.ThemedIcon(kit.IconPlus, theme.ColorNameForeground), func() {
		u.navigate(desktop.Route{Name: desktop.RouteProfile, ID: desktop.NewEntry})
	})
	addProfile.Importance = widget.LowImportance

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

	vaultHead := container.NewBorder(nil, nil, nil, container.NewCenter(vaultPill), kit.Subheading("Vault"))

	return []fyne.CanvasObject{
		kit.Card(vaultHead,
			field("Address", addr),
			kit.InsetLeading(cache)),
		kit.Section("API endpoints", "",
			field("Template for api://name", template)),
		container.NewHBox(save),
		said,
		kit.Section("Profiles", "", profiles, buttons(addProfile)),
	}
}

// strictToggle is a row's Strict check (decision BP). Marking takes effect
// at once. Clearing it asks a person, and the check stays as it was until
// the page is drawn again after the answer. A row made strict by a folder
// above it says so instead, since its own toggle would change nothing.
func (u *UI) strictToggle(st desktop.StrictState) fyne.CanvasObject {
	if st.Via != "" && !st.Own {
		via := kit.Muted(desktop.StrictLabel + " (" + st.Via + ")")
		via.SizeName = theme.SizeNameCaptionText

		return via
	}

	check := widget.NewCheck(desktop.StrictLabel, nil)
	check.SetChecked(st.Own)

	tools := u.host.Tools()

	label := st.Target
	if st.Addr != "" {
		label = "vault://" + st.Target
	}

	// A Vault row's mark is scoped to its address (decision BP, step 5).
	set := func(strict bool) (bool, error) {
		if st.Addr != "" {
			_, lifted, err := tools.SetVaultStrict(st.Addr, st.Target, strict)

			return lifted, err
		}

		_, lifted, err := tools.SetStrict(st.Target, strict)

		return lifted, err
	}

	check.OnChanged = func(on bool) {
		if on == st.Own {
			return
		}

		if on {
			u.act("Marked "+label+" strict.", func() error {
				_, err := set(true)
				u.do(u.repaintSecrets)

				return err
			})

			return
		}

		// The answer can take as long as a signing request; keep the
		// check where it was until it comes.
		check.SetChecked(true)

		u.Go(func() {
			u.toast(desktop.StrictLiftAsked)

			lifted, err := set(false)

			switch {
			case err != nil:
				u.toast(sentence(err.Error()))
			case !lifted:
				u.toast(desktop.StrictLiftRefused)
			default:
				u.toast("Lifted the strict mark on " + label + ".")
			}

			u.do(u.repaintSecrets)
		})
	}

	return check
}

// pillTone is a desktop tone word as a pill's tone.
func pillTone(tone string) kit.Tone {
	switch tone {
	case desktop.ToneGood:
		return kit.ToneGood
	case desktop.ToneBad:
		return kit.ToneBad
	case desktop.ToneWarn:
		return kit.ToneWarn
	default:
		return kit.ToneNeutral
	}
}
