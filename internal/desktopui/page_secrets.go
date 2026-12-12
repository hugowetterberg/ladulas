package desktopui

import (
	"maps"
	"strings"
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

// asideWidth is the width the Secrets page's configuration cards ask for
// beside the list.
const asideWidth = 260

// The words on the Secrets page.
const (
	addSecretLabel = "Add secret"
	replaceLabel   = "Replace"
	searchLabel    = "Find a secret"

	// secretsPendingNote is what the Secrets page's footer says while the
	// Vault or api:// settings are changed and not saved.
	secretsPendingNote = "The Vault and API endpoint settings are changed and not saved."
)

func (u *UI) secretsBody(d toolsData, folder string) fyne.CanvasObject {
	add := addButton(addSecretLabel, func() {
		name := ""
		if folder != "" {
			name = folder + "/"
		}

		u.openSecretSheet(secretSheetFor{name: name, saved: u.repaintSecrets})
	})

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

	cards, foot := u.secretsConfigCards()
	aside := container.NewVBox(cards...)

	// The configuration is an aside to the list, as the mockup draws it,
	// and goes under it only when the window is too narrow for both. Its
	// Save is the page's footer, there only while a change is pending.
	return kit.WithFooter(page(title, kit.NewAside(u.relayout, 16, main, kit.NewPreferred(asideWidth, aside))), foot)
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
		strict := desktop.FolderStrict(marks, f.Path)

		row := listRow(kit.NewIconView(kit.IconFolder, theme.ColorNamePrimary, 18),
			rowName(kit.Bold(f.Name)), rowNotes(strict, kit.Muted(f.Summary())),
			u.strictToggle(strict), nil, true)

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
	notes := []fyne.CanvasObject{}
	for _, use := range used[s.Name] {
		notes = append(notes, kit.NewPill(use.Label()))
	}

	// The words go in one label: each label keeps an inset round its text,
	// and two of them side by side cost the room the second one needs.
	var words []string
	if len(notes) == 0 {
		words = append(words, desktop.NotUsed)
	}

	if line := desktop.HandedOutLine(u.handedOut, s.Name, u.handedOut != nil, time.Now()); line != "" {
		words = append(words, line)
	}

	if len(words) > 0 {
		notes = append(notes, kit.Muted(strings.Join(words, " · ")))
	}

	replace := rowButton(replaceLabel, kit.ButtonSecondary, func() {
		u.openSecretSheet(secretSheetFor{name: s.Name, replace: true, saved: u.repaintSecrets})
	})

	remove := rowButton("Delete", kit.ButtonDanger, func() {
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

	strict := desktop.SecretStrict(marks, s.Name)

	return listRow(strictLock(strict), rowName(kit.Mono(s.Leaf)), rowNotes(strict, notes...),
		u.strictToggle(strict), container.NewHBox(replace, remove), false)
}

// The right-hand columns of the Secrets page's rows and the Vault view's:
// the Strict lock, the actions, and the way into a folder. Fixed widths,
// as the MCP list's, so that the locks and the buttons line up from a
// folder row to a secret row whatever each row holds; a row with no action
// or no way in leaves its column empty rather than letting the others
// slide right into it.
const (
	actionsColumn = 136
	navColumn     = 24
)

// listRow is one row of the Secrets page or the Vault view: an icon, the
// name over its notes, then the columns. strict and actions may be nil, and
// leave their columns empty; nav draws the chevron of a row that opens.
func listRow(icon, name, notes, strict, actions fyne.CanvasObject, nav bool) fyne.CanvasObject {
	chevron := kit.Spacer()
	if nav {
		chevron = widget.NewIcon(theme.NavigateNextIcon())
	}

	columns := container.NewHBox(kit.Column(navColumn, chevron))

	// A row with neither, such as the way into the Vault view, gives their
	// room to its notes; its chevron still lines up.
	if strict != nil || actions != nil {
		if strict == nil {
			strict = kit.Spacer()
		}

		if actions == nil {
			actions = kit.Spacer()
		}

		columns.Objects = append([]fyne.CanvasObject{
			kit.Column(strictWidth().Width, strict), kit.Column(actionsColumn, actions),
		}, columns.Objects...)
	}

	return container.NewBorder(nil, nil,
		kit.InsetLeading(container.NewCenter(icon)),
		kit.InsetTrailing(columns),
		container.New(kit.HeadBody{}, name, notes))
}

// rowName is a row's name, cut short rather than pushing the columns out.
func rowName(l *widget.Label) *widget.Label {
	l.Truncation = fyne.TextTruncateEllipsis

	return l
}

// rowNotes is the line under a row's name: what it is used by, when it was
// last handed out or read, and the folder mark that makes it strict when
// one does. Labels in it are quiet and small. When it runs out of room one
// note is cut short rather than going — the strict note, which is what
// explains a check that cannot be cleared, or else the last of the words —
// and the rest give way, words before pills.
func rowNotes(strict desktop.StrictState, notes ...fyne.CanvasObject) fyne.CanvasObject {
	items := make([]kit.FitItem, 0, len(notes)+1)
	main := -1

	for _, o := range notes {
		it := kit.FitItem{Obj: o, Prio: kit.PrioInfo}

		if l, ok := o.(*widget.Label); ok {
			l.SizeName = theme.SizeNameCaptionText
			l.Importance = widget.LowImportance
			it.Prio = kit.PrioDetail
			main = len(items)
		}

		items = append(items, it)
	}

	if strict.Via != "" && !strict.Own {
		via := kit.Muted(desktop.StrictThrough(strict.Via))
		via.SizeName = theme.SizeNameCaptionText
		via.Importance = widget.WarningImportance
		via.Truncation = fyne.TextTruncateEllipsis
		main = len(items)
		items = append(items, kit.FitItem{Obj: via})
	}

	// Only the one cut short may be: a label that truncates asks for no
	// more than its ellipsis, and the others would be drawn as one.
	if main >= 0 {
		items[main].Main = true
		items[main].Obj.(*widget.Label).Truncation = fyne.TextTruncateEllipsis
	}

	return kit.NewInsetFitRow(items...)
}

// strictLock is the lock beside a secret or a Vault path, drawn in the
// warning colour when it is strict: a person hands it over every time.
func strictLock(strict desktop.StrictState) fyne.CanvasObject {
	lock := theme.ColorNamePlaceHolder
	if strict.Strict() {
		lock = theme.ColorNameWarning
	}

	return kit.NewIconView(kit.IconLock, lock, 16)
}

// secretsConfigCards are the resolver's configuration, read when drawn:
// Vault, the api:// template and the profiles, and the footer that saves
// the first two. The footer is there only while what is typed differs from
// what was read, and says so; Revert puts back what was read.
func (u *UI) secretsConfigCards() ([]fyne.CanvasObject, *kit.Footer) {
	tools := u.host.Tools()

	addr := widget.NewEntry()
	addr.SetPlaceHolder("https://vault.example")

	cache := kit.NewCheck("Keep reads until locked", nil)

	template := widget.NewEntry()
	template.SetPlaceHolder("https://{name}.api.example")

	profiles := container.NewVBox(kit.Muted("Reading…"))
	said := newSaid()

	save := kit.NewButton("Save", kit.ButtonPrimary, nil)
	save.Disable()

	var loaded frontend.SecretsConfig

	revert := kit.NewButton("Revert", kit.ButtonSecondary, nil)
	foot := kit.NewFooter(kit.SecondaryAction(revert, ""), kit.PrimaryAction(save, ""))
	foot.SetShown(false)

	pending := func() {
		changed := addr.Text != loaded.VaultAddr || cache.Checked != loaded.Cache ||
			template.Text != loaded.APITemplate

		if changed && !foot.Status().Visible() {
			foot.Say(secretsPendingNote)
		}

		foot.SetShown(changed)
	}

	addr.OnChanged = func(string) { pending() }
	template.OnChanged = func(string) { pending() }
	cache.OnChanged = func(bool) { pending() }

	vaultPill := kit.NewPill("")
	vaultHead := container.NewBorder(nil, nil, nil, container.NewCenter(vaultPill), kit.Subheading("Vault"))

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
				// The pill's width follows its word: lay the heading out
				// again, or the pill keeps the room an empty one had.
				vaultHead.Refresh()
			})
		})
	}

	checkVault()

	draw := func(cfg frontend.SecretsConfig) {
		loaded = cfg

		addr.SetText(cfg.VaultAddr)
		cache.SetChecked(cfg.Cache)
		template.SetText(cfg.APITemplate)

		rows := []fyne.CanvasObject{}

		for _, p := range cfg.Profiles {
			route := desktop.Route{Name: desktop.RouteProfile, ID: p.Name}
			summary := kit.Muted(desktop.ProfileSummary(p))
			summary.Truncation = fyne.TextTruncateEllipsis
			body := container.New(kit.HeadBody{}, rowName(kit.Bold(p.Name)), summary)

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
		// The cards grew: beside the list nothing else lays them out
		// again.
		u.relayout.Request()

		setSaid(said, sentence(cfg.Error))
		save.Enable()
		foot.Say("")
		pending()
	}

	revert.OnTapped = func() {
		draw(loaded)
	}

	save.OnTapped = func() {
		save.Disable()

		a, c, t := addr.Text, cache.Checked, template.Text

		u.Go(func() {
			cfg, err := tools.SetSecretsConfig(a, c, t)

			u.do(func() {
				save.Enable()

				if err != nil {
					foot.Say(sentence(err.Error()))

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

	addProfile := rowAddButton(addProfileLabel, func() {
		u.navigate(desktop.Route{Name: desktop.RouteProfile, ID: desktop.NewEntry})
	})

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
		kit.Card(vaultHead,
			field("Address", addr),
			kit.InsetLeading(cache)),
		kit.Section("API endpoints", "",
			field("Template for api://name", template)),
		said,
		kit.Section("Profiles", "", profiles, buttons(addProfile)),
	}, foot
}

// strictLabels are the words on a row's lock.
var strictLabels = map[kit.LockState]string{
	kit.LockStrict:  desktop.StrictLabel,
	kit.LockOpen:    desktop.NotStrictLabel,
	kit.LockLifting: desktop.StrictLiftingLabel,
}

// newStrictLock is a row's lock in a state, with the rows' words.
func newStrictLock(state kit.LockState, tapped func()) *kit.StrictLock {
	l := kit.NewStrictLock(state, tapped)
	l.Labels = strictLabels

	return l
}

// strictWidth is the Strict column's width: the widest the lock is in any
// of its states, so that a row's lock does not change width as it closes
// or lifts and every row's lines up with the next.
func strictWidth() fyne.Size {
	var out fyne.Size

	for _, state := range []kit.LockState{kit.LockStrict, kit.LockOpen, kit.LockLifting} {
		out = out.Max(newStrictLock(state, nil).MinSize())
	}

	return out
}

// strictToggle is a row's Strict mark as a lock (decision BP, and the touch
// and feedback kit's kit.StrictLock). Marking snaps it shut and takes effect
// at once. Clearing asks a person: the shackle lifts halfway and the lock
// says it is waiting until the answer comes back and the page is drawn
// again, shut if the lift was refused and open if it was approved. A row
// made strict by a folder above it has its lock shut and disabled, since
// its own toggle would change nothing; the note under its name (rowNotes)
// says which folder. The lock is the column's width in every state, so the
// column lines up.
func (u *UI) strictToggle(st desktop.StrictState) fyne.CanvasObject {
	size := strictWidth()
	sized := func(l *kit.StrictLock) fyne.CanvasObject {
		return container.NewGridWrap(size, l)
	}

	if st.Via != "" && !st.Own {
		lock := newStrictLock(kit.LockStrict, nil)
		lock.Disable()

		return sized(lock)
	}

	state := kit.LockOpen
	if st.Own {
		state = kit.LockStrict
	}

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

	var lock *kit.StrictLock

	lock = newStrictLock(state, func() {
		switch lock.State() {
		case kit.LockLifting:
			// A lift is already waiting for a person.
			return
		case kit.LockOpen:
			lock.SetState(kit.LockStrict)

			u.act("Marked "+label+" strict.", func() error {
				_, err := set(true)
				u.do(u.repaintSecrets)

				return err
			})

			return
		case kit.LockStrict:
		}

		// The answer can take as long as a signing request; the
		// shackle stays half up until it comes.
		lock.SetState(kit.LockLifting)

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
	})

	return sized(lock)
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
