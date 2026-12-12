package tui

import (
	"slices"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/hugowetterberg/ladulas/internal/desktop"
)

// What the Tools pages change, besides a mark: the entries (toolform.go),
// the secrets themselves, and the one plain value worth moving. Every
// change is a control call the window makes too, and none of them is a
// decision (decision BQ): writing a reference hands nothing over.

// toolsConfirm is a yes/no question in front of an act that cannot be taken
// back, and what yes does.
type toolsConfirm struct {
	question string
	yes      func() tea.Cmd
}

// ask puts a question in front of an act.
func (m *model) ask(question string, yes func() tea.Cmd) {
	m.screen.confirm = &toolsConfirm{question: question, yes: yes}
}

// pickAct is what choosing an option of a picker does.
type pickAct int

const (
	pickSecret pickAct = iota
	pickNewSecret
	pickVault
	pickProject
	pickOtherProject
)

type pickOption struct {
	label string
	value string
	act   pickAct
	// fixed options are offered whatever has been typed.
	fixed bool
}

// toolsPicker is a list to choose one thing from, narrowed by typing: the
// secret a variable names, or the project a command may run in. Like the
// file list over a card, it is a screen of its own rather than a cursor in
// the form, and esc is the only way out because every printable key
// narrows it.
type toolsPicker struct {
	title   string
	note    string
	options []pickOption
	filter  []rune
	at      int
	scroll  int
	loading bool

	// field and entry are the form row it fills.
	field entryField
	entry int
}

func (p *toolsPicker) shown() []pickOption {
	needle := strings.ToLower(string(p.filter))

	var out []pickOption

	for _, o := range p.options {
		if o.fixed || needle == "" || strings.Contains(strings.ToLower(o.label), needle) {
			out = append(out, o)
		}
	}

	return out
}

// secretPrompt is a secret being written: its name, then its value, which
// is drawn as dots and held as runes that are zeroed when it is sent — the
// passphrase field's care, for the same reason.
type secretPrompt struct {
	name *textinput.Model
	// fixed is the name when it is not to be typed: a value replaced.
	fixed string
	value []rune
	// step is 0 while the name is typed, 1 for the value.
	step    int
	sending bool
	err     string

	// forVar says the new secret's reference goes into a form row.
	forVar bool
	field  entryField
	entry  int
}

func (p *secretPrompt) secretName() string {
	if p.name == nil {
		return p.fixed
	}

	return strings.TrimSpace(p.name.Value())
}

func (p *secretPrompt) clear() {
	for i := range p.value {
		p.value[i] = 0
	}

	p.value = p.value[:0]
}

// The messages the editing calls come back as.
type (
	secretWrittenMsg struct {
		name   string
		err    error
		forVar bool
		field  entryField
		entry  int
	}
	projectsMsg struct {
		names []string
		err   error
	}
)

// toolsEditKey takes the keys while something on the Tools pages is open
// over the page: a question, a secret being written, a picker, or a form.
// It reports false when none of them is.
func (m *model) toolsEditKey(msg tea.KeyPressMsg, key string) (tea.Cmd, bool) {
	s := m.screen

	switch {
	case s.confirm != nil:
		c := s.confirm
		s.confirm = nil

		if key == "y" {
			return c.yes(), true
		}

		return nil, true
	case s.prompt != nil:
		return m.promptKey(msg, key), true
	case s.picker != nil:
		return m.pickerKey(msg, key), true
	case s.form != nil:
		return m.entryKey(msg, key), true
	}

	return nil, false
}

// pageActionKey is a key that changes something from a page's rows.
//
//nolint:cyclop // a key table is a list of cases; splitting it hides the table.
func (m *model) pageActionKey(key string) (tea.Cmd, bool) {
	s := m.screen
	row, selected := m.selectedToolsRow()

	switch key {
	case "n":
		switch s.route.Name {
		case desktop.RouteMCP:
			m.openEntry(desktop.Route{Name: desktop.RouteMCP, ID: desktop.NewEntry})
		case desktop.RouteCommands:
			m.openEntry(desktop.Route{Name: desktop.RouteCommands, ID: desktop.NewEntry})
		case desktop.RouteSecrets:
			m.newSecret()
		default:
			return nil, false
		}

		return nil, true

	case "v":
		if selected && row.kind == rowSecret {
			s.prompt = &secretPrompt{fixed: row.name, step: 1}

			return nil, true
		}

	case "D":
		if selected {
			m.askToRemoveRow(row)

			return nil, true
		}

	case "m":
		if selected && row.kind == rowServer && row.server.PlainAuthorization {
			return m.moveHeader(row), true
		}

	case "e":
		return m.openRulesFrom(modeTools), true
	}

	return nil, false
}

// openEntry is a server's, a command's or a profile's page, or the
// resolver's, as a form over what was last read.
func (m *model) openEntry(route desktop.Route) {
	s := m.screen
	d := s.reading

	s.goTo(route)
	s.form = nil

	switch route.Name {
	case desktop.RouteMCP:
		for _, server := range d.Config.Servers {
			if server.Name == route.ID {
				s.form = serverForm(server, true)
			}
		}

		if s.form == nil {
			s.goTo(desktop.Route{Name: desktop.RouteMCP, ID: desktop.NewEntry})
			s.form = serverForm(defaultServer(), false)
		}

	case desktop.RouteCommands:
		for _, c := range d.Config.Commands {
			if c.Name == route.ID {
				s.form = commandForm(c, true)
			}
		}

		if s.form == nil {
			s.goTo(desktop.Route{Name: desktop.RouteCommands, ID: desktop.NewEntry})
			s.form = commandForm(defaultCommand(), false)
		}

	case desktop.RouteProfile:
		for _, p := range s.secrets.Profiles {
			if p.Name == route.ID {
				s.form = profileForm(p, true)
			}
		}

		if s.form == nil {
			s.goTo(desktop.Route{Name: desktop.RouteProfile, ID: desktop.NewEntry})
			s.form = profileForm(defaultProfile(), false)
		}

	case routeResolver:
		s.form = resolverForm(s.secrets)
	}
}

// newSecret is n on the Secrets page: a name, starting in the folder on
// screen, and a value.
func (m *model) newSecret() {
	s := m.screen

	name := ""
	if s.route.Name == desktop.RouteSecrets && s.route.ID != "" && len(s.search) == 0 {
		name = s.route.ID + "/"
	}

	s.prompt = &secretPrompt{name: newInput(name, m.width-20)}
}

// askToRemoveRow is D on a row: unpublish a server or a command, delete a
// secret, remove a profile.
func (m *model) askToRemoveRow(row toolsRow) {
	tools := m.tools
	name := row.name

	var (
		question string
		call     func() error
	)

	switch row.kind {
	case rowServer:
		question = "Remove " + name + "? Agents can no longer start it."
		call = func() error { _, err := tools.DeleteMCPServer(name); return err }
	case rowCommand:
		question = "Stop publishing " + name + "? Agents can no longer run it here."
		call = func() error { _, err := tools.DeleteCommand(name); return err }
	case rowSecret:
		question = "Delete " + name + "? Anything that references it stops resolving."
		call = func() error { return tools.DeleteSecret(name) }
	case rowProfile:
		question = "Remove the profile " + name + "?"
		call = func() error { _, err := tools.DeleteSecretsProfile(name); return err }
	case rowFolder, rowVaultLink, rowVaultAddr, rowVaultFolder, rowVaultPath, rowResolver, rowAddProfile:
		return
	}

	note := "Removed " + name + "."
	if row.kind == rowSecret {
		note = "Deleted " + name + "."
	}

	m.ask(question, func() tea.Cmd {
		return func() tea.Msg {
			return entrySavedMsg{note: note, err: call()}
		}
	})
}

// moveHeader is m on a server whose Authorization header is written in the
// file: the daemon stores it as a secret and writes the reference in its
// place, so the value never crosses the socket (decision BQ).
func (m *model) moveHeader(row toolsRow) tea.Cmd {
	header := "Authorization"

	for _, h := range row.server.Headers {
		if strings.EqualFold(h.Name, "Authorization") {
			header = h.Name
		}
	}

	server := row.name
	secret := desktop.SuggestSecretName(server, "authorization")
	tools := m.tools

	return func() tea.Msg {
		_, err := tools.MoveHeaderToSecret(server, header, secret)

		return entrySavedMsg{note: "Moved " + server + "'s " + header + " header to " + secret + ".", err: err}
	}
}

// openSecretPicker is s on a variable: the window's lock. It offers to
// write a new secret, to start a Vault reference, or any secret the store
// holds, narrowed by typing.
func (m *model) openSecretPicker(row entryRow) tea.Cmd {
	s := m.screen

	if row.kind != erVar {
		m.say("s picks a secret for a variable; move onto one first.")

		return nil
	}

	p := &toolsPicker{
		title: "A secret for " + row.label,
		note:  "Its reference goes into the variable; the value is resolved only for an approved run or session.",
		field: row.field,
		entry: row.entry,
		options: []pickOption{
			{label: "Write a new secret…", act: pickNewSecret, fixed: true},
			{label: "Start a Vault reference", act: pickVault, fixed: true},
		},
	}

	for _, name := range s.reading.Names {
		p.options = append(p.options, pickOption{label: name, value: name, act: pickSecret})
	}

	s.picker = p

	return nil
}

// openProjectPicker is p on where a command may run: the projects this
// machine syncs, asked of ladulas-sync, each as the project:<name> entry the
// broker resolves to wherever this machine keeps it (decision BK).
func (m *model) openProjectPicker() tea.Cmd {
	s := m.screen

	s.picker = &toolsPicker{
		title:   "Add a project",
		note:    "A project runs the command in this machine's copy of it, wherever that is.",
		field:   efDirs,
		loading: true,
		options: []pickOption{{label: "Another project, by name", act: pickOtherProject, fixed: true}},
	}

	list := m.projects
	if list == nil {
		s.picker.loading = false
		s.picker.note = "This terminal does not reach ladulas-sync, so it cannot list the projects."

		return nil
	}

	return func() tea.Msg {
		names, err := list()

		return projectsMsg{names: names, err: err}
	}
}

func (m *model) projectsListed(msg projectsMsg) {
	s := m.screen
	if s == nil || s.picker == nil || s.form == nil {
		return
	}

	p := s.picker
	p.loading = false

	if msg.err != nil {
		p.note = sentenceOf(msg.err.Error())

		return
	}

	var listed []pickOption

	for _, name := range desktop.ProjectNames(msg.names) {
		entry := desktop.ProjectEntry(name)
		if slices.Contains(s.form.dirs, entry) {
			continue
		}

		listed = append(listed, pickOption{label: entry, value: entry, act: pickProject})
	}

	if len(listed) == 0 {
		p.note = "No other project is synced here."
	}

	p.options = append(listed, p.options...)
}

// pickerKey drives a picker.
func (m *model) pickerKey(msg tea.KeyPressMsg, key string) tea.Cmd {
	p := m.screen.picker
	shown := p.shown()

	switch key {
	case "esc":
		m.screen.picker = nil

		return nil
	case "enter":
		if p.at < len(shown) {
			return m.choose(shown[p.at])
		}

		return nil
	case "up":
		p.at--
	case "down", "tab":
		p.at++
	case "backspace":
		if len(p.filter) > 0 {
			p.filter = p.filter[:len(p.filter)-1]
			p.at = 0
		}
	case "ctrl+u":
		p.filter = p.filter[:0]
		p.at = 0
	default:
		if msg.Text != "" {
			p.filter = append(p.filter, []rune(msg.Text)...)
			p.at = 0
		}
	}

	p.at = min(max(p.at, 0), max(len(p.shown())-1, 0))

	return nil
}

// choose is what a picked option does to the form under the picker.
func (m *model) choose(o pickOption) tea.Cmd {
	s := m.screen
	p := s.picker
	f := s.form
	s.picker = nil

	if f == nil {
		return nil
	}

	switch o.act {
	case pickSecret:
		f.setVarValue(p.field, p.entry, desktop.Ref(o.value))
	case pickVault:
		f.setVarValue(p.field, p.entry, "{{vault://}}")
		m.startEntryInput()

		if f.input != nil {
			f.input.SetCursor(len(f.input.Value()) - len("}}"))
		}
	case pickNewSecret:
		variable := ""
		if vars := f.vars(p.field); vars != nil && p.entry < len(*vars) {
			variable = (*vars)[p.entry].Name
		}

		s.prompt = &secretPrompt{
			name:   newInput(desktop.SuggestSecretName(f.name, variable), m.width-20),
			forVar: true, field: p.field, entry: p.entry,
		}
	case pickProject:
		f.addItem(efDirs, o.value)
	case pickOtherProject:
		f.addItem(efDirs, "project:")
		m.startEntryInput()
	}

	return nil
}

// promptKey drives the secret being written: the name, then the value.
//
//nolint:cyclop // a key table is a list of cases; splitting it hides the table.
func (m *model) promptKey(msg tea.KeyPressMsg, key string) tea.Cmd {
	s := m.screen
	p := s.prompt

	if p.sending {
		return nil
	}

	if key == "esc" {
		p.clear()
		s.prompt = nil

		return nil
	}

	if p.step == 0 {
		if key != "enter" {
			updated, cmd := p.name.Update(msg)
			p.name = &updated

			return cmd
		}

		name := p.secretName()

		switch {
		case name == "" || strings.HasSuffix(name, "/"):
			p.err = "A secret needs a name, which may be a path: tt/grafana/token."
		case slices.Contains(s.reading.Names, name):
			p.err = name + " is stored already; v on its row replaces its value."
		default:
			p.err = ""
			p.step = 1
		}

		return nil
	}

	switch key {
	case "enter":
		if len(p.value) == 0 {
			p.err = "An empty secret is not stored."

			return nil
		}

		return m.storeSecret()
	case "backspace":
		if len(p.value) > 0 {
			p.value[len(p.value)-1] = 0
			p.value = p.value[:len(p.value)-1]
		}
	case "ctrl+u":
		p.clear()
	default:
		p.value = append(p.value, []rune(msg.Text)...)
	}

	return nil
}

// storeSecret sends the value and clears it here. SetSecret takes a string,
// so one immutable copy goes to the call and is the garbage collector's to
// reclaim; the runes the field held are zeroed at once.
func (m *model) storeSecret() tea.Cmd {
	p := m.screen.prompt
	name := p.secretName()
	value := string(p.value)

	p.clear()
	p.sending = true

	tools := m.tools
	forVar, field, entry := p.forVar, p.field, p.entry

	return func() tea.Msg {
		err := tools.SetSecret(name, value)

		return secretWrittenMsg{name: name, err: err, forVar: forVar, field: field, entry: entry}
	}
}

// secretWritten is what the daemon said to a secret being stored.
func (m *model) secretWritten(msg secretWrittenMsg) tea.Cmd {
	s := m.screen
	if s == nil {
		return nil
	}

	if p := s.prompt; p != nil {
		p.sending = false

		if msg.err != nil {
			p.err = sentenceOf(msg.err.Error())

			return nil
		}

		s.prompt = nil
	}

	if msg.err != nil {
		m.complain(sentenceOf(msg.err.Error()))

		return nil
	}

	if msg.forVar && s.form != nil {
		s.form.setVarValue(msg.field, msg.entry, desktop.Ref(msg.name))
	}

	return m.readTools("Stored " + msg.name + ".")
}

// toolsPaste is a paste on the Tools pages, into whichever field is open.
func (m *model) toolsPaste(text string) tea.Cmd {
	s := m.screen

	switch {
	case s.prompt != nil && s.prompt.step == 0:
		updated, cmd := s.prompt.name.Update(tea.PasteMsg{Content: text})
		s.prompt.name = &updated

		return cmd
	case s.prompt != nil:
		s.prompt.value = append(s.prompt.value, []rune(text)...)
	case s.picker != nil:
		s.picker.filter = append(s.picker.filter, []rune(text)...)
		s.picker.at = 0
	case s.form != nil && s.form.input != nil:
		updated, cmd := s.form.input.Update(tea.PasteMsg{Content: text})
		s.form.input = &updated

		return cmd
	case s.typing:
		s.search = append(s.search, []rune(text)...)
	}

	return nil
}
