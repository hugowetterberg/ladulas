package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/hugowetterberg/ladulas/internal/toolrules"
)

// The rule editor's columns. Nothing here wraps: a rule cut at the terminal's
// edge still reads as one rule.
const (
	// formLabelWidth is the column the form's values line up in. It fits the
	// longest label, "argv excludes".
	formLabelWidth = 14
	// effectWidth is the list's narrow column.
	effectWidth = 10
	// idWidthCap keeps one very long id from pushing everything else off the
	// screen.
	idWidthCap = 30
)

// rulesBody is the rule editor in the body: the rule list, or the form over
// the rule being edited.
func (m *model) rulesBody(height int) string {
	e := m.editor

	lines := []string{"", m.rulesTitle()}

	if e.request != "" {
		lines = append(lines, m.st.dim.Render("over the request: ")+
			m.st.value.Render(e.subject))
	}

	lines = append(lines, "")

	budget := height - len(lines)

	var region string
	if e.form != nil {
		region = m.formView(e.form, budget-m.editorNotesHeight())
	} else {
		region = m.browserView(budget - m.editorNotesHeight())
	}

	lines = append(lines, strings.Split(region, "\n")...)

	if e.confirm != nil {
		lines = append(lines, "", m.st.warning.Render(e.confirm.question))
	}

	if e.err != "" {
		lines = append(lines, "", m.st.err.Render(e.err))
	}

	return window(margin(lines), 0, height)
}

// editorNotesHeight is what the question and the error under the region take.
func (m *model) editorNotesHeight() int {
	n := 0

	if m.editor.confirm != nil {
		n += 2
	}

	if m.editor.err != "" {
		n += 2
	}

	return n
}

// rulesTitle says what is being edited.
func (m *model) rulesTitle() string {
	e := m.editor

	if e.form != nil {
		return m.st.heading.Render(formTitle(e.form))
	}

	auto := m.st.dim.Render("read-only auto-approval ") + m.st.fieldOff.Render("off")
	if e.readOnly {
		auto = m.st.dim.Render("read-only auto-approval ") + m.st.ok.Render("on")
	}

	title := m.st.heading.Render(fmt.Sprintf("Tool rules: %d", len(e.list)))
	if e.loading {
		title += m.st.dim.Render(" · reading…")
	}

	return title + m.st.dim.Render(" · ") + auto
}

// formTitle names the rule the form holds.
func formTitle(f *ruleForm) string {
	if f.creating {
		return "New rule"
	}

	return "Rule " + f.original.ID
}

// browserView is the rule list in the order the rules file holds them,
// windowed to the lines it has.
func (m *model) browserView(budget int) string {
	e := m.editor

	var lines []string

	if len(e.list) == 0 {
		lines = append(lines, m.st.dim.Render("No rules yet; n writes one."))
	}

	idWidth := 0

	for _, r := range e.list {
		idWidth = max(idWidth, ansi.StringWidth(r.ID))
	}

	idWidth = min(idWidth, idWidthCap)

	problems := m.ruleProblemLines()
	lines = append(problems, lines...)

	rows := windowRows(budget, len(e.list), 2+len(e.broken)+len(problems))
	lo, hi := windowAround(e.cursor, len(e.list), rows)

	if lo > 0 {
		lines = append(lines, m.st.dim.Render(fmt.Sprintf("  … %d above", lo)))
	}

	for i := lo; i < hi; i++ {
		marker := "  "
		if i == e.cursor {
			marker = m.st.key.Render("▸ ")
		}

		lines = append(lines, truncate(marker+m.ruleLine(e.list[i], idWidth), m.width-2))
	}

	if hi < len(e.list) {
		lines = append(lines, m.st.dim.Render(fmt.Sprintf("  … %d below", len(e.list)-hi)))
	}

	for _, id := range e.broken {
		lines = append(lines, m.st.err.Render(
			"  "+id+": its match could not be read by this terminal"))
	}

	if e.path != "" {
		lines = append(lines, "", m.st.dim.Render("Kept in "+e.path))
	}

	return strings.Join(lines, "\n")
}

// ruleProblemLines are the rows the daemon does not believe, over the list:
// what is wrong with each, and how it is cleared from a shell, since the
// list below holds only the rules in force and a row nobody believes is not
// one of them.
func (m *model) ruleProblemLines() []string {
	e := m.editor
	if len(e.problems) == 0 {
		return nil
	}

	lines := []string{m.st.warning.Render("Changed outside ladulasd, so no rule allows anything until these are gone:")}

	signs := false

	for _, p := range e.problems {
		text := "  " + p.Text
		if p.Rule != "" {
			text += m.st.dim.Render(" · ladulas rules rm " + p.Rule)
		} else {
			signs = true
		}

		lines = append(lines, truncate(text, m.width-2))
	}

	if signs {
		lines = append(lines, m.st.dim.Render("  The rest clear at the next change to a rule."))
	}

	return append(lines, "")
}

// ruleLine is one rule in the list: what it is called, what it does, what it
// matches, when it runs out, and whether it reaches the editor's request.
func (m *model) ruleLine(r toolrules.Rule, idWidth int) string {
	var b strings.Builder

	b.WriteString(m.st.value.Render(padRight(r.ID, idWidth)))
	b.WriteString(" ")
	b.WriteString(m.effectStyle(r).Render(padRight(ruleEffect(r), effectWidth)))
	b.WriteString(" ")
	b.WriteString(m.st.mono.Render(matchSummary(r.Match)))

	if r.Expires != nil {
		b.WriteString(m.st.dim.Render(
			"  until " + r.Expires.Local().Format("2006-01-02 15:04")))
	}

	if m.editor.matched[r.ID] {
		b.WriteString(m.st.warning.Render("  ← matches this request"))
	}

	return b.String()
}

// ruleEffect is what a rule does, as the list shows it.
func ruleEffect(r toolrules.Rule) string {
	if r.Effect != "" {
		return string(r.Effect)
	}

	return string(r.Class)
}

// effectStyle colours a rule by what it does: a deny is the one that has to be
// found at a glance, since it is the rule that wins whatever the order.
func (m *model) effectStyle(r toolrules.Rule) lipgloss.Style {
	switch r.Effect {
	case toolrules.EffectDeny:
		return m.st.err
	case toolrules.EffectAllow:
		return m.st.ok
	default:
		return m.st.value
	}
}

// matchSummary renders a match as the one line the list shows it on. It is
// not a notation to read a match back from — the form is where a match is
// edited — so it is written to be read.
func matchSummary(match toolrules.Match) string {
	var parts []string

	if match.Kind != "" {
		parts = append(parts, "["+string(match.Kind)+"]")
	}

	switch {
	case match.Server != "" && match.Tool != "":
		parts = append(parts, match.Server+" "+match.Tool)
	case match.Server != "":
		parts = append(parts, match.Server)
	case match.Tool != "":
		parts = append(parts, "tool "+match.Tool)
	}

	if match.Command != "" || len(match.Argv) > 0 {
		line := match.Command
		if line == "" {
			line = "*"
		}

		if len(match.Argv) > 0 {
			line += " " + strings.Join(match.Argv, " ")
		}

		parts = append(parts, line)
	}

	if len(match.ArgvExcludes) > 0 {
		parts = append(parts, "not "+strings.Join(match.ArgvExcludes, " "))
	}

	if match.EnvFile != "" {
		parts = append(parts, "env "+match.EnvFile)
	}

	if len(match.Refs) > 0 {
		parts = append(parts, "refs "+strings.Join(match.Refs, " "))
	}

	for _, path := range sortedPaths(match.Where) {
		parts = append(parts, path+"="+strings.Join(match.Where[path], "|"))
	}

	if len(parts) == 0 {
		return "every request"
	}

	return strings.Join(parts, " ")
}

// formView is the rule being edited, windowed to the lines it has, with the
// match it adds up to and what it would do to the editor's request under it.
func (m *model) formView(f *ruleForm, budget int) string {
	footer := m.formFooterView(f)

	var lines []string

	lo, hi := windowAround(f.cursor, len(f.rows),
		windowRows(budget, len(f.rows), len(footer)+3))

	if lo > 0 {
		lines = append(lines, m.st.dim.Render(fmt.Sprintf("  … %d above", lo)))
	}

	for i := lo; i < hi; i++ {
		lines = append(lines, truncate(m.formRowView(f, i), m.width-2))
	}

	if hi < len(f.rows) {
		lines = append(lines, m.st.dim.Render(fmt.Sprintf("  … %d below", len(f.rows)-hi)))
	}

	lines = append(lines, "")
	lines = append(lines, footer...)

	return strings.Join(lines, "\n")
}

// formRowView is one row of the form: its label, its value, and the input
// itself when the row is being typed into.
func (m *model) formRowView(f *ruleForm, i int) string {
	row := f.rows[i]
	focused := i == f.cursor

	if row.kind == rowHeading {
		return "  " + m.st.heading.Render(row.label)
	}

	marker := "  "
	if focused {
		marker = m.st.key.Render("▸ ")
	}

	indent := ""
	if row.kind == rowItem || row.kind == rowWhere || row.kind == rowWhereValue {
		indent = "  "
	}

	label := m.st.label.Render(padRight(indent+row.label, formLabelWidth))

	if focused && f.input != nil {
		return marker + label + " " + f.input.View()
	}

	return marker + label + " " + m.formValueView(row, focused)
}

// formValueView is a row's value: an unset field says so rather than showing
// blank space, and the focused choice says which way it moves.
func (m *model) formValueView(row formRow, focused bool) string {
	if row.kind == rowChoice && focused {
		text := row.text
		if text == "" {
			text = emptyValue
		}

		return m.st.fieldOn.Render("‹ " + text + " ›")
	}

	if row.text == "" {
		return m.st.dim.Render(emptyValue)
	}

	if focused {
		return m.st.selected.Render(row.text)
	}

	return m.st.value.Render(row.text)
}

// formFooterView is what the form adds up to: the match it makes, what it
// would do to the editor's request, the line explaining the focused row, and
// whatever the last save would not accept.
//
// The request is there because a rule is written to answer one, and a rule
// that does not in fact match the request in front of somebody is the mistake
// this editor exists to catch. The check is the daemon's, made with the same
// matcher that will decide the next request like it.
func (m *model) formFooterView(f *ruleForm) []string {
	label := func(text string) string {
		return m.st.label.Render(padRight("  "+text, formLabelWidth+2)) + " "
	}

	var lines []string

	match, err := f.match()

	switch {
	case err != nil:
		lines = append(lines, label("matches")+m.st.warning.Render(sentenceOf(err.Error())))
	case match.IsZero():
		// A match with no condition matches every request, which is never
		// what somebody meant and is refused on save. Saying so while it is
		// being written is cheaper than saying so after.
		lines = append(lines, label("matches")+m.st.warning.Render("every request, which is refused"))
	default:
		lines = append(lines, label("matches")+m.st.mono.Render(matchSummary(match)))

		if line := m.requestCheckLine(f); line != "" {
			lines = append(lines, label("this request")+line)
		}
	}

	if row, ok := f.row(); ok && row.help != "" {
		lines = append(lines, "  "+m.st.dim.Render(truncate(sentenceOf(strings.TrimSuffix(row.help, ".")), m.width-4)))
	}

	if f.err != "" {
		lines = append(lines, "  "+m.st.err.Render(f.err))
	}

	return lines
}

// requestCheckLine says whether the rule as it stands reaches the editor's
// request, by the daemon's last answer, and nothing when there is no request.
func (m *model) requestCheckLine(f *ruleForm) string {
	if m.editor.request == "" {
		return ""
	}

	switch {
	case !f.checked:
		return m.st.dim.Render("checking…")
	case f.checkProblem != "":
		return m.st.warning.Render(f.checkProblem)
	case f.checkMatches:
		return m.st.ok.Render("matches " + m.editor.subject)
	default:
		return m.st.dim.Render("does not match " + m.editor.subject)
	}
}

// rulesKeys is the key line while the editor is open. It changes with what
// the keys are acting on, because the editor's keys do: d deletes a rule in
// the list and an argument in the form, and nothing acts on a row that is
// being typed into.
func (m *model) rulesKeys() string {
	e := m.editor

	join := func(parts ...string) string {
		return " " + strings.Join(parts, m.st.dim.Render(" · "))
	}

	k := func(key, what string) string {
		return m.st.key.Render(key) + " " + what
	}

	var line string

	switch {
	case e.confirm != nil:
		line = join(k("y", "yes"), "any other key keeps things as they are")
	case e.form == nil:
		line = join(k("enter", "edit"), k("n", "new"), k("c", "copy"),
			k("d", "delete"), k("o", "read-only auto-approval"),
			k("r", "re-read"), k("esc", "back"))
	case e.form.input != nil:
		line = join(k("enter", "accept"), k("esc", "leave it as it was"), k("ctrl+s", "save"))
	default:
		row, _ := e.form.row()

		parts := []string{k("↑ ↓", "move")}

		switch row.kind {
		case rowChoice:
			parts = append(parts, k("← →", "change"))
		case rowList:
			parts = append(parts, k("enter", "add"))
		case rowItem, rowWhere, rowWhereValue:
			parts = append(parts, k("enter", "type"), k("a", "add"),
				k("x", "remove"), k("J K", "move it"))
		case rowHeading, rowText:
			parts = append(parts, k("enter", "type"))
		}

		parts = append(parts, k("ctrl+s", "save"), k("esc", "back"))
		line = join(parts...)
	}

	return m.status0(line)
}

// windowRows is how many lines a list may take out of the budget it has, once
// whatever sits under it has had its own.
func windowRows(budget, count, fixed int) int {
	if budget <= 0 {
		return count
	}

	return max(budget-fixed, 1)
}

// windowAround is the window of a list that fits in rows lines and holds the
// selected element.
func windowAround(selected, count, rows int) (int, int) {
	if count <= rows {
		return 0, count
	}

	lo := selected - rows/2
	lo = min(max(lo, 0), count-rows)

	return lo, lo + rows
}

// padRight right-pads a label to a column width, leaving anything longer
// alone: the whole line is cut at the terminal's edge anyway, and a truncated
// id is worse than a column that does not line up.
func padRight(s string, width int) string {
	w := ansi.StringWidth(s)
	if w >= width {
		return s
	}

	return s + strings.Repeat(" ", width-w)
}
