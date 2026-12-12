package tui

import (
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/frontend"
)

// The Tools pages drawn: the three tabs, where on the page somebody is, and
// the rows, one or a few lines each, scrolled to keep the cursor on screen.
// As everywhere in this program, every coloured word says in words what its
// colour says: a strict row reads "Strict", and a server's state is its
// status word, not a green dot.

// The Secrets page's right-hand columns. Fixed, as the window's are, so that
// the marks line up from row to row and can be read down the page.
const (
	usesWidth   = 26
	handedWidth = 18
	strictWidth = 16
)

// toolsBody is the Tools pages in the body.
func (m *model) toolsBody(height int) string {
	s := m.screen

	if s.picker != nil {
		return m.pickerBody(height)
	}

	head := []string{"", m.tabBar(), "", m.toolsHeading()}
	head = append(head, m.toolsBanners()...)
	head = append(head, "")

	var (
		lines, starts, tail = m.toolsLinesWithTail()
		at                  = s.cursor()
	)

	if s.form != nil {
		at = s.form.cursor
	}

	budget := max(height-len(head)-len(tail), 1)

	cursorLine := 0
	if at >= 0 && at < len(starts) {
		cursorLine = starts[at]
	}

	// The cursor's row and the line under it, so that a two-line row is
	// not cut in half at the bottom.
	s.scroll = keepInView(s.scroll, cursorLine, len(lines), budget)
	if cursorLine+1 < len(lines) && cursorLine+1 >= s.scroll+budget {
		s.scroll = keepInView(s.scroll, cursorLine+1, len(lines), budget)
	}

	all := append(head, strings.Split(strings.TrimSuffix(window(lines, s.scroll, budget), "\n"), "\n")...)
	all = append(all, tail...)

	return window(margin(all), 0, height)
}

// toolsLinesWithTail is the page's lines, the line each row starts on, and
// what is pinned under them: on an entry's page, the line explaining the
// focused row and what the last save would not accept.
func (m *model) toolsLinesWithTail() ([]string, []int, []string) {
	if m.screen.form != nil {
		return m.entryLines()
	}

	lines, starts := m.toolsLines()

	return lines, starts, nil
}

// tabBar is the three pages, the one on screen picked out, each with its
// count as the window's sidebar shows it.
func (m *model) tabBar() string {
	parts := make([]string, 0, len(toolsTabs))

	for _, tab := range toolsTabs {
		label := tabTitle(tab)
		if n := m.toolsCount(tab); n != "" {
			label += " " + n
		}

		if tab == m.screen.tab() {
			parts = append(parts, m.st.fieldOn.Render("["+label+"]"))

			continue
		}

		parts = append(parts, m.st.dim.Render(" "+label+" "))
	}

	line := m.st.heading.Render(desktop.ToolsHeading) + "  " + strings.Join(parts, " ")

	if m.screen.loading {
		line += m.st.dim.Render("  reading…")
	}

	return line
}

// toolsHeading is where on the page somebody is: the page's name, or the
// way down to the folder on screen.
func (m *model) toolsHeading() string {
	s := m.screen

	switch s.route.Name {
	case desktop.RouteSecrets:
		if s.typing || len(s.search) > 0 {
			field := m.st.fieldOn.Render(string(s.search))
			if s.typing {
				field += m.st.fieldOn.Render("▏")
			}

			return m.st.label.Render("Find a secret  ") + field
		}

		labels := []string{}
		for _, c := range desktop.Breadcrumb(s.route.ID) {
			labels = append(labels, c.Label)
		}

		return m.crumbs(labels)

	case desktop.RouteVault:
		addr, folder := desktop.ParseVaultRouteID(s.route.ID)

		labels := []string{}
		for _, c := range desktop.VaultBreadcrumb(addr, folder) {
			labels = append(labels, c.Label)
		}

		return m.crumbs(labels)

	case desktop.RouteProfile:
		return m.crumbs([]string{desktop.SecretsTitle, desktop.ProfileTitle(s.route.ID)})

	case routeResolver:
		return m.crumbs([]string{desktop.SecretsTitle, "Resolver"})

	case desktop.RouteMCP, desktop.RouteCommands:
		if s.route.ID == "" {
			break
		}

		title := s.route.ID
		if title == desktop.NewEntry {
			title = "New MCP server"
			if s.route.Name == desktop.RouteCommands {
				title = "New command"
			}
		}

		crumb := m.crumbs([]string{tabTitle(s.route.Name), title})

		if s.route.Name == desktop.RouteMCP {
			for _, server := range s.reading.Config.Servers {
				if server.Name == s.route.ID {
					status, tone := desktop.ServerStatus(server,
						s.reading.Status.Sessions[server.Name], s.reading.SessionsKnown())

					return m.spreadIn(crumb, m.toneStyle(tone).Render(status))
				}
			}
		}

		return crumb
	}

	return m.st.title.Render(tabTitle(s.route.Name))
}

// crumbs is a breadcrumb, the last step the one on screen.
func (m *model) crumbs(labels []string) string {
	parts := make([]string, len(labels))

	for i, label := range labels {
		if i == len(labels)-1 {
			parts[i] = m.st.title.Render(label)
		} else {
			parts[i] = m.st.dim.Render(label)
		}
	}

	return strings.Join(parts, m.st.dim.Render(" / "))
}

// toolsBanners are what is wrong with the page as a whole, above its rows:
// a file that could not be read, and on the MCP page the one plain value
// worth flagging.
func (m *model) toolsBanners() []string {
	s := m.screen
	d := s.reading

	if !s.read || s.form != nil {
		return nil
	}

	var lines []string

	warn := func(text string) {
		lines = append(lines, m.st.warning.Render(truncate("! "+text, m.width-2)))
	}

	switch s.route.Name {
	case desktop.RouteMCP:
		if d.Config.ServersError != "" {
			warn(sentenceOf(d.Config.ServersError))
		}

		for _, server := range d.Config.Servers {
			if server.PlainAuthorization {
				warn(server.Name + " sends an Authorization header written in plain text in mcp.json.")
			}
		}
	case desktop.RouteCommands:
		if d.Config.CommandsError != "" {
			warn(sentenceOf(d.Config.CommandsError))
		}
	}

	return lines
}

// toolsLines is the page's rows drawn, and the line each row starts on.
func (m *model) toolsLines() ([]string, []int) {
	s := m.screen

	if !s.read {
		return []string{m.st.dim.Render("Reading…")}, nil
	}

	if problem := m.pageProblem(); problem != "" {
		return []string{m.st.err.Render(problem)}, nil
	}

	rows := m.toolsRows()
	lines := []string{}
	starts := make([]int, len(rows))

	if empty := m.emptyLine(rows); empty != "" {
		lines = append(lines, m.st.note.Render(empty))
	}

	// The Strict column is as wide as its widest cell on the page, so that
	// a mark held through a long folder does not push the row out of line.
	s.strictW = 0

	for _, row := range rows {
		s.strictW = max(s.strictW, ansi.StringWidth(m.strictCell(row)))
	}

	section := ""

	for i, row := range rows {
		if row.section != "" && row.section != section {
			lines = append(lines, "", m.st.heading.Render(row.section))
		}

		section = row.section

		// The Vault paths row stands apart from the secrets above it: it is
		// a way somewhere else, not one of them.
		if row.kind == rowVaultLink && i > 0 {
			lines = append(lines, "")
		}

		starts[i] = len(lines)

		lines = append(lines, m.toolsRowLines(row, i == s.cursor())...)
	}

	lines = append(lines, m.toolsFootnotes(rows)...)

	return lines, starts
}

// pageProblem is why the page cannot be drawn at all.
func (m *model) pageProblem() string {
	d := m.screen.reading

	switch m.screen.route.Name {
	case desktop.RouteMCP, desktop.RouteCommands:
		if d.ConfigErr != nil {
			return sentenceOf(d.ConfigErr.Error())
		}
	case desktop.RouteSecrets:
		if d.NamesErr != nil {
			return sentenceOf(d.NamesErr.Error())
		}
	case desktop.RouteVault:
		if d.SeenErr != nil {
			return sentenceOf(d.SeenErr.Error())
		}
	}

	return ""
}

// emptyLine is what a page with nothing on it says.
func (m *model) emptyLine(rows []toolsRow) string {
	s := m.screen

	count := func(kinds ...toolsRowKind) int {
		n := 0

		for _, r := range rows {
			for _, k := range kinds {
				if r.kind == k {
					n++
				}
			}
		}

		return n
	}

	switch s.route.Name {
	case desktop.RouteMCP, desktop.RouteCommands:
		if len(rows) == 0 {
			return "Nothing is published."
		}
	case desktop.RouteSecrets:
		if len(s.search) > 0 && len(rows) == 0 {
			return "No secret holds that."
		}

		if len(s.search) == 0 && count(rowFolder, rowSecret) == 0 {
			return "No secrets here."
		}
	case desktop.RouteVault:
		addr, _ := desktop.ParseVaultRouteID(s.route.ID)

		if len(rows) == 0 && addr == "" {
			return desktop.VaultNone
		}

		if len(rows) == 0 {
			return "Nothing read here."
		}
	}

	return ""
}

// toolsFootnotes are the quiet lines under a page's rows: how agents reach
// what is listed, and where it is kept.
func (m *model) toolsFootnotes(rows []toolsRow) []string {
	s := m.screen
	d := s.reading

	note := func(text string) string {
		return m.st.dim.Render(truncate(text, m.width-2))
	}

	switch s.route.Name {
	case desktop.RouteMCP:
		out := []string{"", note("Agents start them with ladulas mcp serve <name>.")}
		if d.Config.ServersPath != "" {
			out = append(out, note("Kept in "+d.Config.ServersPath))
		}

		return out

	case desktop.RouteCommands:
		out := []string{"", note("Agents run them with ladulas exec <command> …")}
		if d.Config.CommandsPath != "" {
			out = append(out, note("Kept in "+d.Config.CommandsPath))
		}

		return out

	case desktop.RouteSecrets:
		if s.route.ID != "" || len(s.search) > 0 {
			return nil
		}

		return nil
	}

	return nil
}

// toolsRowLines is one row: the cursor, what it is, and what stands beside
// it.
func (m *model) toolsRowLines(row toolsRow, focused bool) []string {
	marker := "  "
	if focused {
		marker = m.st.key.Render("▸ ")
	}

	name := m.st.value.Render
	if focused {
		name = m.st.selected.Render
	}

	switch row.kind {
	case rowServer:
		return m.serverLines(row.server, marker, focused)
	case rowCommand:
		return m.commandLines(row.command, marker, focused)
	case rowFolder:
		return []string{m.columns(marker+m.st.file.Render(row.leaf+"/"),
			m.st.dim.Render(row.folder.Summary()), "", m.strictCell(row))}
	case rowSecret:
		return []string{m.columns(marker+name(row.leaf),
			m.st.dim.Render(joinUses(desktop.UsedBy(m.screen.reading.Config)[row.name])),
			m.st.dim.Render(m.handedOut(row.name)), m.strictCell(row))}
	case rowVaultLink:
		d := m.screen.reading

		summary := desktop.VaultSummary(d.Seen, d.Strict)
		if d.SeenErr != nil {
			summary = sentenceOf(d.SeenErr.Error())
		}

		return []string{m.spreadIn(marker+m.st.file.Render(row.leaf+"/"), m.st.dim.Render(summary))}
	case rowVaultAddr:
		for _, a := range desktop.VaultAddresses(m.screen.reading.Seen, m.screen.reading.Strict) {
			if a.Addr == row.addr {
				return []string{m.spreadIn(marker+m.st.file.Render(row.leaf), m.st.dim.Render(a.Summary()))}
			}
		}
	case rowVaultFolder:
		summary := ""
		if row.folder.Secrets > 0 || row.folder.Folders > 0 {
			summary = row.folder.Summary()
		}

		return []string{m.columns(marker+m.st.file.Render(row.leaf+"/"),
			m.st.dim.Render(summary), "", m.strictCell(row))}
	case rowVaultPath:
		return []string{m.columns(marker+m.st.mono.Render(row.leaf), "", "", m.strictCell(row))}
	case rowResolver:
		return m.resolverLines(marker, focused)
	case rowProfile:
		return []string{m.spreadIn(marker+name(row.leaf),
			m.st.dim.Render(desktop.ProfileSummary(row.profile)))}
	case rowAddProfile:
		return []string{marker + m.st.key.Render("+ ") + name(row.leaf)}
	}

	return []string{marker + row.leaf}
}

// serverLines is a server: its name, how it is reached and its status, its
// command line or URL with its secrets and rules, and the secrets it
// references by name, the strict ones said to be.
func (m *model) serverLines(server frontend.MCPServer, marker string, focused bool) []string {
	d := m.screen.reading

	title := m.st.file.Render(server.Name) + "  " + m.st.dim.Render(desktop.ServerKind(server))
	if server.ReadOnly {
		title += m.st.dim.Render(" · read-only")
	}

	if focused {
		title = m.st.focused.Render(server.Name) + "  " + m.st.dim.Render(desktop.ServerKind(server))
		if server.ReadOnly {
			title += m.st.dim.Render(" · read-only")
		}
	}

	status, tone := desktop.ServerStatus(server, d.Status.Sessions[server.Name], d.SessionsKnown())

	secrets, warn := desktop.ServerSecrets(server)

	secretsStyle := m.st.dim
	if warn {
		secretsStyle = m.st.warning
	}

	rules := len(desktop.RulesFor(desktop.ServerRuleKey(server.Name), d.Rules.Rules))

	lines := []string{
		m.spreadIn(marker+title, m.toneStyle(tone).Render(status)),
		m.spreadIn("    "+m.st.mono.Render(desktop.ServerLine(server)),
			secretsStyle.Render(secrets)+m.st.dim.Render(" · "+desktop.RulesCount(rules))),
	}

	if refs := desktop.VarRefs(server.Env, server.Headers); len(refs) > 0 {
		lines = append(lines, m.refsLine(refs))
	}

	return lines
}

// commandLines is a command: its name and what it is for, its timeout and
// rules, where it may run and where it is found, and the secrets it is
// handed.
func (m *model) commandLines(c frontend.PublishedCommand, marker string, focused bool) []string {
	d := m.screen.reading

	nameStyle := m.st.file
	if focused {
		nameStyle = m.st.focused
	}

	rules := len(desktop.RulesFor(desktop.CommandRuleKey(c.Name), d.Rules.Rules))

	title := nameStyle.Render(c.Name)
	if c.Description != "" {
		title += "  " + m.st.dim.Render(c.Description)
	}

	found := m.st.dim.Render(c.Path)
	if c.Path == "" {
		found = m.st.warning.Render("not on this machine's PATH")
	}

	lines := []string{
		m.spreadIn(marker+title, m.st.dim.Render("stops after "+desktop.CommandTimeout(c)+" · "+desktop.RulesCount(rules))),
		m.spreadIn("    "+m.st.label.Render("runs in ")+m.st.mono.Render(strings.Join(desktop.CommandDirs(c), ", ")), found),
	}

	if refs := desktop.VarRefs(c.Env); len(refs) > 0 {
		lines = append(lines, m.refsLine(refs))
	}

	return lines
}

// refsLine is the secrets an entry references, each strict one said to be.
func (m *model) refsLine(refs []string) string {
	strict := m.refStrict(refs)

	parts := make([]string, 0, len(refs))

	for _, ref := range refs {
		part := m.st.mono.Render(ref)

		for _, s := range strict {
			if s == ref {
				part += " " + m.st.warning.Render("strict")
			}
		}

		parts = append(parts, part)
	}

	return truncate("    "+m.st.label.Render("secrets ")+strings.Join(parts, m.st.dim.Render(", ")), m.width-2)
}

// resolverLines is the resolver's Vault and api:// configuration, and
// whether Vault answers.
func (m *model) resolverLines(marker string, focused bool) []string {
	s := m.screen

	if s.secretsErr != nil {
		return []string{marker + m.st.err.Render(sentenceOf(s.secretsErr.Error()))}
	}

	cfg := s.secrets

	addr := cfg.VaultAddr
	if addr == "" {
		addr = "no address"
	}

	label := m.st.value.Render
	if focused {
		label = m.st.selected.Render
	}

	right := ""

	if s.health != nil {
		word, tone := desktop.VaultPill(*s.health)
		right = m.toneStyle(tone).Render(word)
	}

	if cfg.Cache {
		right += m.st.dim.Render(" · reads kept until locked")
	}

	template := cfg.APITemplate
	if template == "" {
		template = "not set"
	}

	lines := []string{
		m.spreadIn(marker+label(padRight("Vault", 8))+m.st.mono.Render(addr), right),
		"  " + m.st.label.Render(padRight("api://", 8)) + m.st.mono.Render(template),
	}

	if cfg.Error != "" {
		lines = append(lines, "  "+m.st.warning.Render(sentenceOf(cfg.Error)))
	}

	return lines
}

// strictCell is a row's Strict column: the check, the folder that makes it
// strict, or that a lift is waiting for a person.
func (m *model) strictCell(row toolsRow) string {
	st, ok := m.rowStrict(row)
	if !ok {
		return ""
	}

	switch {
	case m.screen.lifting[strictKey(st)]:
		return m.st.warning.Render("lift asked…")
	case st.Own:
		return m.st.warning.Render("[x] " + desktop.StrictLabel)
	case st.Via != "":
		return m.st.warning.Render(desktop.StrictLabel + " (" + st.Via + ")")
	default:
		return m.st.dim.Render("[ ] " + desktop.StrictLabel)
	}
}

// handedOut is a secret's last hand-out, or nothing when it is not known.
func (m *model) handedOut(name string) string {
	d := m.screen.reading

	return desktop.HandedOutLine(d.Status.HandedOut, name, d.HandedOutKnown(), m.now)
}

// columns is a row with the Secrets page's three right-hand columns, the
// left cut short rather than the columns pushed out of line. On a narrow
// terminal the columns go from the left — where a secret is used, then
// when it was handed out — and the mark is the one that stays, being the
// one a key changes.
func (m *model) columns(left, uses, handed, strict string) string {
	strictW := max(m.screen.strictW, strictWidth)
	avail := max(m.width-2, 10)

	right := padRight(strict, strictW)

	switch {
	case avail-strictW-handedWidth-usesWidth-4 >= minLeft:
		right = padRight(truncate(uses, usesWidth), usesWidth) + "  " +
			padRight(truncate(handed, handedWidth), handedWidth) + "  " + right
	case avail-strictW-usesWidth-2 >= minLeft:
		right = padRight(truncate(uses, usesWidth), usesWidth) + "  " + right
	}

	return m.spreadIn(left, right)
}

// minLeft is the least of a row's name a line keeps before it gives up a
// column.
const minLeft = 16

// spreadIn puts one string at each end of a body line, inside the margin,
// cutting the left one short when there is no room for both: what is on the
// right is the state somebody reads down the page for.
func (m *model) spreadIn(left, right string) string {
	width := max(m.width-2, 10)

	rw := ansi.StringWidth(right)
	if rw == 0 {
		return truncate(left, width)
	}

	room := width - rw - 2
	if room < 8 {
		return truncate(left, width)
	}

	left = truncate(left, room)

	return left + strings.Repeat(" ", width-ansi.StringWidth(left)-rw) + right
}

// toneStyle is a desktop tone as a terminal colour.
func (m *model) toneStyle(tone string) lipgloss.Style {
	switch tone {
	case desktop.ToneGood:
		return m.st.ok
	case desktop.ToneBad:
		return m.st.err
	case desktop.ToneWarn:
		return m.st.warning
	default:
		return m.st.dim
	}
}

// toolsKeys is the key line while the Tools pages are open, and the status
// under it. It names what the keys do to the row under the cursor, and, at
// the right, that a request is waiting behind the pages.
func (m *model) toolsKeys() string {
	s := m.screen

	k := func(key, what string) string {
		return m.st.key.Render(key) + " " + what
	}

	if s.prompt != nil {
		return m.promptView()
	}

	if s.confirm != nil {
		return " " + k("y", "yes") + m.st.dim.Render(" · any other key keeps things as they are") +
			"\n " + m.st.warning.Render(truncate(s.confirm.question, max(m.width-2, 10)))
	}

	var parts []string

	switch {
	case s.picker != nil:
		parts = []string{k("enter", "choose"), k("↑ ↓", "move"), k("esc", "back")}
	case s.form != nil:
		parts = m.entryKeys()
	case s.typing:
		parts = []string{k("enter", "keep these"), k("esc", "clear")}
	default:
		parts = append(parts, k("↑ ↓", "move"))

		if row, ok := m.selectedToolsRow(); ok {
			parts = append(parts, m.rowKeys(row)...)
		}

		if s.route.Name == desktop.RouteSecrets {
			parts = append(parts, k("/", "find"))
		}

		back := "close"
		if _, ok := parentRoute(s.route); ok || len(s.search) > 0 {
			back = "back"
		}

		if len(m.toolsRows()) == 0 && s.route.ID == "" && s.route.Name != desktop.RouteVault {
			parts = append(parts, k("n", "new"))
		}

		parts = append(parts, k("tab", "next page"), k("esc", back), k("?", "keys"))
	}

	line := " " + strings.Join(parts, m.st.dim.Render(" · "))

	right := ""
	if n := len(m.queue); n > 0 {
		right = m.st.warning.Render(plural(int32(n), "request", "requests")+" waiting") +
			m.st.dim.Render(" · ") + m.st.key.Render("t")
	}

	note := m.status

	style := m.st.dim
	if m.statusErr {
		style = m.st.err
	}

	return m.spread(line, right+" ") + "\n" + " " + style.Render(truncate(note, max(m.width-2, 10)))
}

// rowKeys are the keys that act on a row of this kind.
func (m *model) rowKeys(row toolsRow) []string {
	k := func(key, what string) string {
		return m.st.key.Render(key) + " " + what
	}

	var parts []string

	switch row.kind {
	case rowFolder, rowVaultLink, rowVaultAddr, rowVaultFolder:
		parts = append(parts, k("enter", "open"))
	case rowServer, rowCommand, rowProfile:
		parts = append(parts, k("enter", "edit"), k("n", "new"), k("D", "remove"))
	case rowResolver, rowAddProfile:
		parts = append(parts, k("enter", "edit"))
	case rowSecret:
		parts = append(parts, k("n", "new"), k("v", "new value"), k("D", "delete"))
	case rowVaultPath:
	}

	if row.kind == rowServer && row.server.PlainAuthorization {
		parts = append(parts, k("m", "move the header to secrets"))
	}

	if st, ok := m.rowStrict(row); ok {
		switch {
		case m.screen.lifting[strictKey(st)]:
		case st.Own:
			parts = append(parts, k("s", "ask to lift strict"))
		case st.Via == "":
			parts = append(parts, k("s", "make strict"))
		}
	}

	return parts
}

// itoa is a count as a word.
func itoa(n int) string {
	return strconv.Itoa(n)
}

// toolsHelpRows are the Tools pages' keys, for the help table.
func toolsHelpRows() [][2]string {
	return [][2]string{
		{"t", "the Tools pages: MCP servers, commands and secrets, and"},
		{"", "back to the card from them"},
		{"tab", "on the Tools pages, the next page"},
		{"enter / esc", "into a folder or the Vault paths, and back out"},
		{"s", "a secret, a Vault path or a folder: make it strict at once,"},
		{"", "or ask a person to lift its mark — which may be you, here"},
		{"/", "on Secrets, find a secret at any depth"},
		{"n / D", "a new server, command or secret; remove the one under"},
		{"", "the cursor, once you have said yes"},
		{"v", "a secret: type a new value, drawn as dots"},
		{"m", "a server whose Authorization header is in the file: move"},
		{"", "it into a secret; the value never leaves the daemon"},
		{"enter", "a server, command or profile, or the resolver: its form."},
		{"", "enter types into a row or adds to a list, a and x add and"},
		{"", "remove, s picks a variable's secret, p a project to run in,"},
		{"", "e opens the rule editor, ctrl+s saves, D removes it"},
	}
}
