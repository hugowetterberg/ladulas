package tui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/hugowetterberg/ladulas/internal/desktop"
)

// The entry forms drawn: what the entry is, a row per field, its rules
// under them, and pinned at the bottom of the body the line explaining the
// focused row.

// varLabelCap keeps one very long variable name from pushing every value off
// the screen.
const varLabelCap = 28

// entryLines is an entry's page: its lines, the line each form row is on,
// and the help and the error pinned under them.
func (m *model) entryLines() ([]string, []int, []string) {
	s := m.screen
	f := s.form

	var lines []string

	lines = append(lines, m.entryInfo()...)

	labelW := formLabelWidth

	for _, r := range f.rows {
		if r.kind == erVar {
			labelW = max(labelW, min(ansi.StringWidth(r.label)+4, varLabelCap))
		}
	}

	starts := make([]int, len(f.rows))

	for i, r := range f.rows {
		starts[i] = len(lines)
		lines = append(lines, truncate(m.entryRowView(f, i, r, labelW), m.width-2))
	}

	lines = append(lines, m.entryRules()...)

	var tail []string

	if r, ok := f.row(); ok && r.help != "" {
		tail = append(tail, "")

		// Two lines at most: the help is a sentence to read, and a third
		// line would take one from the rows above it.
		help := strings.Split(ansi.Wordwrap(sentenceOf(strings.TrimSuffix(r.help, ".")), max(m.width-2, 20), ""), "\n")
		if len(help) > 2 {
			help = []string{help[0], truncate(strings.Join(help[1:], " "), m.width-2)}
		}

		for _, line := range help {
			tail = append(tail, m.st.dim.Render(line))
		}
	}

	if f.err != "" {
		tail = append(tail, m.st.err.Render(truncate(f.err, m.width-2)))
	}

	if f.saving {
		tail = append(tail, m.st.dim.Render("Saving…"))
	}

	return lines, starts, tail
}

// entryInfo is what the page says about the entry above its fields: how
// agents reach it, and where it was found.
func (m *model) entryInfo() []string {
	s := m.screen
	f := s.form

	if f.previous == "" {
		return nil
	}

	switch f.kind {
	case entryServer:
		return []string{m.st.dim.Render("Agents start it with ladulas mcp serve " + f.previous), ""}
	case entryCommand:
		for _, c := range s.reading.Config.Commands {
			if c.Name != f.previous {
				continue
			}

			if c.Path == "" {
				return []string{m.st.warning.Render("Not found on this machine's PATH."), ""}
			}

			return []string{m.st.dim.Render("Found at " + c.Path), ""}
		}
	case entryProfile, entryResolver:
	}

	return nil
}

// entryRowView is one row of an entry form.
func (m *model) entryRowView(f *entryForm, i int, r entryRow, labelW int) string {
	focused := i == f.cursor

	if r.kind == erHeading {
		return "  " + m.st.heading.Render(r.label)
	}

	marker := "  "
	if focused {
		marker = m.st.key.Render("▸ ")
	}

	label := r.label

	switch r.kind {
	case erItem:
		label = "  " + itoa(r.entry+1)
	case erVar:
		label = "  " + truncate(r.label, labelW-2)
		if r.label == "" {
			label = "  " + emptyValue
		}
	case erHeading, erText, erChoice, erList:
	}

	head := marker + m.st.label.Render(padRight(label, labelW)) + " "

	if focused && f.input != nil {
		return head + f.input.View()
	}

	return head + m.entryValueView(r, focused)
}

// entryValueView is a row's value: an unset field shows what it falls back
// to, the focused choice says which way it moves, and a variable whose
// value is one local:// reference is drawn as the secret, with its mark.
func (m *model) entryValueView(r entryRow, focused bool) string {
	switch {
	case r.kind == erChoice && focused:
		return m.st.fieldOn.Render("‹ " + r.text + " ›")
	case r.kind == erVar:
		return m.varValueView(r.text, focused)
	case r.text == "" && r.placeholder != "":
		return m.st.dim.Render(r.placeholder)
	case r.text == "":
		return m.st.dim.Render(emptyValue)
	case focused:
		return m.st.selected.Render(r.text)
	default:
		return m.st.value.Render(r.text)
	}
}

// varValueView is a variable's value, its secrets said to be strict where
// they are.
func (m *model) varValueView(value string, focused bool) string {
	if value == "" {
		return m.st.dim.Render(emptyValue)
	}

	text := value
	if name, ok := desktop.RefName(value); ok {
		text = "local://" + name
	}

	style := m.st.mono
	if focused {
		style = m.st.selected
	}

	out := style.Render(text)

	if refs := refsIn(value); len(refs) > 0 && len(m.refStrict(refs)) > 0 {
		out += " " + m.st.warning.Render("strict")
	}

	return out
}

// refsIn is the references written in a value, as the daemon would read
// them: what is between each {{ and }}.
func refsIn(value string) []string {
	var refs []string

	for {
		start := strings.Index(value, "{{")
		if start < 0 {
			return refs
		}

		end := strings.Index(value[start:], "}}")
		if end < 0 {
			return refs
		}

		if ref := strings.TrimSpace(value[start+2 : start+end]); ref != "" {
			refs = append(refs, ref)
		}

		value = value[start+end+2:]
	}
}

// entryRules is the rules about a server or a command, under its fields,
// with the way to the editor.
func (m *model) entryRules() []string {
	s := m.screen
	f := s.form

	var key string

	switch {
	case f.previous == "":
		return nil
	case f.kind == entryServer:
		key = desktop.ServerRuleKey(f.previous)
	case f.kind == entryCommand:
		key = desktop.CommandRuleKey(f.previous)
	default:
		return nil
	}

	rules := desktop.RulesFor(key, s.reading.Rules.Rules)

	lines := []string{"", m.st.heading.Render("Rules") + m.st.dim.Render(" · "+desktop.RulesCount(len(rules))+" · ") +
		m.st.key.Render("e") + m.st.dim.Render(" opens the rule editor")}

	if len(rules) == 0 {
		return append(lines, m.st.note.Render("  None is written for exactly "+f.previous+"."))
	}

	for _, wire := range rules {
		r, err := ruleOfWire(wire)
		if err != nil {
			lines = append(lines, m.st.err.Render("  "+wire.ID+": its match could not be read by this terminal"))

			continue
		}

		lines = append(lines, truncate("  "+m.st.value.Render(r.ID)+"  "+
			m.effectStyle(r).Render(ruleEffect(r))+"  "+m.st.mono.Render(matchSummary(r.Match)), m.width-2))
	}

	return lines
}

// entryKeys are the keys an entry form takes, for the row under the cursor.
func (m *model) entryKeys() []string {
	f := m.screen.form

	k := func(key, what string) string {
		return m.st.key.Render(key) + " " + what
	}

	if f.input != nil {
		return []string{k("enter", "accept"), k("esc", "leave it as it was"), k("ctrl+s", "save")}
	}

	r, _ := f.row()

	parts := []string{k("↑ ↓", "move")}

	switch r.kind {
	case erChoice:
		parts = append(parts, k("← →", "change"))
	case erList:
		parts = append(parts, k("enter", "add"))
	case erItem:
		parts = append(parts, k("enter", "type"), k("a", "add"), k("x", "remove"))
	case erVar:
		parts = append(parts, k("enter", "type"), k("s", "a secret"), k("a", "add"), k("x", "remove"))
	case erText, erHeading:
		parts = append(parts, k("enter", "type"))
	}

	if r.field == efDirs {
		parts = append(parts, k("p", "a project"))
	}

	parts = append(parts, k("ctrl+s", "save"))

	if f.previous != "" && f.kind != entryResolver {
		parts = append(parts, k("D", "remove"))
	}

	return append(parts, k("esc", "back"))
}

// pickerBody is a picker, over the page it fills a row of.
func (m *model) pickerBody(height int) string {
	p := m.screen.picker

	lines := []string{"", m.st.heading.Render(p.title)}

	if p.note != "" {
		lines = append(lines, m.st.dim.Render(truncate(p.note, m.width-2)))
	}

	typed := m.st.dim.Render("type to narrow the list")
	if len(p.filter) > 0 {
		typed = m.st.label.Render("matching ") + m.st.fieldOn.Render(string(p.filter))
	}

	lines = append(lines, typed, "")

	if p.loading {
		lines = append(lines, m.st.dim.Render("Reading…"))
	}

	shown := p.shown()
	top := len(lines)

	for i, o := range shown {
		row := m.st.value.Render(o.label)
		if o.fixed {
			row = m.st.key.Render("+ ") + m.st.value.Render(o.label)
		}

		if i == p.at {
			lines = append(lines, m.st.focused.Render("› ")+row)

			continue
		}

		lines = append(lines, "  "+row)
	}

	if len(shown) == 0 {
		lines = append(lines, m.st.note.Render("Nothing matches what you have typed."))
	}

	p.scroll = keepInView(p.scroll, top+p.at, len(lines), height)

	return window(margin(lines), p.scroll, height)
}

// promptView is a secret being written, in the footer as the passphrase is:
// its name, its value as dots, and the way out.
func (m *model) promptView() string {
	p := m.screen.prompt

	name := m.st.fieldOff.Render(p.secretName())
	if p.step == 0 && p.name != nil {
		name = p.name.View()
	}

	value := m.st.fieldOn.Render(strings.Repeat("•", len(p.value)))
	if p.step == 0 {
		value = m.st.dim.Render("typed next, and never drawn")
	}

	hint := "enter goes on to the value · esc goes back"
	if p.step == 1 {
		hint = "enter stores it · esc goes back"
	}

	last := m.st.dim.Render(hint)

	switch {
	case p.sending:
		last = m.st.dim.Render("Storing…")
	case p.err != "":
		last = m.st.err.Render(truncate(p.err, max(m.width-2, 10)))
	}

	return " " + m.st.label.Render("Secret  ") + name + "\n" +
		" " + m.st.label.Render("Value   ") + value + "\n" +
		" " + last
}
