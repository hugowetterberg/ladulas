package tui

import (
	"errors"
	"slices"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/frontend"
)

// The Tools pages' editors (decision BQ): a published server, a published
// command, a profile of the resolver's, and the resolver itself, each as a
// form in the rule editor's manner — a row per field, list fields an
// element at a time, enter to type into a row, ctrl+s to save — over the
// same control calls the window's pages make. Like the window's, the
// editors are pages rather than prompts: the poll never repaints them, so
// nothing empties a field somebody is typing into.
//
// A variable is one row, typed as NAME=value, which is how an environment
// is written everywhere else at a terminal. A value that is one local://
// reference is drawn as the secret it names, with its mark; `s` on the row
// is the window's lock — pick a secret, start a Vault reference, or write a
// new secret, whose value goes through a field that draws dots.

// entryKind is what a form edits.
type entryKind int

const (
	entryServer entryKind = iota
	entryCommand
	entryProfile
	entryResolver
)

// routeResolver is the resolver's configuration as a page of its own. The
// window draws it as cards beside the secrets; a terminal has the room for
// one thing at a time, so it is a form reached from its row.
const routeResolver = "secrets-resolver"

// entryField names a place in an entry the form edits.
type entryField int

const (
	efNone entryField = iota
	efName
	efType
	efCommand
	efArgs
	efURL
	efEnv
	efHeaders
	efReadOnly
	efDescription
	efDirs
	efCwdDefault
	efTimeout
	efMaxOutput
	efEndpoints
	efVaultAddr
	efCache
	efAPITemplate
)

// entryRowKind is how a row of an entry form behaves under the keys.
type entryRowKind int

const (
	erHeading entryRowKind = iota
	erText
	erChoice
	// erList is a list field itself, which adds an element.
	erList
	// erItem is one element of a list of words.
	erItem
	// erVar is one variable of a list of them.
	erVar
)

// entryRow is one line of an entry form.
type entryRow struct {
	kind  entryRowKind
	field entryField
	entry int

	label       string
	text        string
	placeholder string
	options     []string
	help        string
}

func (r entryRow) focusable() bool {
	return r.kind != erHeading
}

// The words a choice row cycles through.
const (
	localKind  = "Local program"
	remoteKind = "Remote URL"
	choiceYes  = "yes"
	choiceNo   = "no"
)

// entryForm is one entry being edited, every field a string or a list so
// that a half-written entry is a state the form can hold.
type entryForm struct {
	kind entryKind
	// previous is the saved name, empty for an entry not saved yet.
	previous string

	name        string
	remote      bool
	command     string
	args        string
	url         string
	readOnly    bool
	description string
	dirs        []string
	cwdDefault  string
	timeout     string
	maxOutput   string
	vaultAddr   string
	cache       bool
	apiTemplate string

	env       []frontend.ConfigVar
	headers   []frontend.ConfigVar
	endpoints []frontend.ConfigVar

	rows   []entryRow
	cursor int
	input  *textinput.Model

	dirty  bool
	saving bool
	err    string
}

func serverForm(s frontend.MCPServer, found bool) *entryForm {
	f := &entryForm{
		kind:     entryServer,
		name:     s.Name,
		remote:   s.Remote(),
		command:  s.Command,
		args:     quoteArgsField(s.Args),
		url:      s.URL,
		readOnly: s.ReadOnly,
		env:      slices.Clone(s.Env),
		headers:  slices.Clone(s.Headers),
	}

	if found {
		f.previous = s.Name
	}

	f.build()

	return f
}

func commandForm(c frontend.PublishedCommand, found bool) *entryForm {
	f := &entryForm{
		kind:        entryCommand,
		name:        c.Name,
		description: c.Description,
		dirs:        slices.Clone(c.CwdAllow),
		cwdDefault:  c.CwdDefault,
		maxOutput:   desktop.FormatSize(c.MaxOutputBytes),
		env:         slices.Clone(c.Env),
	}

	if c.Timeout > 0 {
		f.timeout = desktop.ShortDuration(c.Timeout)
	}

	if found {
		f.previous = c.Name
	}

	f.build()

	return f
}

func profileForm(p frontend.SecretsProfile, found bool) *entryForm {
	f := &entryForm{
		kind:      entryProfile,
		name:      p.Name,
		env:       slices.Clone(p.Vars),
		endpoints: slices.Clone(p.Endpoints),
	}

	if found {
		f.previous = p.Name
	}

	f.build()

	return f
}

func resolverForm(cfg frontend.SecretsConfig) *entryForm {
	f := &entryForm{
		kind:        entryResolver,
		vaultAddr:   cfg.VaultAddr,
		cache:       cfg.Cache,
		apiTemplate: cfg.APITemplate,
	}

	f.build()

	return f
}

func quoteArgsField(args []string) string {
	if len(args) == 0 {
		return ""
	}

	return desktop.QuoteArgs(args)
}

func yesNo(b bool) string {
	if b {
		return choiceYes
	}

	return choiceNo
}

// build lays the form's values out as rows, and keeps the cursor on a row
// that still exists.
func (f *entryForm) build() {
	var rows []entryRow

	text := func(field entryField, label, value, placeholder, help string) {
		rows = append(rows, entryRow{kind: erText, field: field, label: label, text: value, placeholder: placeholder, help: help})
	}

	choice := func(field entryField, label, value string, options []string, help string) {
		rows = append(rows, entryRow{kind: erChoice, field: field, label: label, text: value, options: options, help: help})
	}

	switch f.kind {
	case entryServer:
		text(efName, "name", f.name, "grafana", "what agents start it by: ladulas mcp serve <name>. Renaming takes the old entry with it.")

		kind := localKind
		if f.remote {
			kind = remoteKind
		}

		choice(efType, "runs as", kind, []string{localKind, remoteKind},
			"a program this machine starts for each session, or a Streamable HTTP server it forwards to.")

		if f.remote {
			text(efURL, "url", f.url, "https://", "where the server answers.")
			rows = append(rows, f.varRows(efHeaders, "headers", f.headers,
				"a header sent with every request, NAME=value. A value may be {{local://name}} or {{vault://mount/path.field}}, resolved for an approved session alone.")...)
		} else {
			text(efCommand, "command", f.command, "npx", "the program, found on the PATH of the machine that runs it.")
			text(efArgs, "arguments", f.args, "", "the arguments, split as a shell would: quote one that holds a space.")
			rows = append(rows, f.varRows(efEnv, "environment", f.env,
				"a variable set for the server, NAME=value. A value may be {{local://name}} or {{vault://mount/path.field}}, resolved for an approved session alone.")...)
		}

		choice(efReadOnly, "read-only", yesNo(f.readOnly), []string{choiceNo, choiceYes},
			"every tool counts as read-only, approved while read-only auto-approval is on. Opening a session that hands over secrets never is.")

	case entryCommand:
		text(efName, "name", f.name, "gh", "what agents run: ladulas exec <name> …. Renaming takes the old entry with it.")
		text(efDescription, "description", f.description, "", "what it is for, as agents see it.")
		rows = append(rows, f.listRows(efDirs, "runs in", f.dirs,
			"where an agent may ask it to run: project:<name> for this machine's copy of a synced project, or a path, ~/ being the home of the machine that runs it.")...)
		text(efCwdDefault, "otherwise in", f.cwdDefault, "A scratch directory", "where it runs when the agent names nowhere.")
		text(efTimeout, "stops after", f.timeout, "2m", "how long a run may take, such as 90s or 5m.")
		text(efMaxOutput, "output kept", f.maxOutput, "256 KiB", "how much of each of stdout and stderr goes back, such as 1 MiB.")
		rows = append(rows, f.varRows(efEnv, "environment", f.env,
			"a variable set for each run, NAME=value. A value may be {{local://name}} or {{vault://mount/path.field}}; approving a run approves handing it over.")...)

	case entryProfile:
		text(efName, "name", f.name, "stage", "the profile's name in profiles.yaml.")
		rows = append(rows, f.varRows(efEnv, "variables", f.env,
			"a variable the profile sets, NAME=value. A secret goes in as its reference and is resolved only by a resolution that is itself decided.")...)
		rows = append(rows, f.varRows(efEndpoints, "api endpoints", f.endpoints,
			"an api:// name and the URL it stands for in this profile, NAME=url.")...)

	case entryResolver:
		text(efVaultAddr, "vault", f.vaultAddr, "https://vault.example", "the Vault address a vault:// reference is read from, unless a profile says otherwise.")
		choice(efCache, "keep reads", yesNo(f.cache), []string{choiceNo, choiceYes},
			"keep what is read from Vault until the store is locked, rather than reading it again each time.")
		text(efAPITemplate, "api://", f.apiTemplate, "https://{name}.api.example", "the URL an api://name reference becomes.")
	}

	f.rows = rows

	f.clamp()
}

func (f *entryForm) listRows(field entryField, label string, values []string, help string) []entryRow {
	rows := []entryRow{{kind: erList, field: field, entry: -1, label: label, text: listText(values), help: help + " Enter adds one."}}

	for i, v := range values {
		rows = append(rows, entryRow{kind: erItem, field: field, entry: i, label: "", text: v, help: help})
	}

	return rows
}

func (f *entryForm) varRows(field entryField, label string, vars []frontend.ConfigVar, help string) []entryRow {
	rows := []entryRow{{kind: erList, field: field, entry: -1, label: label, text: listText(varNames(vars)), help: help + " Enter adds one."}}

	for i, v := range vars {
		rows = append(rows, entryRow{kind: erVar, field: field, entry: i, label: v.Name, text: v.Value, help: help})
	}

	return rows
}

func varNames(vars []frontend.ConfigVar) []string {
	out := make([]string, 0, len(vars))
	for _, v := range vars {
		out = append(out, v.Name)
	}

	return out
}

func (f *entryForm) clamp() {
	if len(f.rows) == 0 {
		f.cursor = 0

		return
	}

	f.cursor = min(max(f.cursor, 0), len(f.rows)-1)

	for i := f.cursor; i < len(f.rows); i++ {
		if f.rows[i].focusable() {
			f.cursor = i

			return
		}
	}

	for i := f.cursor; i >= 0; i-- {
		if f.rows[i].focusable() {
			f.cursor = i

			return
		}
	}
}

func (f *entryForm) row() (entryRow, bool) {
	if f.cursor < 0 || f.cursor >= len(f.rows) {
		return entryRow{}, false
	}

	return f.rows[f.cursor], true
}

func (f *entryForm) move(delta int) {
	for i := f.cursor + delta; i >= 0 && i < len(f.rows); i += delta {
		if f.rows[i].focusable() {
			f.cursor = i

			return
		}
	}
}

func (f *entryForm) focusOn(field entryField, entry int) {
	for i, r := range f.rows {
		if r.focusable() && r.field == field && r.entry == entry {
			f.cursor = i

			return
		}
	}
}

// vars is the list of variables a field holds.
func (f *entryForm) vars(field entryField) *[]frontend.ConfigVar {
	switch field {
	case efEnv:
		return &f.env
	case efHeaders:
		return &f.headers
	case efEndpoints:
		return &f.endpoints
	default:
		return nil
	}
}

// setScalar writes one of the entry's scalar fields.
//
//nolint:cyclop // one case a field.
func (f *entryForm) setScalar(field entryField, value string) {
	switch field {
	case efName:
		f.name = value
	case efType:
		f.remote = value == remoteKind
	case efCommand:
		f.command = value
	case efArgs:
		f.args = value
	case efURL:
		f.url = value
	case efReadOnly:
		f.readOnly = value == choiceYes
	case efDescription:
		f.description = value
	case efCwdDefault:
		f.cwdDefault = value
	case efTimeout:
		f.timeout = value
	case efMaxOutput:
		f.maxOutput = value
	case efVaultAddr:
		f.vaultAddr = value
	case efCache:
		f.cache = value == choiceYes
	case efAPITemplate:
		f.apiTemplate = value
	case efNone, efEnv, efHeaders, efDirs, efEndpoints:
	}
}

// set writes a typed value back. A variable is typed as NAME=value; one
// without the = is refused rather than guessed at.
func (f *entryForm) set(r entryRow, value string) error {
	switch r.kind {
	case erItem:
		if r.field == efDirs && r.entry < len(f.dirs) {
			f.dirs[r.entry] = strings.TrimSpace(value)
		}
	case erVar:
		vars := f.vars(r.field)
		if vars == nil || r.entry >= len(*vars) {
			return nil
		}

		name, val, ok := strings.Cut(value, "=")
		name = strings.TrimSpace(name)

		if !ok || name == "" {
			return errors.New("write a variable as NAME=value")
		}

		(*vars)[r.entry] = frontend.ConfigVar{Name: name, Value: val}
	case erText, erChoice, erList, erHeading:
		f.setScalar(r.field, value)
	}

	f.dirty = true
	f.build()

	return nil
}

// setVarValue puts a value into one variable, keeping its name: what the
// secret picker does.
func (f *entryForm) setVarValue(field entryField, entry int, value string) {
	vars := f.vars(field)
	if vars == nil || entry < 0 || entry >= len(*vars) {
		return
	}

	(*vars)[entry].Value = value
	(*vars)[entry].Refs = nil
	f.dirty = true
	f.build()
	f.focusOn(field, entry)
}

func (f *entryForm) cycle(r entryRow, delta int) {
	if r.kind != erChoice || len(r.options) == 0 {
		return
	}

	at := max(slices.Index(r.options, r.text), 0)
	_ = f.set(r, r.options[(at+delta+len(r.options))%len(r.options)])
	f.focusOn(r.field, r.entry)
}

// add puts an empty element after the focused one, or at the end from the
// list's own row, and moves onto it.
func (f *entryForm) add(r entryRow) bool {
	at := 0

	switch r.kind {
	case erList:
		at = -1
	case erItem, erVar:
		at = r.entry + 1
	case erHeading, erText, erChoice:
		return false
	}

	if r.field == efDirs {
		if at < 0 {
			at = len(f.dirs)
		}

		f.dirs = slices.Insert(f.dirs, min(at, len(f.dirs)), "")
	} else {
		vars := f.vars(r.field)
		if vars == nil {
			return false
		}

		if at < 0 {
			at = len(*vars)
		}

		*vars = slices.Insert(*vars, min(at, len(*vars)), frontend.ConfigVar{})
	}

	f.dirty = true
	f.build()
	f.focusOn(r.field, at)

	return true
}

// addItem appends a word to a list and puts the cursor on it.
func (f *entryForm) addItem(field entryField, value string) {
	if field != efDirs {
		return
	}

	f.dirs = append(f.dirs, value)
	f.dirty = true
	f.build()
	f.focusOn(field, len(f.dirs)-1)
}

func (f *entryForm) remove(r entryRow) {
	switch r.kind {
	case erItem:
		if r.field == efDirs && r.entry < len(f.dirs) {
			f.dirs = slices.Delete(f.dirs, r.entry, r.entry+1)
		}
	case erVar:
		if vars := f.vars(r.field); vars != nil && r.entry < len(*vars) {
			*vars = slices.Delete(*vars, r.entry, r.entry+1)
		}
	case erHeading, erText, erChoice, erList:
		return
	}

	f.dirty = true
	f.build()
}

// varsOut is a list of variables as a save sends them: the empty rows a
// person added and never typed into are left out, and a row with a value
// but no name is refused.
func varsOut(label string, vars []frontend.ConfigVar) ([]frontend.ConfigVar, error) {
	out := make([]frontend.ConfigVar, 0, len(vars))

	for i, v := range vars {
		name := strings.TrimSpace(v.Name)

		switch {
		case name == "" && v.Value == "":
			continue
		case name == "":
			return nil, errors.New(label + " " + itoa(i+1) + " has no name")
		}

		out = append(out, frontend.ConfigVar{Name: name, Value: v.Value})
	}

	return out, nil
}

// server is the form as a server.
func (f *entryForm) server() (frontend.MCPServer, error) {
	s := frontend.MCPServer{Name: strings.TrimSpace(f.name), Type: "stdio", ReadOnly: f.readOnly}

	var err error

	if f.remote {
		s.Type = "http"
		s.URL = strings.TrimSpace(f.url)
		s.Headers, err = varsOut("header", f.headers)

		return s, err
	}

	s.Command = strings.TrimSpace(f.command)

	if s.Args, err = desktop.SplitArgs(f.args); err != nil {
		return s, err
	}

	s.Env, err = varsOut("variable", f.env)

	return s, err
}

// command is the form as a command.
func (f *entryForm) publishedCommand() (frontend.PublishedCommand, error) {
	c := frontend.PublishedCommand{
		Name:        strings.TrimSpace(f.name),
		Description: strings.TrimSpace(f.description),
		CwdDefault:  strings.TrimSpace(f.cwdDefault),
	}

	for _, dir := range f.dirs {
		dir = strings.TrimSpace(dir)
		if dir != "" && dir != "project:" && dir != "~/" {
			c.CwdAllow = append(c.CwdAllow, dir)
		}
	}

	var err error

	if c.Timeout, err = desktop.ParseTimeout(f.timeout); err != nil {
		return c, err
	}

	if c.MaxOutputBytes, err = desktop.ParseSize(f.maxOutput); err != nil {
		return c, err
	}

	c.Env, err = varsOut("variable", f.env)

	return c, err
}

// profile is the form as a profile.
func (f *entryForm) profile() (frontend.SecretsProfile, error) {
	p := frontend.SecretsProfile{Name: strings.TrimSpace(f.name)}

	if p.Name == "" {
		return p, errors.New("a profile needs a name")
	}

	var err error

	if p.Vars, err = varsOut("variable", f.env); err != nil {
		return p, err
	}

	p.Endpoints, err = varsOut("endpoint", f.endpoints)

	return p, err
}

// newInput is a field to type into: no prompt, and a steady cursor, since
// a blinking one is a timer repainting the screen for as long as the field
// is open (see startTyping in ruleedit.go).
func newInput(value string, width int) *textinput.Model {
	in := textinput.New()
	in.Prompt = ""

	styles := in.Styles()
	styles.Cursor.Blink = false
	in.SetStyles(styles)

	in.SetValue(value)
	in.CursorEnd()
	in.SetWidth(max(width, 8))
	in.Focus()

	return &in
}

// inputText is what a row is typed as: a variable as NAME=value.
func inputText(r entryRow) string {
	if r.kind == erVar {
		if r.label == "" && r.text == "" {
			return ""
		}

		return r.label + "=" + r.text
	}

	return r.text
}

// formKey is the key handling of an entry form.
func (m *model) entryKey(msg tea.KeyPressMsg, key string) tea.Cmd {
	f := m.screen.form

	if f.saving {
		return nil
	}

	if key == "ctrl+s" {
		if f.input != nil {
			if !m.acceptInput() {
				return nil
			}
		}

		return m.saveEntry()
	}

	if f.input != nil {
		switch key {
		case "esc":
			f.input = nil
		case "enter":
			m.acceptInput()
		default:
			updated, cmd := f.input.Update(msg)
			f.input = &updated

			return cmd
		}

		return nil
	}

	return m.entryRowKey(key)
}

// acceptInput writes the field being typed into back to its row.
func (m *model) acceptInput() bool {
	f := m.screen.form

	row, ok := f.row()
	if !ok {
		f.input = nil

		return true
	}

	if err := f.set(row, f.input.Value()); err != nil {
		f.err = sentenceOf(err.Error())

		return false
	}

	f.err = ""
	f.input = nil
	f.focusOn(row.field, row.entry)

	return true
}

// entryRowKey is the key handling while the keys move between rows.
//
//nolint:cyclop // a key table is a list of cases; splitting it hides the table.
func (m *model) entryRowKey(key string) tea.Cmd {
	f := m.screen.form

	row, ok := f.row()
	if !ok {
		return nil
	}

	switch key {
	case "esc":
		m.leaveEntry()
	case "up", "k", "shift+tab":
		f.move(-1)
	case "down", "j", "tab":
		f.move(1)
	case "left", "h":
		f.cycle(row, -1)
	case "right", "l":
		f.cycle(row, 1)
	case "enter":
		switch row.kind {
		case erChoice:
			f.cycle(row, 1)
		case erList:
			if f.add(row) {
				m.startEntryInput()
			}
		case erText, erItem, erVar:
			m.startEntryInput()
		case erHeading:
		}
	case "a":
		if f.add(row) {
			m.startEntryInput()
		}
	case "x":
		f.remove(row)
	case "s":
		return m.openSecretPicker(row)
	case "p":
		if row.field == efDirs {
			return m.openProjectPicker()
		}
	case "e":
		if f.kind == entryServer || f.kind == entryCommand {
			return m.openRulesFrom(modeTools)
		}
	case "D":
		m.askToRemoveEntry()
	}

	return nil
}

// startEntryInput opens a field over the focused row.
func (m *model) startEntryInput() {
	f := m.screen.form

	row, ok := f.row()
	if !ok || (row.kind != erText && row.kind != erItem && row.kind != erVar) {
		return
	}

	f.input = newInput(inputText(row), m.width-formLabelWidth-8)
}

// leaveEntry closes the form, asking first when it holds changes.
func (m *model) leaveEntry() {
	s := m.screen
	f := s.form

	if !f.dirty {
		m.closeEntry()

		return
	}

	m.ask("Leave without saving the changes?", func() tea.Cmd {
		m.closeEntry()

		return nil
	})
}

// closeEntry goes back to the list the entry was opened from.
func (m *model) closeEntry() {
	s := m.screen
	s.form = nil

	if up, ok := parentRoute(s.route); ok {
		s.goTo(up)
	}
}

// entrySavedMsg is what a save or a removal came to.
type entrySavedMsg struct {
	note string
	err  error
	// close leaves the form for its list.
	close bool
}

// saveEntry sends the form to the daemon. An entry that will not parse
// leaves the form open with the reason, since somebody is in the middle of
// writing it.
func (m *model) saveEntry() tea.Cmd {
	s := m.screen
	f := s.form
	tools := m.tools

	var call func() (string, error)

	switch f.kind {
	case entryServer:
		server, err := f.server()
		if err != nil {
			f.err = sentenceOf(err.Error())

			return nil
		}

		previous := f.previous
		call = func() (string, error) {
			_, err := tools.SaveMCPServer(previous, server)

			return "Saved " + server.Name + ".", err
		}

	case entryCommand:
		cmd, err := f.publishedCommand()
		if err != nil {
			f.err = sentenceOf(err.Error())

			return nil
		}

		previous := f.previous
		call = func() (string, error) {
			_, err := tools.SaveCommand(previous, cmd)

			return "Saved " + cmd.Name + ".", err
		}

	case entryProfile:
		p, err := f.profile()
		if err != nil {
			f.err = sentenceOf(err.Error())

			return nil
		}

		previous := f.previous
		call = func() (string, error) {
			_, err := tools.SaveSecretsProfile(previous, p)

			return "Saved the profile " + p.Name + ".", err
		}

	case entryResolver:
		addr, cache, template := strings.TrimSpace(f.vaultAddr), f.cache, strings.TrimSpace(f.apiTemplate)
		call = func() (string, error) {
			_, err := tools.SetSecretsConfig(addr, cache, template)

			return "Saved the resolver's configuration.", err
		}
	}

	f.saving = true
	f.err = ""

	return func() tea.Msg {
		note, err := call()

		return entrySavedMsg{note: note, err: err, close: true}
	}
}

// entrySaved is what the daemon said to a save or a removal.
func (m *model) entrySaved(msg entrySavedMsg) tea.Cmd {
	s := m.screen
	if s == nil {
		return nil
	}

	if f := s.form; f != nil {
		f.saving = false

		if msg.err != nil {
			f.err = sentenceOf(msg.err.Error())

			return nil
		}
	}

	if msg.err != nil {
		m.complain(sentenceOf(msg.err.Error()))

		return nil
	}

	if msg.close && s.form != nil {
		m.closeEntry()
	}

	return tea.Batch(m.readTools(msg.note), m.checkVault())
}

// askToRemoveEntry is D on an entry's page: stop publishing it, or remove
// the profile, once somebody has said yes.
func (m *model) askToRemoveEntry() {
	f := m.screen.form
	if f.previous == "" {
		return
	}

	name := f.previous
	tools := m.tools

	var (
		question string
		call     func() error
	)

	switch f.kind {
	case entryServer:
		question = "Remove " + name + "? Agents can no longer start it."
		call = func() error { _, err := tools.DeleteMCPServer(name); return err }
	case entryCommand:
		question = "Stop publishing " + name + "? Agents can no longer run it here."
		call = func() error { _, err := tools.DeleteCommand(name); return err }
	case entryProfile:
		question = "Remove the profile " + name + "?"
		call = func() error { _, err := tools.DeleteSecretsProfile(name); return err }
	case entryResolver:
		return
	}

	m.ask(question, func() tea.Cmd {
		f.saving = true

		return func() tea.Msg {
			err := call()

			return entrySavedMsg{note: "Removed " + name + ".", err: err, close: true}
		}
	})
}
