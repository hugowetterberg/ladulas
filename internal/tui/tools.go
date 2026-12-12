package tui

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/frontend"
)

// The Tools pages (decision BQ), in a terminal: what this machine publishes
// to agents — its MCP servers and commands — and the secrets their
// configuration names, with the strict marks of decision BP.
//
// Everything that decides anything is the daemon's, as on the card: the
// reading is desktop.ReadTools, the one the window takes; the folders, the
// marks a row stands under, the status of a server and the last hand-out of
// a secret are internal/desktop's words, computed from it; and a mark is
// set or lifted by the same control call the window makes. What is here is
// the drawing and the keys.
//
// The routes are the window's too (desktop.Route): a page is its name, a
// Secrets folder is its ID, a Vault folder is an address and a folder. The
// window slides a folder in over its parent; this draws it in place and
// keeps where the cursor was, so that coming back out lands on the folder
// that was opened.

// The Tools pages' tabs, in the order the window's sidebar lists them.
var toolsTabs = []string{desktop.RouteMCP, desktop.RouteCommands, desktop.RouteSecrets}

// The messages the Tools pages' calls come back as.
type (
	// toolsReadMsg is a reading, and the resolver's configuration with it.
	toolsReadMsg struct {
		reading    desktop.ToolsReading
		secrets    frontend.SecretsConfig
		secretsErr error
		note       string
	}
	// vaultHealthMsg is whether the configured Vault answers. It is asked
	// apart from the reading because it can take three seconds.
	vaultHealthMsg struct {
		health frontend.VaultHealth
		err    error
	}
	// strictMsg is what came of marking a row strict or of asking for a
	// mark to be lifted.
	strictMsg struct {
		key    string
		label  string
		strict bool
		lifted bool
		err    error
	}
)

// toolsScreen is the Tools pages while they are open, and what they last
// read. It outlives closing them, so that `t` comes back to the folder
// somebody was in.
type toolsScreen struct {
	route desktop.Route

	reading desktop.ToolsReading
	read    bool
	loading bool

	secrets    frontend.SecretsConfig
	secretsErr error
	health     *frontend.VaultHealth

	// cursors is where the cursor was on each route.
	cursors map[desktop.Route]int
	scroll  int
	// strictW is the width of the Strict column on the page being drawn.
	strictW int

	// search narrows the Secrets page to the secrets whose names hold it,
	// at every depth. typing is whether the keys go into it.
	search []rune
	typing bool

	// lifting is the marks whose lift this terminal has asked for and not
	// heard the answer to, by strictKey.
	lifting map[string]bool
	// jumped says a lift asked from here put its own card on screen, so
	// that the answer can bring the pages back.
	jumped bool

	// form is the entry being edited on an entry's page (toolform.go);
	// picker, prompt and confirm are what is open over the page.
	form    *entryForm
	picker  *toolsPicker
	prompt  *secretPrompt
	confirm *toolsConfirm
}

func newToolsScreen() *toolsScreen {
	return &toolsScreen{
		route:   desktop.Route{Name: desktop.RouteMCP},
		cursors: map[desktop.Route]int{},
		lifting: map[string]bool{},
	}
}

// toolsRowKind is what a row of a Tools page is, which is what the keys do
// to it.
type toolsRowKind int

const (
	rowServer toolsRowKind = iota
	rowCommand
	rowFolder
	rowSecret
	rowVaultLink
	rowVaultAddr
	rowVaultFolder
	rowVaultPath
	rowResolver
	rowProfile
	rowAddProfile
)

// toolsRow is one row of a Tools page.
type toolsRow struct {
	kind toolsRowKind
	// name is a server's or command's name, a secret's full name, a
	// folder's path from the top, a Vault path or folder (without its
	// slash), a profile's name, or an address.
	name string
	leaf string
	addr string
	// section is the heading drawn above the first row of a group.
	section string

	server  frontend.MCPServer
	command frontend.PublishedCommand
	folder  desktop.SecretFolder
	profile frontend.SecretsProfile
}

// openTools is `t`: the Tools pages, read afresh, at the route they were
// left on.
func (m *model) openTools() tea.Cmd {
	if m.tools == nil {
		m.complain("This terminal has no way to reach what this machine publishes.")

		return nil
	}

	if m.screen == nil {
		m.screen = newToolsScreen()
	}

	m.mode = modeTools
	m.screen.jumped = false

	return tea.Batch(m.readTools(""), m.checkVault())
}

// closeTools hands the screen back to the card, keeping where the pages
// were.
func (m *model) closeTools() {
	m.mode = modeCard
	m.screen.typing = false
}

// The entries a new one starts from.
func defaultServer() frontend.MCPServer { return frontend.MCPServer{Type: "stdio"} }

func defaultCommand() frontend.PublishedCommand { return frontend.PublishedCommand{} }

func defaultProfile() frontend.SecretsProfile { return frontend.SecretsProfile{} }

// readTools takes a reading in the background; note is said once it is in.
func (m *model) readTools(note string) tea.Cmd {
	s := m.screen
	s.loading = true

	tools := m.tools

	var rules desktop.RuleLister
	if m.rules != nil {
		rules = m.rules
	}

	return func() tea.Msg {
		msg := toolsReadMsg{reading: desktop.ReadTools(tools, rules), note: note}
		msg.secrets, msg.secretsErr = tools.SecretsConfig()

		return msg
	}
}

// checkVault asks whether the configured Vault answers.
func (m *model) checkVault() tea.Cmd {
	tools := m.tools

	return func() tea.Msg {
		h, err := tools.VaultHealth()

		return vaultHealthMsg{health: h, err: err}
	}
}

func (m *model) toolsRead(msg toolsReadMsg) {
	s := m.screen
	if s == nil {
		return
	}

	s.reading = msg.reading
	s.secrets = msg.secrets
	s.secretsErr = msg.secretsErr
	s.read = true
	s.loading = false

	if msg.note != "" {
		m.say(msg.note)
	}

	s.clampCursor(len(m.toolsRows()))
}

func (m *model) vaultChecked(msg vaultHealthMsg) {
	if m.screen == nil {
		return
	}

	if msg.err != nil {
		m.screen.health = nil

		return
	}

	h := msg.health
	m.screen.health = &h
}

// cursor is the cursor on the route on screen.
func (s *toolsScreen) cursor() int {
	return s.cursors[s.route]
}

func (s *toolsScreen) setCursor(at int) {
	s.cursors[s.route] = at
}

func (s *toolsScreen) clampCursor(rows int) {
	s.setCursor(min(max(s.cursor(), 0), max(rows-1, 0)))
}

// tab is which of the three pages the route belongs to.
func (s *toolsScreen) tab() string {
	switch s.route.Name {
	case desktop.RouteVault, desktop.RouteProfile, routeResolver:
		return desktop.RouteSecrets
	default:
		return s.route.Name
	}
}

// go puts a route on screen.
func (s *toolsScreen) goTo(route desktop.Route) {
	s.route = route
	s.scroll = 0
	s.typing = false

	if route.Name != desktop.RouteSecrets {
		s.search = s.search[:0]
	}
}

// toolsRows is the page on screen as rows the cursor stops on.
func (m *model) toolsRows() []toolsRow {
	s := m.screen
	d := s.reading

	switch s.route.Name {
	case desktop.RouteMCP:
		rows := make([]toolsRow, 0, len(d.Config.Servers))
		for _, server := range d.Config.Servers {
			rows = append(rows, toolsRow{kind: rowServer, name: server.Name, server: server})
		}

		return rows

	case desktop.RouteCommands:
		rows := make([]toolsRow, 0, len(d.Config.Commands))
		for _, c := range d.Config.Commands {
			rows = append(rows, toolsRow{kind: rowCommand, name: c.Name, command: c})
		}

		return rows

	case desktop.RouteSecrets:
		return m.secretRows()

	case desktop.RouteVault:
		return m.vaultRows()
	}

	return nil
}

// secretRows is one folder of secrets, or what the search found, and at the
// top the resolver's configuration under them.
func (m *model) secretRows() []toolsRow {
	s := m.screen
	d := s.reading

	var rows []toolsRow

	if len(s.search) > 0 {
		for _, r := range desktop.SearchSecrets(d.Names, string(s.search)) {
			rows = append(rows, toolsRow{kind: rowSecret, name: r.Name, leaf: r.Leaf})
		}

		return rows
	}

	folders, secrets := desktop.SecretsIn(d.Names, s.route.ID)

	for _, f := range folders {
		rows = append(rows, toolsRow{kind: rowFolder, name: f.Path, leaf: f.Name, folder: f})
	}

	for _, r := range secrets {
		rows = append(rows, toolsRow{kind: rowSecret, name: r.Name, leaf: r.Leaf})
	}

	rows = append(rows, toolsRow{kind: rowVaultLink, leaf: desktop.VaultTitle})

	if s.route.ID != "" {
		return rows
	}

	rows = append(rows, toolsRow{kind: rowResolver, leaf: "Vault", section: "Resolver"})

	for _, p := range s.secrets.Profiles {
		rows = append(rows, toolsRow{kind: rowProfile, name: p.Name, leaf: p.Name, profile: p, section: "Profiles"})
	}

	rows = append(rows, toolsRow{kind: rowAddProfile, leaf: "Add a profile", section: "Profiles"})

	return rows
}

// vaultRows is the Vault view: the addresses, or one folder at one.
func (m *model) vaultRows() []toolsRow {
	d := m.screen.reading

	addr, folder := desktop.ParseVaultRouteID(m.screen.route.ID)

	var rows []toolsRow

	if addr == "" {
		for _, a := range desktop.VaultAddresses(d.Seen, d.Strict) {
			rows = append(rows, toolsRow{kind: rowVaultAddr, name: a.Addr, leaf: a.Addr, addr: a.Addr})
		}

		return rows
	}

	folders, paths := desktop.VaultIn(d.Seen, d.Strict, addr, folder)

	for _, f := range folders {
		rows = append(rows, toolsRow{kind: rowVaultFolder, name: f.Path, leaf: f.Name, addr: addr, folder: f})
	}

	for _, p := range paths {
		rows = append(rows, toolsRow{kind: rowVaultPath, name: p.Name, leaf: p.Leaf, addr: addr})
	}

	return rows
}

// selectedToolsRow is the row under the cursor.
func (m *model) selectedToolsRow() (toolsRow, bool) {
	rows := m.toolsRows()
	at := m.screen.cursor()

	if at < 0 || at >= len(rows) {
		return toolsRow{}, false
	}

	return rows[at], true
}

// toolsKey is the key handling of the Tools pages.
//
//nolint:cyclop // a key table is a list of cases; splitting it hides the table.
func (m *model) toolsKey(msg tea.KeyPressMsg, key string) (tea.Model, tea.Cmd) {
	s := m.screen

	if cmd, ok := m.toolsEditKey(msg, key); ok {
		return m, cmd
	}

	if s.typing {
		return m, m.searchKey(msg, key)
	}

	if cmd, ok := m.pageActionKey(key); ok {
		return m, cmd
	}

	rows := m.toolsRows()

	switch key {
	case "t", "q":
		m.closeTools()
	case "esc", "left", "h", "backspace":
		m.toolsBack(key)
	case "tab":
		m.stepTab(1)
	case "shift+tab":
		m.stepTab(-1)
	case "up", "k":
		s.setCursor(s.cursor() - 1)
	case "down", "j":
		s.setCursor(s.cursor() + 1)
	case "pgup", "b":
		s.setCursor(s.cursor() - m.bodyHeight()/2)
	case "pgdown", " ":
		s.setCursor(s.cursor() + m.bodyHeight()/2)
	case "home", "g":
		s.setCursor(0)
	case "end", "G":
		s.setCursor(len(rows) - 1)
	case "enter", "right", "l":
		return m, m.openToolsRow()
	case "s":
		return m, m.toggleStrict()
	case "/":
		if s.route.Name == desktop.RouteSecrets {
			s.typing = true
			s.setCursor(0)
		}
	case "r":
		if !s.loading {
			return m, tea.Batch(m.readTools(""), m.checkVault())
		}
	case "?":
		m.openHelp()
	}

	s.clampCursor(len(m.toolsRows()))

	return m, nil
}

// searchKey is the Secrets page's search field: every printable key
// narrows, and enter or esc leaves the field — enter keeping what it found
// to move through, esc throwing it away.
func (m *model) searchKey(msg tea.KeyPressMsg, key string) tea.Cmd {
	s := m.screen

	switch key {
	case "esc":
		s.typing = false
		s.search = s.search[:0]
	case "enter", "down", "up":
		s.typing = false
	case "backspace":
		if len(s.search) > 0 {
			s.search = s.search[:len(s.search)-1]
		}
	case "ctrl+u":
		s.search = s.search[:0]
	default:
		if msg.Text != "" {
			s.search = append(s.search, []rune(msg.Text)...)
		}
	}

	s.setCursor(0)

	return nil
}

// toolsBack is a level up: out of a search, out of a folder, out of the
// Vault view, and at the top of a page out of the Tools pages. backspace
// and the arrow only go up, so that holding one down does not close the
// pages.
func (m *model) toolsBack(key string) {
	s := m.screen

	if len(s.search) > 0 {
		s.search = s.search[:0]
		s.setCursor(0)

		return
	}

	if up, ok := parentRoute(s.route); ok {
		s.goTo(up)

		return
	}

	if key == "esc" {
		m.closeTools()
	}
}

// parentRoute is the route a level above, and whether there is one.
func parentRoute(r desktop.Route) (desktop.Route, bool) {
	switch r.Name {
	case desktop.RouteSecrets:
		if r.ID == "" {
			return desktop.Route{}, false
		}

		return desktop.Route{Name: desktop.RouteSecrets, ID: desktop.SecretFolderOf(r.ID)}, true

	case desktop.RouteVault:
		addr, folder := desktop.ParseVaultRouteID(r.ID)

		switch {
		case addr == "":
			return desktop.Route{Name: desktop.RouteSecrets}, true
		case folder == "":
			return desktop.Route{Name: desktop.RouteVault}, true
		default:
			return desktop.Route{Name: desktop.RouteVault, ID: desktop.VaultRouteID(addr, desktop.SecretFolderOf(folder))}, true
		}

	case routeResolver:
		return desktop.Route{Name: desktop.RouteSecrets}, true

	case desktop.RouteMCP, desktop.RouteCommands, desktop.RouteProfile:
		if r.ID == "" {
			return desktop.Route{}, false
		}

		name := r.Name
		if name == desktop.RouteProfile {
			name = desktop.RouteSecrets
		}

		return desktop.Route{Name: name}, true
	}

	return desktop.Route{}, false
}

// stepTab moves to the next or the previous page, at its top.
func (m *model) stepTab(by int) {
	s := m.screen
	at := max(slices.Index(toolsTabs, s.tab()), 0)
	next := toolsTabs[(at+by+len(toolsTabs))%len(toolsTabs)]

	s.goTo(desktop.Route{Name: next})
}

// openToolsRow is enter on a row: into a folder, an address, the Vault view.
func (m *model) openToolsRow() tea.Cmd {
	s := m.screen

	row, ok := m.selectedToolsRow()
	if !ok {
		return nil
	}

	switch row.kind {
	case rowFolder:
		s.goTo(desktop.Route{Name: desktop.RouteSecrets, ID: row.name})
	case rowVaultLink:
		s.goTo(desktop.Route{Name: desktop.RouteVault})
	case rowVaultAddr:
		s.goTo(desktop.Route{Name: desktop.RouteVault, ID: desktop.VaultRouteID(row.addr, "")})
	case rowVaultFolder:
		s.goTo(desktop.Route{Name: desktop.RouteVault, ID: desktop.VaultRouteID(row.addr, row.name)})
	case rowServer:
		m.openEntry(desktop.Route{Name: desktop.RouteMCP, ID: row.name})
	case rowCommand:
		m.openEntry(desktop.Route{Name: desktop.RouteCommands, ID: row.name})
	case rowProfile:
		m.openEntry(desktop.Route{Name: desktop.RouteProfile, ID: row.name})
	case rowAddProfile:
		m.openEntry(desktop.Route{Name: desktop.RouteProfile, ID: desktop.NewEntry})
	case rowResolver:
		m.openEntry(desktop.Route{Name: routeResolver})
	case rowSecret, rowVaultPath:
	}

	return nil
}

// rowStrict is how a row stands under the strict marks, and whether it is a
// row that can carry one.
func (m *model) rowStrict(row toolsRow) (desktop.StrictState, bool) {
	marks := m.screen.reading.Strict

	switch row.kind {
	case rowFolder:
		return desktop.FolderStrict(marks, row.name), true
	case rowSecret:
		return desktop.SecretStrict(marks, row.name), true
	case rowVaultFolder:
		return desktop.VaultFolderStrict(marks, row.addr, row.name), true
	case rowVaultPath:
		return desktop.VaultPathStrict(marks, row.addr, row.name), true
	case rowServer, rowCommand, rowVaultLink, rowVaultAddr, rowResolver, rowProfile, rowAddProfile:
	}

	return desktop.StrictState{}, false
}

// strictKey names a mark: its address, empty for a local one, and its target.
func strictKey(st desktop.StrictState) string {
	return st.Addr + "\x00" + st.Target
}

// strictLabel is a mark as a person reads it.
func strictLabel(st desktop.StrictState) string {
	if st.Addr != "" {
		return "vault://" + st.Target
	}

	return st.Target
}

// toggleStrict is `s`: the Strict check on the row under the cursor
// (decision BP). Marking takes effect at once. Clearing a mark asks a
// person, which can take as long as a signing request, so the row says
// that it was asked and stays strict until the answer comes. A row made
// strict by a folder above it is told so instead: its own mark would
// change nothing.
func (m *model) toggleStrict() tea.Cmd {
	s := m.screen

	row, ok := m.selectedToolsRow()
	if !ok {
		return nil
	}

	st, ok := m.rowStrict(row)
	if !ok {
		m.say("Only a secret, a Vault path or a folder of them can be strict.")

		return nil
	}

	if st.Via != "" && !st.Own {
		m.say(strictLabel(st) + " is strict through " + st.Via + "; that folder's mark is the one to lift.")

		return nil
	}

	key := strictKey(st)
	if s.lifting[key] {
		m.say("The lift of " + strictLabel(st) + " is already waiting for a person.")

		return nil
	}

	strict := !st.Own
	label := strictLabel(st)
	tools := m.tools

	if !strict {
		s.lifting[key] = true
		m.say(desktop.StrictLiftAsked + " It waits for a person: here, or at another approver.")
	}

	return func() tea.Msg {
		var (
			lifted bool
			err    error
		)

		if st.Addr != "" {
			_, lifted, err = tools.SetVaultStrict(st.Addr, st.Target, strict)
		} else {
			_, lifted, err = tools.SetStrict(st.Target, strict)
		}

		return strictMsg{key: key, label: label, strict: strict, lifted: lifted, err: err}
	}
}

// strictSet is what came of a mark or a lift. The pages are read again
// either way, since the marks the daemon holds are the ones to draw.
func (m *model) strictSet(msg strictMsg) tea.Cmd {
	s := m.screen
	if s == nil {
		return nil
	}

	delete(s.lifting, msg.key)

	switch {
	case msg.err != nil:
		m.complain(sentenceOf(msg.err.Error()))
	case msg.strict:
		m.say("Marked " + msg.label + " strict.")
	case !msg.lifted:
		m.complain(desktop.StrictLiftRefused)
	default:
		m.say("Lifted the strict mark on " + msg.label + ".")
	}

	// The lift's own card took the screen; the answer gives it back.
	if s.jumped && m.mode == modeCard {
		s.jumped = false
		m.mode = modeTools
	}

	return m.readTools("")
}

// liftCardArrived is a card arriving while the Tools pages are open. When
// it is the lift this terminal just asked for, the card is put on screen:
// somebody who has asked for a decision expects to be asked it, as the
// window does with its popup. Anything else waits behind the pages, which
// say that it is waiting.
func (m *model) liftCardArrived(id, kind string) {
	s := m.screen
	if s == nil || m.mode != modeTools || kind != strictLiftKind || len(s.lifting) == 0 {
		return
	}

	for i, item := range m.queue {
		if item.id == id {
			m.sel = i
		}
	}

	s.jumped = true
	s.typing = false
	m.mode = modeCard
	m.say("The lift this terminal asked for: answer it here, or at another approver. t goes back to the Tools pages.")
}

// strictLiftKind is a STRICT_LIFT request's kind on the card.
const strictLiftKind = "strict-lift"

// refStrict is which of a published entry's references are strict, at the
// address a published tool's Vault references resolve against: the
// configuration's default (decision BP, step 5).
func (m *model) refStrict(refs []string) []string {
	s := m.screen

	return s.reading.Strict.StrictReferencesAt(s.secrets.VaultAddr, refs)
}

// toolsCount is a tab's count, or nothing when it could not be read.
func (m *model) toolsCount(tab string) string {
	d := m.screen.reading

	if !m.screen.read {
		return ""
	}

	switch tab {
	case desktop.RouteMCP:
		if d.ConfigErr == nil {
			return itoa(len(d.Config.Servers))
		}
	case desktop.RouteCommands:
		if d.ConfigErr == nil {
			return itoa(len(d.Config.Commands))
		}
	case desktop.RouteSecrets:
		if d.NamesErr == nil {
			return itoa(len(d.Names))
		}
	}

	return ""
}

// tabTitle is a page's name as the sidebar says it.
func tabTitle(tab string) string {
	switch tab {
	case desktop.RouteMCP:
		return desktop.MCPTitle
	case desktop.RouteCommands:
		return desktop.CommandsTitle
	default:
		return desktop.SecretsTitle
	}
}

// joinUses is where a secret is configured, as its row says it.
func joinUses(uses []desktop.SecretUse) string {
	if len(uses) == 0 {
		return desktop.NotUsed
	}

	labels := make([]string, 0, len(uses))
	for _, u := range uses {
		labels = append(labels, u.Label())
	}

	return strings.Join(labels, ", ")
}
