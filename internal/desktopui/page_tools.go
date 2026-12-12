package desktopui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/internal/frontend"
)

// The Tools pages (decision BQ): what this machine publishes to agents —
// its MCP servers and commands — and the secrets their configuration
// names. Like the Rules pages they read what they draw when they are drawn,
// since none of it is in the instance view (a phone serves the bridge, and
// a phone edits none of this), and the poll never repaints them.
//
// That is also why a server's or a command's editor is a page with its
// fields on it rather than a sheet (decision AF): the poll that would empty
// a field never reaches these pages. A secret's value is the exception, and
// is typed in a sheet of its own, never drawn on a page.

// toolsData is what a Tools page reads before it is drawn.
type toolsData struct {
	cfg     frontend.ToolsConfig
	cfgErr  error
	rules   frontend.ToolRules
	names   []string
	nameErr error
	strict  frontend.StrictMarks
	// seen are the Vault paths resolutions have read (decision BP, step
	// 5); seenErr says why they could not be read.
	seen    []frontend.SeenVaultPath
	seenErr error
	// rulesRead says rules is a reading, rather than none for want of one.
	rulesRead bool
	// status is what is running and what was last handed out; statusErr
	// says the daemon could not be asked.
	status    frontend.ToolsStatus
	statusErr error
}

// sessionsKnown says the broker said which sessions run.
func (d toolsData) sessionsKnown() bool {
	return d.statusErr == nil && d.status.SessionsError == ""
}

// handedOutKnown says the audit log said what was handed out.
func (d toolsData) handedOutKnown() bool {
	return d.statusErr == nil && d.status.HandedOutError == ""
}

// loadTools reads the published configuration, the rules and the secrets'
// names off the UI goroutine, puts the page draw makes from them into
// holder if holder is still the page on screen, and updates the sidebar's
// counts from the same reading.
func (u *UI) loadTools(holder *fyne.Container, draw func(toolsData) fyne.CanvasObject) {
	tools := u.host.Tools()
	rules := u.host.Rules()

	u.Go(func() {
		var d toolsData

		d.cfg, d.cfgErr = tools.ToolsConfig()
		d.names, d.nameErr = tools.SecretNames()

		// Marks that cannot be read are drawn as none; a toggle then
		// marks, which is the safe direction.
		d.strict, _ = tools.StrictMarks()
		d.seen, d.seenErr = tools.SeenVaultPaths()

		d.status, d.statusErr = tools.ToolsStatus()

		if rules != nil {
			// A rule count that cannot be read is drawn as none: the
			// page is about the configuration, and the Rules page says
			// what is wrong with the rules.
			var err error

			d.rules, err = rules.ToolRules("", nil)
			d.rulesRead = err == nil
		}

		u.do(func() {
			u.drawToolCounts(d)

			if u.page != holder {
				return
			}

			holder.Objects = []fyne.CanvasObject{draw(d)}
			holder.Refresh()
		})
	})
}

// drawToolCounts puts the counts a reading found on the sidebar.
func (u *UI) drawToolCounts(d toolsData) {
	servers, commands, secrets := -1, -1, -1

	if d.cfgErr == nil {
		servers, commands = len(d.cfg.Servers), len(d.cfg.Commands)
	}

	if d.nameErr == nil {
		secrets = len(d.names)
	}

	u.nav.setTools(servers, commands, secrets)

	if d.rulesRead {
		u.nav.setRuleProblems(len(d.rules.Problems))
	}
}

// refreshToolCounts reads the counts for the sidebar alone: at the first
// reading of an open store, and after a change made outside the Tools
// pages. Call it off the UI goroutine.
func (u *UI) refreshToolCounts() {
	tools := u.host.Tools()
	if tools == nil {
		return
	}

	var d toolsData

	d.cfg, d.cfgErr = tools.ToolsConfig()
	d.names, d.nameErr = tools.SecretNames()

	if rules := u.host.Rules(); rules != nil {
		var err error

		d.rules, err = rules.ToolRules("", nil)
		d.rulesRead = err == nil
	}

	u.do(func() {
		u.drawToolCounts(d)
	})
}

// toolsPage is a Tools page at route, read and then drawn. Call it on the
// UI goroutine.
func (u *UI) toolsPage(route desktop.Route) fyne.CanvasObject {
	title := map[string]string{
		desktop.RouteMCP:      desktop.MCPTitle,
		desktop.RouteCommands: desktop.CommandsTitle,
		desktop.RouteSecrets:  desktop.SecretsTitle,
		desktop.RouteVault:    desktop.VaultTitle,
		desktop.RouteProfile:  desktop.ProfileTitle(route.ID),
	}[route.Name]

	if u.host.Tools() == nil {
		return page(kit.Heading(title), kit.Wrapped("This window cannot reach the daemon's configuration."))
	}

	holder := container.NewStack(page(kit.Heading(title), kit.Muted("Reading…")))

	u.loadTools(holder, func(d toolsData) fyne.CanvasObject {
		switch route.Name {
		case desktop.RouteMCP:
			if route.ID == "" {
				return u.mcpListBody(d)
			}

			u.serverEdit = u.mcpEditor(d, route.ID)

			return u.serverEdit.obj
		case desktop.RouteCommands:
			if route.ID == "" {
				return u.commandsListBody(d)
			}

			return u.commandEditor(d, route.ID).obj
		case desktop.RouteVault:
			return u.vaultBody(d, route.ID)
		case desktop.RouteProfile:
			return u.profilePage(route.ID)
		default:
			return u.secretsBody(d, route.ID)
		}
	})

	return holder
}

// backTo is the link at the top of an entry's page back to its list.
func (u *UI) backTo(label string, route desktop.Route) fyne.CanvasObject {
	back := widget.NewButtonWithIcon(label, theme.NavigateBackIcon(), func() {
		u.navigate(route)
	})
	back.Importance = widget.LowImportance

	return container.NewHBox(back)
}

// editorFooter is an entry editor's foot, as the rule sheet's: the
// destructive action at the left, Cancel and then Save at the right.
// remove may be nil, for an entry not saved yet.
func editorFooter(remove, cancel, save *widget.Button) fyne.CanvasObject {
	objs := []fyne.CanvasObject{}

	if remove != nil {
		remove.Importance = widget.DangerImportance
		objs = append(objs, remove)
	}

	save.Importance = widget.HighImportance
	objs = append(objs, layout.NewSpacer(), cancel, save)

	return container.NewVBox(widget.NewSeparator(),
		kit.Pad(8, 12, kit.PageMargin, kit.PageMargin, container.NewHBox(objs...)))
}

// editorPage is an editor: the fields scrolling, the footer pinned under
// them.
func editorPage(foot fyne.CanvasObject, sections ...fyne.CanvasObject) fyne.CanvasObject {
	return container.NewBorder(nil, foot, nil, nil, page(sections...))
}

// rulesCard is an entry's rules, drawn as the Rules page draws them, with
// the way to them.
func (u *UI) rulesCard(key string, rules []frontend.ToolRule) fyne.CanvasObject {
	open := widget.NewButton("Open in Rules", func() {
		u.navigate(desktop.RuleGroupRoute(key))
	})

	var rows []fyne.CanvasObject

	for _, rule := range rules {
		word, tone := desktop.RulePill(rule)

		line := []fyne.CanvasObject{container.NewCenter(pill(word, tone))}

		if m, err := desktop.ParseRuleMatch(rule.Match); err == nil {
			chips, _ := desktop.MatchChips(m)
			line = append(line, newChipFlow(chips...))
		}

		rows = append(rows, kit.InsetSides(container.NewBorder(nil, nil, line[0], nil, line[1:]...)))
	}

	if len(rows) == 0 {
		rows = append(rows, note(desktop.RulesCount(0)))
	}

	rows = append(rows, buttons(open))

	return kit.Section("Rules", "", rows...)
}

// varsEditor is the rows of an environment or of a server's headers: a
// name and a value each, where a value that is one secret reference is
// drawn as the secret, and the lock beside it picks one. Use it on the UI
// goroutine.
type varsEditor struct {
	u *UI
	// owner names the server or command, which is where a new secret's
	// name starts; what says it in a sentence ("the MCP server grafana").
	owner, what string

	// plain leaves out the lock: values that are never a secret, such as a
	// profile's api:// endpoints.
	plain bool

	rows *fyne.Container
	vars []*varRow
	obj  fyne.CanvasObject
}

// varRow is one variable.
type varRow struct {
	name  *widget.Entry
	value *widget.Entry
	// secret is the value drawn as the secret it names; tapping it turns
	// it back into text.
	secret *widget.Button
	slot   *fyne.Container
	obj    fyne.CanvasObject
}

func (u *UI) newVarsEditor(owner, what, add string, vars []frontend.ConfigVar) *varsEditor {
	return u.newVarsEditorWith(owner, what, add, false, vars)
}

func (u *UI) newVarsEditorWith(owner, what, add string, plain bool, vars []frontend.ConfigVar) *varsEditor {
	e := &varsEditor{u: u, owner: owner, what: what, plain: plain, rows: container.NewVBox()}

	for _, v := range vars {
		e.add(v.Name, v.Value)
	}

	addButton := widget.NewButtonWithIcon(add, kit.ThemedIcon(kit.IconPlus, theme.ColorNameForeground), func() {
		e.add("", "")
	})
	addButton.Importance = widget.LowImportance

	// The rows line up with the fields above them, which sit a little in
	// from the card's edge.
	e.obj = container.NewVBox(kit.Pad(0, 0, 8, 0, e.rows), container.NewHBox(addButton))

	return e
}

// add puts a row at the end.
func (e *varsEditor) add(name, value string) {
	r := &varRow{name: widget.NewEntry(), value: widget.NewEntry()}

	r.name.SetPlaceHolder("NAME")
	r.name.SetText(name)
	r.name.TextStyle.Monospace = true
	r.value.SetPlaceHolder("Value, or pick a secret")

	if e.plain {
		r.name.SetPlaceHolder("name")
		r.value.SetPlaceHolder("https://")
	}

	r.secret = widget.NewButtonWithIcon("", kit.ThemedIcon(kit.IconLock, theme.ColorNamePrimary), func() {
		r.showText(r.value.Text)
	})
	r.secret.Alignment = widget.ButtonAlignLeading
	r.secret.Importance = widget.LowImportance

	r.slot = container.NewStack(r.value, r.secret)
	r.setValue(value)

	pick := iconButton(kit.IconLock, func() {
		e.u.openSecretPicker(e.owner, e.what, r.name.Text, r.setValue)
	})

	remove := widget.NewButtonWithIcon("", theme.ContentClearIcon(), func() {
		e.remove(r)
	})
	remove.Importance = widget.LowImportance

	tail := container.NewHBox(pick, remove)
	if e.plain {
		tail = container.NewHBox(remove)
	}

	r.obj = container.NewBorder(nil, nil, nil, tail, container.NewGridWithColumns(2, r.name, r.slot))

	e.vars = append(e.vars, r)
	e.rows.Add(r.obj)
}

func (e *varsEditor) remove(r *varRow) {
	for i, have := range e.vars {
		if have == r {
			e.vars = append(e.vars[:i], e.vars[i+1:]...)

			break
		}
	}

	e.rows.Remove(r.obj)
}

// setValue puts a value in the row, as the secret it names when it is one
// reference and as text otherwise.
func (r *varRow) setValue(value string) {
	r.value.SetText(value)

	if name, ok := desktop.RefName(value); ok {
		r.secret.SetText(name)
		r.secret.Show()
		r.value.Hide()

		return
	}

	r.showText(value)
}

func (r *varRow) showText(value string) {
	r.value.SetText(value)
	r.secret.Hide()
	r.value.Show()
}

// values is the rows as they stand, leaving out the ones with nothing in
// them.
func (e *varsEditor) values() []frontend.ConfigVar {
	var out []frontend.ConfigVar

	for _, r := range e.vars {
		if r.name.Text == "" && r.value.Text == "" {
			continue
		}

		out = append(out, frontend.ConfigVar{Name: r.name.Text, Value: r.value.Text})
	}

	return out
}

// openSecretPicker is the lock on a variable's row: the secrets whose name
// holds what is typed, starting at the owner's folder, a Vault reference,
// or a new secret, which is written into the row once it is saved. choose
// is handed the value to put in the row. Call it on the UI goroutine.
func (u *UI) openSecretPicker(owner, what, variable string, choose func(string)) {
	tools := u.host.Tools()

	query := widget.NewEntry()
	query.SetPlaceHolder("Find a secret")

	if owner != "" {
		query.SetText(owner + "/")
	}

	list := container.NewVBox(kit.Muted("Reading…"))

	var names []string

	s := u.openSheet("Pick a secret", func(s *sheet) []fyne.CanvasObject {
		vault := newTapRow(container.NewBorder(nil, nil, nil, kit.Muted("vault://mount/path.field"),
			kit.Bold("From Vault…")), func() {
			s.close()
			choose("{{vault://}}")
		})

		suggested := desktop.SuggestSecretName(owner, variable)
		fresh := newTapRow(kit.Bold("New secret “"+suggested+"”"), func() {
			s.close()
			u.openSecretSheet(secretSheetFor{name: suggested, variable: variable, what: what, then: choose})
		})

		return []fyne.CanvasObject{query, list, widget.NewSeparator(), vault, fresh}
	})

	draw := func() {
		rows := []fyne.CanvasObject{}

		for i, row := range desktop.SearchSecrets(names, query.Text) {
			if i == 20 {
				break
			}

			name := row.Name

			rows = append(rows, newTapRow(kit.Mono(name), func() {
				s.close()
				choose(desktop.Ref(name))
			}))
		}

		if len(rows) == 0 {
			rows = append(rows, note("No secret here holds that."))
		}

		list.Objects = rows
		// The sheet's column has to make room for what the list grew
		// by, or the rows under it are drawn over.
		s.body.Refresh()
	}

	query.OnChanged = func(string) { draw() }

	u.Go(func() {
		got, err := tools.SecretNames()

		u.do(func() {
			if s.closed {
				return
			}

			if err != nil {
				list.Objects = []fyne.CanvasObject{note(sentence(err.Error()))}
				s.body.Refresh()

				return
			}

			names = got
			draw()
		})
	})
}

// secretSheetFor is what the new-secret sheet is opened for.
type secretSheetFor struct {
	// name is the name to start from; replace fixes it, for a new value
	// of a secret that exists.
	name    string
	replace bool
	// variable and what say where the reference goes, when the sheet was
	// opened from a variable's row, and then is handed the reference once
	// the secret is stored.
	variable, what string
	then           func(string)
	// saved runs on the UI goroutine after the secret is stored.
	saved func()
}

// openSecretSheet is the new-secret dialog: a name, a value typed into a
// field that hides it, and the reference it will be. The value goes to the
// daemon and nowhere else, and is never drawn back. Call it on the UI
// goroutine.
func (u *UI) openSecretSheet(f secretSheetFor) {
	tools := u.host.Tools()

	title := "New secret"
	if f.replace {
		title = "Replace " + f.name
	}

	name, nameField := textField("Name", "folder/name", f.name)
	name.TextStyle.Monospace = true

	if f.replace {
		name.Disable()
	}

	value := widget.NewPasswordEntry()
	value.SetPlaceHolder("Value")

	ref := kit.Mono(desktop.Ref(f.name))
	ref.Truncation = fyne.TextTruncateEllipsis

	copyRef := widget.NewButtonWithIcon("Copy", kit.ThemedIcon(kit.IconCopy, theme.ColorNameForeground), func() {
		u.App.Clipboard().SetContent(desktop.Ref(name.Text))
	})
	copyRef.Importance = widget.LowImportance

	name.OnChanged = func(text string) {
		ref.SetText(desktop.Ref(text))
	}

	said := newSaid()

	s := u.openSheet(title, func(s *sheet) []fyne.CanvasObject {
		s.whenClosed(func() {
			value.SetText("")
		})

		parts := []fyne.CanvasObject{}

		if f.variable != "" && f.what != "" {
			parts = append(parts, note("For "+f.variable+" on "+f.what+"."))
		}

		return append(parts,
			nameField,
			field("Value", value),
			container.NewBorder(nil, nil, nil, copyRef, ref),
			said,
		)
	})

	save := widget.NewButton("Save", nil)
	save.Importance = widget.HighImportance
	save.OnTapped = func() {
		n, v := name.Text, value.Text

		if n == "" || v == "" {
			setSaid(said, "A secret needs a name and a value.")

			return
		}

		save.Disable()
		setSaid(said, "")

		u.Go(func() {
			err := tools.SetSecret(n, v)

			u.do(func() {
				if err != nil {
					save.Enable()
					setSaid(said, sentence(err.Error()))

					return
				}

				s.close()

				if f.then != nil {
					f.then(desktop.Ref(n))
				}

				if f.saved != nil {
					f.saved()
				}
			})

			if err == nil {
				u.toast("Secret saved.")
				u.refreshToolCounts()
			}
		})
	}

	s.primary = save
	s.dlg.SetButtons([]fyne.CanvasObject{widget.NewButton("Cancel", s.close), save})
}
