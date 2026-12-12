package tui

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/internal/toolrules"
)

// The credential screens: the tool rules (decision BC) as a list and a form,
// carried over from docat's rule editor (internal/tui/ruleedit.go there;
// github.com/ttab/docat, MIT, TT Nyhetsbyrån AB, notice in NOTICE) and
// pointed at the control socket instead of at a rules file docat owned.
//
// What changed on the way is where the rules live. docat's editor wrote
// rules.json itself and checked a rule against the request in its own memory;
// here the daemon owns the rules database, so every list, save and delete is a call,
// and the live check — "does the rule I am writing match the request in front
// of me" — is ToolRules with a candidate, asked again after every change to
// the form. docat's "session" expiry, a rule that lived as long as its TUI, is
// not carried: the rules here belong to ladulasd, which outlives any terminal.

// The rule editor's own notions of empty and of time.
const (
	// emptyValue is what an unset field is shown as. An empty field is not a
	// condition, which is not the same as a condition on the empty string,
	// so it is worth a mark of its own rather than blank space.
	emptyValue = "—"
)

// expiryLayouts are the absolute times the expiry field accepts, tried in
// order. Anything else is read as a duration from now.
var expiryLayouts = []string{
	time.RFC3339,
	"2006-01-02 15:04:05",
	"2006-01-02 15:04",
}

// The messages the editor's calls come back as.
type (
	// rulesListMsg is the rule list as the daemon holds it, after a read,
	// a save, a delete or a toggle. note is what to say about it once it
	// has arrived, and form says to open the proposal in the form.
	rulesListMsg struct {
		rules frontend.ToolRules
		err   error
		note  string
		// closeForm closes the form once the save behind it went through.
		closeForm bool
		// propose opens the proposed rule in the form.
		propose bool
	}
	// ruleCheckMsg is the live check of the rule in the form against the
	// request the editor was opened over.
	ruleCheckMsg struct {
		seq   int
		rules frontend.ToolRules
		err   error
	}
)

// ruleEditor is what `e` opens: the tool rules the engine decides against,
// and a form over the one being edited.
//
// It is a mode rather than a prompt. A prompt asks one question about the
// request in front of somebody; the editor is the whole rule set, which
// outlives every request on the pile, so it takes the screen the card was
// using and hands it back when it closes.
type ruleEditor struct {
	// list is the ruleset as it was last read, in evaluation order.
	list   []toolrules.Rule
	cursor int
	// broken is a rule the daemon sent whose match would not parse here,
	// which is a version skew between this terminal and the daemon rather
	// than anything somebody can fix in the list.
	broken []string

	path     string
	readOnly bool
	// problems are the rows the daemon does not believe (decision BP);
	// while there are any, no rule allows anything.
	problems []frontend.RuleProblem

	// request is the tool request the editor was opened over, or empty. The
	// rules matching it are marked in the list, and the form checks the rule
	// being written against it.
	request string
	subject string
	matched map[string]bool
	// proposed is the rule "always allow this" would save for the request,
	// which is what a new rule starts from when there is one.
	proposed *toolrules.Rule

	// loading is a call in flight; the keys that would start a second one
	// wait for it.
	loading bool

	// form is the rule being edited, nil while the list has the keys.
	form *ruleForm

	// confirm is the yes/no question in front of an act that cannot be taken
	// back: deleting a rule, or leaving a form with unsaved changes.
	confirm *editorConfirm

	// err is what went wrong last, shown in the editor: somebody is looking
	// at the thing that failed.
	err string

	// back is the screen the editor closes onto: the card, or the Tools
	// page it was opened from.
	back mode
}

// editorConfirm is a yes/no question and what to do when the answer is yes.
type editorConfirm struct {
	question string
	act      confirmAct
}

// confirmAct is what a confirmed question does.
type confirmAct int

// The acts the editor asks about.
const (
	// confirmDelete deletes the rule the list has selected.
	confirmDelete confirmAct = iota
	// confirmDiscard leaves a form whose changes were not saved.
	confirmDiscard
)

// field names a place in the rule the form edits.
type field int

// The places the form edits. The order is the order they are shown in.
const (
	fieldNone field = iota
	fieldRuleID
	fieldEffect
	fieldClass
	fieldReason
	fieldExpires
	fieldKind
	fieldCommand
	fieldServer
	fieldTool
	fieldEnvFile
	fieldArgv
	fieldExcludes
	fieldRefs
	fieldWhere
)

// rowKind is how a row of the form behaves under the keys.
type rowKind int

// The kinds of row the form is built from.
const (
	// rowHeading is a section title, which the cursor skips.
	rowHeading rowKind = iota
	// rowText is a scalar somebody types.
	rowText
	// rowChoice is a scalar chosen from a closed set.
	rowChoice
	// rowList is a list field itself: it shows how many elements it has and
	// adds one.
	rowList
	// rowItem is one element of a list.
	rowItem
	// rowWhere is the path of one where condition.
	rowWhere
	// rowWhereValue is one glob of one where condition.
	rowWhereValue
)

// formRow is one line of the form, and everything the keys need to act on it.
// The rows are rebuilt from the form's values after every change, so a row is
// only ever read within the keystroke that found it.
type formRow struct {
	kind  rowKind
	field field

	// entry is which element of a list field, or which where condition, the
	// row is. value is which glob of that condition.
	entry int
	value int

	label string
	// text is the value as it is stored, not as it is shown: the view
	// decides what an empty field looks like.
	text string
	// options are what a choice row cycles through, the current value
	// included.
	options []string
	// help is the one line under the form explaining what the focused row
	// does. Every row has one: the fields here are the ones that decide what
	// is run without anybody being asked again.
	help string
}

// focusable reports whether the cursor stops on the row.
func (r formRow) focusable() bool {
	return r.kind != rowHeading
}

// whereCondition is one where condition as the form edits it. A map has no
// order to show, so the conditions are a list until the rule is saved.
type whereCondition struct {
	path   string
	values []string
}

// ruleForm is one rule, in the shape the form edits it in: every field a
// string or a list of them, so that a half-written rule is a state the form
// can hold. It becomes a [toolrules.Rule] once, on save, which is where it is
// parsed and validated.
type ruleForm struct {
	// original is the rule as the form opened it, so that a rename can take
	// the old one away and a title can say what is being replaced.
	original toolrules.Rule
	// creating is whether this rule is new, which is the difference between
	// deliberately replacing a rule by id and colliding with one.
	creating bool

	id      string
	effect  string
	class   string
	reason  string
	expires string

	kind     string
	command  string
	server   string
	tool     string
	envFile  string
	argv     []string
	excludes []string
	refs     []string
	where    []whereCondition

	rows   []formRow
	cursor int

	// input is the row being typed into, nil while the keys move between
	// rows instead of into one.
	input *textinput.Model

	// dirty is whether anything was changed, which is what makes leaving the
	// form a question rather than a keystroke.
	dirty bool
	// err is the last save that would not go through, shown above the keys
	// until the next one.
	err string

	// checkSeq numbers the live checks, so that an answer to an older
	// version of the rule is not drawn over the newer one's.
	checkSeq int
	// checked is the daemon's answer to the latest check: whether the rule
	// matches the request, or why it is not a rule at all.
	checked      bool
	checkMatches bool
	checkProblem string
}

// newRuleForm opens a rule in the form.
func newRuleForm(r toolrules.Rule, creating bool) *ruleForm {
	f := &ruleForm{
		original: r,
		creating: creating,

		id:     r.ID,
		effect: string(r.Effect),
		class:  string(r.Class),
		reason: r.Reason,

		kind:     string(r.Match.Kind),
		command:  r.Match.Command,
		server:   r.Match.Server,
		tool:     r.Match.Tool,
		envFile:  r.Match.EnvFile,
		argv:     slices.Clone(r.Match.Argv),
		excludes: slices.Clone(r.Match.ArgvExcludes),
		refs:     slices.Clone(r.Match.Refs),
	}

	if r.Expires != nil {
		f.expires = r.Expires.Local().Format(expiryLayouts[1])
	}

	for _, path := range sortedPaths(r.Match.Where) {
		f.where = append(f.where, whereCondition{
			path:   path,
			values: slices.Clone(r.Match.Where[path]),
		})
	}

	f.build()

	return f
}

// sortedPaths is the where conditions in a stable order, since a map has none
// and a form that reshuffled its rows between openings would be unusable.
func sortedPaths(where map[string]toolrules.Values) []string {
	paths := make([]string, 0, len(where))

	for path := range where {
		paths = append(paths, path)
	}

	slices.Sort(paths)

	return paths
}

// build lays the form's values out as rows and keeps the cursor on a row that
// still exists. It runs after every change, so nothing else has to think
// about which row moved where.
func (f *ruleForm) build() {
	rows := []formRow{
		{
			kind: rowText, field: fieldRuleID, label: "id", text: f.id,
			help: "the rule's name. Saving over the id of another rule replaces it.",
		},
		{
			kind: rowChoice, field: fieldEffect, label: "effect", text: f.effect,
			options: choiceOptions(f.effect, []string{"", "allow", "deny"}),
			help: "what the rule decides. Deny wins over allow whatever the order, " +
				"and a rule that decides cannot also classify.",
		},
		{
			kind: rowChoice, field: fieldClass, label: "class", text: f.class,
			options: choiceOptions(f.class,
				[]string{"", string(toolrules.ClassReadOnly)}),
			help: "what the rule says the request is, deciding nothing on its own. " +
				"A read-only request is approved only while read-only auto-approval is on.",
		},
		{
			kind: rowText, field: fieldReason, label: "reason", text: f.reason,
			help: "what a deny tells the agent, and what the list shows next to the rule.",
		},
		{
			kind: rowText, field: fieldExpires, label: "expires", text: f.expires,
			help: "empty never expires. A duration (45m, 2h) is counted from now, " +
				"and 2026-09-08 17:00 is an absolute time.",
		},
		{kind: rowHeading, label: "match"},
		{
			kind: rowChoice, field: fieldKind, label: "kind", text: f.kind,
			options: choiceOptions(f.kind, matchKinds()),
			help: "the kind of request the rule may reach. Empty reads the match as " +
				"narrowly as its fields allow: a command line alone is a rule about runs, " +
				"not about the secrets resolved for them.",
		},
		{
			kind: rowText, field: fieldCommand, label: "command", text: f.command,
			help: "a glob over a published command name, for runs and secret resolutions.",
		},
		{
			kind: rowText, field: fieldServer, label: "server", text: f.server,
			help: "a glob over a published MCP server name, as it is called in mcp.json.",
		},
		{
			kind: rowText, field: fieldTool, label: "tool", text: f.tool,
			help: "a glob over a tool name. A name is a condition, so this never " +
				"matches a request that names no tool.",
		},
		{
			kind: rowText, field: fieldEnvFile, label: "envfile", text: f.envFile,
			help: "a glob over the env file path as the requester gave it. Naming it, or " +
				"naming refs, is what makes a rule a rule about secret resolution.",
		},
	}

	rows = append(rows, f.listRows(fieldArgv, "argv", f.argv,
		"matched token by token against the whole command line. Each token is a glob "+
			"over one argument; "+toolrules.ArgvRest+" matches the rest and may only come last.")...)

	rows = append(rows, f.listRows(fieldExcludes, "argv excludes", f.excludes,
		"globs that stop the rule matching: if any argument matches any of them the "+
			"rule does not apply. This is what makes a read-only gh api expressible.")...)

	rows = append(rows, f.listRows(fieldRefs, "refs", f.refs,
		"globs over the secret references the env file holds. Every one of the "+
			"request's references has to be covered, so a file that grew one asks again.")...)

	rows = append(rows, f.whereRows()...)

	f.rows = rows

	f.clamp()
}

// listRows renders one list field: the field itself, which says how many
// elements it has and adds one, and a row per element.
func (f *ruleForm) listRows(id field, label string, values []string, help string) []formRow {
	rows := []formRow{{
		kind: rowList, field: id, entry: -1, value: -1,
		label: label, text: listText(values),
		help: help + " Enter adds one.",
	}}

	for i, value := range values {
		rows = append(rows, formRow{
			kind: rowItem, field: id, entry: i,
			label: strconv.Itoa(i + 1), text: value,
			help: help,
		})
	}

	return rows
}

// whereRows renders the where conditions: the field itself, then a row per
// condition path with a row per glob under it.
func (f *ruleForm) whereRows() []formRow {
	const help = "a condition on the request's own JSON. The path is dotted, " +
		"arguments.operation addresses a tool call's arguments, and the value is a glob. " +
		"All conditions have to hold."

	rows := []formRow{{
		kind: rowList, field: fieldWhere, entry: -1, value: -1,
		label: "where", text: conditionText(f.where),
		help: help + " Enter adds one.",
	}}

	for i, c := range f.where {
		rows = append(rows, formRow{
			kind: rowWhere, field: fieldWhere, entry: i, value: -1,
			label: "path", text: c.path,
			help: help + " Enter edits the path, a adds a value, x removes the condition.",
		})

		for j, value := range c.values {
			rows = append(rows, formRow{
				kind: rowWhereValue, field: fieldWhere, entry: i, value: j,
				label: "is", text: value,
				help: help + " A value matching any of the globs satisfies the condition.",
			})
		}
	}

	return rows
}

// listText says how many elements a list field holds, since the elements are
// on their own rows.
func listText(values []string) string {
	switch len(values) {
	case 0:
		return ""
	case 1:
		return "1 entry"
	default:
		return fmt.Sprintf("%d entries", len(values))
	}
}

// conditionText says how many where conditions there are.
func conditionText(where []whereCondition) string {
	switch len(where) {
	case 0:
		return ""
	case 1:
		return "1 condition"
	default:
		return fmt.Sprintf("%d conditions", len(where))
	}
}

// choiceOptions are what a choice row cycles through: the closed set the
// field knows, plus whatever the rule already held, so that a class or a kind
// this terminal does not know survives being opened in the form rather than
// being silently rewritten.
func choiceOptions(current string, known []string) []string {
	if slices.Contains(known, current) {
		return known
	}

	return append(known, current)
}

// matchKinds are the request kinds a rule may name, as the form offers them.
func matchKinds() []string {
	kinds := make([]string, 0, len(toolrules.MatchKinds)+1)
	kinds = append(kinds, "")

	for _, k := range toolrules.MatchKinds {
		kinds = append(kinds, string(k))
	}

	return kinds
}

// clamp keeps the cursor on a row that exists and that the cursor may stop on.
func (f *ruleForm) clamp() {
	if len(f.rows) == 0 {
		f.cursor = 0

		return
	}

	f.cursor = min(max(f.cursor, 0), len(f.rows)-1)

	if f.rows[f.cursor].focusable() {
		return
	}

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

// row is the focused row.
func (f *ruleForm) row() (formRow, bool) {
	if f.cursor < 0 || f.cursor >= len(f.rows) {
		return formRow{}, false
	}

	return f.rows[f.cursor], true
}

// move walks the cursor over the focusable rows.
func (f *ruleForm) move(delta int) {
	for i := f.cursor + delta; i >= 0 && i < len(f.rows); i += delta {
		if f.rows[i].focusable() {
			f.cursor = i

			return
		}
	}
}

// set writes a typed value back into the form.
func (f *ruleForm) set(r formRow, value string) {
	f.dirty = true

	switch r.kind {
	case rowItem:
		f.setItem(r.field, r.entry, value)
	case rowWhere:
		if r.entry < len(f.where) {
			f.where[r.entry].path = value
		}
	case rowWhereValue:
		if r.entry < len(f.where) && r.value < len(f.where[r.entry].values) {
			f.where[r.entry].values[r.value] = value
		}
	case rowHeading, rowText, rowChoice, rowList:
		f.setScalar(r.field, value)
	}

	f.build()
}

// setScalar writes one of the rule's scalar fields.
func (f *ruleForm) setScalar(id field, value string) {
	switch id {
	case fieldRuleID:
		f.id = value
	case fieldReason:
		f.reason = value
	case fieldExpires:
		f.expires = value
	case fieldCommand:
		f.command = value
	case fieldServer:
		f.server = value
	case fieldTool:
		f.tool = value
	case fieldEnvFile:
		f.envFile = value
	case fieldEffect:
		f.effect = value

		if value != "" {
			f.class = ""
		}
	case fieldClass:
		f.class = value

		if value != "" {
			f.effect = ""
		}
	case fieldKind:
		f.kind = value
	case fieldNone, fieldArgv, fieldExcludes, fieldRefs, fieldWhere:
		// Not a scalar.
	}
}

// setItem writes one element of a list field.
func (f *ruleForm) setItem(id field, i int, value string) {
	list := f.list(id)
	if list == nil || i >= len(*list) {
		return
	}

	(*list)[i] = value
}

// list is the list field the row belongs to, addressable so that the keys can
// add to it and take from it.
func (f *ruleForm) list(id field) *[]string {
	switch id {
	case fieldArgv:
		return &f.argv
	case fieldExcludes:
		return &f.excludes
	case fieldRefs:
		return &f.refs
	case fieldNone, fieldRuleID, fieldEffect, fieldClass, fieldReason,
		fieldExpires, fieldKind, fieldCommand, fieldServer, fieldTool,
		fieldEnvFile, fieldWhere:
		return nil
	}

	return nil
}

// cycle moves a choice row to the next or previous option.
func (f *ruleForm) cycle(r formRow, delta int) {
	if len(r.options) == 0 {
		return
	}

	at := max(slices.Index(r.options, r.text), 0)
	next := (at + delta + len(r.options)) % len(r.options)

	f.set(r, r.options[next])
}

// add puts an empty element after the focused one and moves onto it, so that
// adding and typing is one movement. On a list field itself it appends, and
// on a where condition it adds a glob to that condition.
func (f *ruleForm) add(r formRow) {
	var entry, value int

	switch r.kind {
	case rowList:
		entry, value = f.appendTo(r.field)
	case rowItem:
		list := f.list(r.field)
		if list == nil {
			return
		}

		*list = slices.Insert(*list, min(r.entry+1, len(*list)), "")
		entry, value = r.entry+1, 0
	case rowWhere, rowWhereValue:
		if r.entry >= len(f.where) {
			return
		}

		at := len(f.where[r.entry].values)
		if r.kind == rowWhereValue {
			at = min(r.value+1, at)
		}

		f.where[r.entry].values = slices.Insert(f.where[r.entry].values, at, "")
		entry, value = r.entry, at
	case rowHeading, rowText, rowChoice:
		return
	}

	f.dirty = true

	f.build()
	f.focusOn(r.field, entry, value)
}

// appendTo adds an element to the end of a list field and returns where it
// landed. A new where condition starts with one empty glob, since a condition
// with no value can never be satisfied.
func (f *ruleForm) appendTo(id field) (int, int) {
	if id == fieldWhere {
		f.where = append(f.where, whereCondition{values: []string{""}})

		return len(f.where) - 1, -1
	}

	list := f.list(id)
	if list == nil {
		return -1, -1
	}

	*list = append(*list, "")

	return len(*list) - 1, 0
}

// focusOn puts the cursor on one element of one field, which is where an add
// and a move leave it.
func (f *ruleForm) focusOn(id field, entry, value int) {
	for i, row := range f.rows {
		if row.focusable() && row.field == id &&
			row.entry == entry && row.value == value {
			f.cursor = i

			break
		}
	}

	f.clamp()
}

// remove takes the focused element out. On a where condition's path it takes
// the whole condition, since a condition without a path is not one.
func (f *ruleForm) remove(r formRow) {
	switch r.kind {
	case rowItem:
		if list := f.list(r.field); list != nil && r.entry < len(*list) {
			*list = slices.Delete(*list, r.entry, r.entry+1)
		}
	case rowWhere:
		if r.entry < len(f.where) {
			f.where = slices.Delete(f.where, r.entry, r.entry+1)
		}
	case rowWhereValue:
		if r.entry < len(f.where) && r.value < len(f.where[r.entry].values) {
			f.where[r.entry].values = slices.Delete(
				f.where[r.entry].values, r.value, r.value+1)
		}
	case rowHeading, rowText, rowChoice, rowList:
		return
	}

	f.dirty = true

	f.build()
}

// shift moves the focused element within its list and keeps the cursor on it.
// Order is the whole of argv matching, so moving an element is worth a key of
// its own rather than retyping two rows.
func (f *ruleForm) shift(r formRow, delta int) {
	entry, value := r.entry+delta, r.value

	switch r.kind {
	case rowItem:
		list := f.list(r.field)
		if list == nil || !swap(*list, r.entry, entry) {
			return
		}
	case rowWhere:
		if !swap(f.where, r.entry, entry) {
			return
		}
	case rowWhereValue:
		entry, value = r.entry, r.value+delta

		if r.entry >= len(f.where) ||
			!swap(f.where[r.entry].values, r.value, value) {
			return
		}
	case rowHeading, rowText, rowChoice, rowList:
		return
	}

	f.dirty = true

	f.build()
	f.focusOn(r.field, entry, value)
}

// swap exchanges two elements, and reports whether both were there.
func swap[T any](values []T, i, j int) bool {
	if i < 0 || j < 0 || i >= len(values) || j >= len(values) {
		return false
	}

	values[i], values[j] = values[j], values[i]

	return true
}

// match is the form's condition, parsed. The form shows it while it is being
// written, so it is built without the rest of the rule: a match is worth
// showing long before the rule around it is one that would save.
func (f *ruleForm) match() (toolrules.Match, error) {
	m := toolrules.Match{
		Kind:    toolrules.Kind(strings.TrimSpace(f.kind)),
		Command: strings.TrimSpace(f.command),
		Server:  strings.TrimSpace(f.server),
		Tool:    strings.TrimSpace(f.tool),
		EnvFile: strings.TrimSpace(f.envFile),
	}

	var err error

	if m.Argv, err = patternList("argv", f.argv); err != nil {
		return toolrules.Match{}, err
	}

	if m.ArgvExcludes, err = patternList("argv excludes", f.excludes); err != nil {
		return toolrules.Match{}, err
	}

	if m.Refs, err = patternList("refs", f.refs); err != nil {
		return toolrules.Match{}, err
	}

	if m.Where, err = f.whereMap(); err != nil {
		return toolrules.Match{}, err
	}

	if err := m.ValidatePatterns(); err != nil {
		return toolrules.Match{}, fmt.Errorf("check the patterns: %w", err)
	}

	return m, nil
}

// rule is the form as a rule, parsed and validated.
func (f *ruleForm) rule(now time.Time) (toolrules.Rule, error) {
	r := toolrules.Rule{
		ID:     strings.TrimSpace(f.id),
		Class:  toolrules.Class(strings.TrimSpace(f.class)),
		Effect: toolrules.Effect(strings.TrimSpace(f.effect)),
		Reason: strings.TrimSpace(f.reason),
	}

	match, err := f.match()
	if err != nil {
		return toolrules.Rule{}, err
	}

	r.Match = match

	expires, err := parseExpiry(strings.TrimSpace(f.expires), now)
	if err != nil {
		return toolrules.Rule{}, err
	}

	r.Expires = expires

	if err := r.Validate(); err != nil {
		return toolrules.Rule{}, fmt.Errorf("check the rule: %w", err)
	}

	return r, nil
}

// patternList trims a list field and refuses an empty element rather than
// dropping it: an empty glob matches the empty string alone, so it is never
// what somebody meant, and a row silently thrown away is worse than being
// told which one.
func patternList(label string, values []string) ([]string, error) {
	if len(values) == 0 {
		return nil, nil
	}

	out := make([]string, 0, len(values))

	for i, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			return nil, fmt.Errorf("%s %d is empty", label, i+1)
		}

		out = append(out, value)
	}

	return out, nil
}

// whereMap is the conditions as the rule holds them. A condition with no
// path, no values, or a path another condition already claims is refused: a
// condition with no value can never be satisfied, and two conditions on one
// path would silently become whichever was written last.
func (f *ruleForm) whereMap() (map[string]toolrules.Values, error) {
	if len(f.where) == 0 {
		return nil, nil
	}

	where := make(map[string]toolrules.Values, len(f.where))

	for i, c := range f.where {
		path := strings.TrimSpace(c.path)
		if path == "" {
			return nil, fmt.Errorf("where condition %d has no path", i+1)
		}

		if _, taken := where[path]; taken {
			return nil, fmt.Errorf("there is more than one where condition on %s", path)
		}

		values, err := patternList("the values of where "+path, c.values)
		if err != nil {
			return nil, err
		}

		if len(values) == 0 {
			return nil, fmt.Errorf("where %s has no value, so nothing can satisfy it", path)
		}

		where[path] = values
	}

	return where, nil
}

// parseExpiry reads the expiry field: empty never expires, a duration is
// counted from now, and everything else is an absolute time.
func parseExpiry(value string, now time.Time) (*time.Time, error) {
	if value == "" {
		return nil, nil
	}

	if d, err := time.ParseDuration(value); err == nil {
		if d <= 0 {
			return nil, fmt.Errorf("%q has already passed", value)
		}

		at := now.Add(d)

		return &at, nil
	}

	for _, layout := range expiryLayouts {
		at, err := time.ParseInLocation(layout, value, time.Local)
		if err != nil {
			continue
		}

		return &at, nil
	}

	return nil, fmt.Errorf(
		"%q is neither a duration (45m, 2h) nor a time (2026-09-08 17:00)", value)
}

// ruleOfWire is a rule as the daemon sent it, with its match parsed back out
// of the JSON the wire carries it as.
func ruleOfWire(wire frontend.ToolRule) (toolrules.Rule, error) {
	r := toolrules.Rule{
		ID:      wire.ID,
		Class:   toolrules.Class(wire.Class),
		Effect:  toolrules.Effect(wire.Effect),
		Reason:  wire.Reason,
		Expires: wire.Expires,
	}

	if wire.Match != "" {
		if err := json.Unmarshal([]byte(wire.Match), &r.Match); err != nil {
			return toolrules.Rule{}, fmt.Errorf("read the match of %s: %w", wire.ID, err)
		}
	}

	return r, nil
}

// wireOfRule is a rule as the daemon takes it.
func wireOfRule(r toolrules.Rule) (frontend.ToolRule, error) {
	match, err := json.Marshal(r.Match)
	if err != nil {
		return frontend.ToolRule{}, fmt.Errorf("encode the match: %w", err)
	}

	return frontend.ToolRule{
		ID:      r.ID,
		Match:   string(match),
		Class:   string(r.Class),
		Effect:  string(r.Effect),
		Reason:  r.Reason,
		Expires: r.Expires,
	}, nil
}

// openRules is `e`: the rule editor, over the rules the engine decides
// against right now, and over the request on the card when it is one a rule
// can answer.
func (m *model) openRules() tea.Cmd {
	if m.rules == nil {
		m.complain("This terminal has no way to reach the rules.")

		return nil
	}

	e := &ruleEditor{loading: true}

	if item := m.current(); item != nil && isToolKind(item.view.Kind) {
		e.request = item.id
		e.subject = item.view.Title
	}

	m.editor = e
	m.mode = modeRules

	return m.listRules("", false)
}

// listRules reads the rules again, checked against the editor's request.
func (m *model) listRules(note string, propose bool) tea.Cmd {
	request := m.editor.request
	m.editor.loading = true

	return func() tea.Msg {
		rules, err := m.rules.ToolRules(request, nil)

		return rulesListMsg{rules: rules, err: err, note: note, propose: propose}
	}
}

// listed takes a rule list the daemon sent, whichever call it came back from.
func (m *model) listed(msg rulesListMsg) tea.Cmd {
	e := m.editor
	if e == nil {
		return nil
	}

	e.loading = false

	if msg.err != nil {
		if e.request != "" && strings.Contains(msg.err.Error(), "no longer waiting") {
			// The request was settled while the editor was open: the rules
			// are still worth editing without it.
			e.request = ""
			e.subject = ""

			return m.listRules(msg.note, false)
		}

		target := &e.err
		if e.form != nil {
			target = &e.form.err
		}

		*target = msg.err.Error()

		return nil
	}

	e.err = ""
	e.path = msg.rules.Path
	e.readOnly = msg.rules.ReadOnlyAutoApprove
	e.problems = msg.rules.Problems
	e.list = e.list[:0]
	e.broken = e.broken[:0]
	e.matched = map[string]bool{}

	for _, id := range msg.rules.Matched {
		e.matched[id] = true
	}

	for _, wire := range msg.rules.Rules {
		r, err := ruleOfWire(wire)
		if err != nil {
			e.broken = append(e.broken, wire.ID)

			continue
		}

		e.list = append(e.list, r)
	}

	e.proposed = nil

	if msg.rules.Proposed != nil {
		if r, err := ruleOfWire(*msg.rules.Proposed); err == nil {
			e.proposed = &r
		}
	}

	e.cursor = min(max(e.cursor, 0), max(len(e.list)-1, 0))

	if msg.closeForm {
		e.form = nil
	}

	if msg.note != "" {
		m.say(msg.note)
	}

	if msg.propose && e.proposed != nil {
		e.form = newRuleForm(*e.proposed, true)

		return m.checkForm()
	}

	return nil
}

// checkForm asks the daemon whether the rule in the form, as it stands,
// matches the editor's request. Nothing is asked while the rule will not
// even parse: the form says why itself.
func (m *model) checkForm() tea.Cmd {
	e := m.editor
	if e == nil || e.form == nil || e.request == "" {
		return nil
	}

	f := e.form
	f.checkSeq++
	f.checked = false

	r, err := f.rule(m.now)
	if err != nil {
		return nil
	}

	candidate, err := wireOfRule(r)
	if err != nil {
		return nil
	}

	seq := f.checkSeq
	request := e.request

	return func() tea.Msg {
		rules, err := m.rules.ToolRules(request, &candidate)

		return ruleCheckMsg{seq: seq, rules: rules, err: err}
	}
}

// formChecked draws the live check's answer, if it is still about the rule
// in the form.
func (m *model) formChecked(msg ruleCheckMsg) {
	e := m.editor
	if e == nil || e.form == nil || msg.seq != e.form.checkSeq {
		return
	}

	f := e.form
	f.checked = true

	if msg.err != nil {
		f.checkMatches = false
		f.checkProblem = msg.err.Error()

		return
	}

	f.checkMatches = msg.rules.CandidateMatches
	f.checkProblem = msg.rules.CandidateProblem
}

// selectedRule is the rule the list has selected.
func (e *ruleEditor) selectedRule() (toolrules.Rule, bool) {
	if e.cursor < 0 || e.cursor >= len(e.list) {
		return toolrules.Rule{}, false
	}

	return e.list[e.cursor], true
}

// rulesKey is the key handling of the rule editor. It is a mode of its own:
// while it is open the card's keys are not live, so that d deletes a rule
// rather than denying a request.
func (m *model) rulesKey(msg tea.KeyPressMsg, key string) (tea.Model, tea.Cmd) {
	e := m.editor

	switch {
	case e.confirm != nil:
		return m, m.confirmKey(key)
	case e.form != nil:
		return m, m.formKey(msg, key)
	default:
		return m, m.browserKey(key)
	}
}

// confirmKey answers the yes/no question in front of an act that cannot be
// taken back. Anything but yes keeps things as they are.
func (m *model) confirmKey(key string) tea.Cmd {
	e := m.editor
	act := e.confirm.act
	e.confirm = nil

	if key != "y" {
		return nil
	}

	switch act {
	case confirmDelete:
		return m.deleteSelectedRule()
	case confirmDiscard:
		e.form = nil
		e.err = ""
	}

	return nil
}

// closeRules hands the screen back to whatever it was opened over.
func (m *model) closeRules() {
	back := m.editor.back
	m.editor = nil
	m.mode = back
}

// openRulesFrom is the rule editor opened from a Tools page, over no
// request: a server's or a command's rules one key away, as the window's
// pages have them one link away.
func (m *model) openRulesFrom(back mode) tea.Cmd {
	if m.rules == nil {
		m.complain("This terminal has no way to reach the rules.")

		return nil
	}

	m.editor = &ruleEditor{loading: true, back: back}
	m.mode = modeRules

	return m.listRules("", false)
}

// browserKey is the key handling of the rule list.
func (m *model) browserKey(key string) tea.Cmd {
	e := m.editor

	switch key {
	case "esc", "e", "q":
		m.closeRules()
	case "up", "k":
		e.cursor = max(e.cursor-1, 0)
	case "down", "j":
		e.cursor = min(e.cursor+1, max(len(e.list)-1, 0))
	case "enter":
		return m.editSelectedRule()
	case "n":
		return m.newRule()
	case "c":
		return m.copySelectedRule()
	case "d", "x":
		m.askToDelete()
	case "r":
		if !e.loading {
			return m.listRules("", false)
		}
	case "o":
		if !e.loading {
			return m.toggleReadOnly()
		}
	}

	return nil
}

// editSelectedRule opens the selected rule in the form.
func (m *model) editSelectedRule() tea.Cmd {
	e := m.editor

	r, ok := e.selectedRule()
	if !ok {
		e.err = "There is no rule to edit."

		return nil
	}

	e.err = ""
	e.form = newRuleForm(r, false)

	return m.checkForm()
}

// newRule opens a form. Over a request it starts from the rule "always allow
// this" would save, which is the rule somebody opening the editor from a card
// was most likely about to write a narrower or a broader version of; with no
// request it starts empty.
func (m *model) newRule() tea.Cmd {
	e := m.editor
	e.err = ""

	if e.proposed != nil {
		e.form = newRuleForm(*e.proposed, true)

		return m.checkForm()
	}

	e.form = newRuleForm(toolrules.Rule{ID: m.uniqueID("rule")}, true)

	return m.checkForm()
}

// copySelectedRule opens the selected rule as a new one under an id of its
// own, which is how a rule is written from one that is nearly right.
func (m *model) copySelectedRule() tea.Cmd {
	e := m.editor

	r, ok := e.selectedRule()
	if !ok {
		e.err = "There is no rule to copy."

		return nil
	}

	r.ID = m.uniqueID(r.ID)
	r.Expires = nil

	e.err = ""
	e.form = newRuleForm(r, true)

	return m.checkForm()
}

// uniqueID is base, or base with the first free number after it.
func (m *model) uniqueID(base string) string {
	if !m.ruleExists(base) {
		return base
	}

	for i := 2; ; i++ {
		id := fmt.Sprintf("%s-%d", base, i)
		if !m.ruleExists(id) {
			return id
		}
	}
}

// askToDelete puts the question in front of a deletion.
func (m *model) askToDelete() {
	e := m.editor

	r, ok := e.selectedRule()
	if !ok {
		e.err = "There is no rule to delete."

		return
	}

	e.err = ""
	e.confirm = &editorConfirm{
		question: "Delete " + ruleWhat(r) + " " + r.ID + "?",
		act:      confirmDelete,
	}
}

// ruleWhat names what kind of rule it is, for a question about it.
func ruleWhat(r toolrules.Rule) string {
	switch r.Effect {
	case toolrules.EffectDeny:
		return "the deny rule"
	case toolrules.EffectAllow:
		return "the allow rule"
	default:
		return "the rule"
	}
}

// deleteSelectedRule takes the rule away.
func (m *model) deleteSelectedRule() tea.Cmd {
	e := m.editor

	r, ok := e.selectedRule()
	if !ok {
		return nil
	}

	request := e.request
	e.loading = true

	return func() tea.Msg {
		if _, err := m.rules.DeleteToolRule(r.ID); err != nil {
			return rulesListMsg{err: err}
		}

		rules, err := m.rules.ToolRules(request, nil)

		return rulesListMsg{rules: rules, err: err, note: "Rule " + r.ID + " deleted."}
	}
}

// toggleReadOnly turns read-only auto-approval the other way, which the list
// shows in its title because it decides what a classifying rule does.
func (m *model) toggleReadOnly() tea.Cmd {
	e := m.editor
	enabled := !e.readOnly
	request := e.request
	e.loading = true

	state := "off"
	if enabled {
		state = "on"
	}

	return func() tea.Msg {
		if _, err := m.rules.SetReadOnlyAutoApprove(enabled); err != nil {
			return rulesListMsg{err: err}
		}

		rules, err := m.rules.ToolRules(request, nil)

		return rulesListMsg{
			rules: rules, err: err,
			note: "Read-only auto-approval is " + state + ".",
		}
	}
}

// formKey is the key handling of the form, which has two states: the keys
// move between the rows, or they type into one. Enter is what goes from the
// first to the second, so that a and x can act on a list without being
// swallowed by an input.
func (m *model) formKey(msg tea.KeyPressMsg, key string) tea.Cmd {
	f := m.editor.form

	if key == "ctrl+s" {
		if f.input != nil {
			if row, ok := f.row(); ok {
				f.set(row, f.input.Value())
			}

			f.input = nil
		}

		return m.saveEditedRule()
	}

	if f.input != nil {
		return m.formInputKey(msg, key)
	}

	return m.formRowKey(key)
}

// formInputKey is the key handling while a row is being typed into.
func (m *model) formInputKey(msg tea.KeyPressMsg, key string) tea.Cmd {
	f := m.editor.form

	switch key {
	case "esc":
		f.input = nil
	case "enter":
		if row, ok := f.row(); ok {
			f.set(row, f.input.Value())
		}

		f.input = nil

		return m.checkForm()
	default:
		updated, cmd := f.input.Update(msg)
		f.input = &updated

		return cmd
	}

	return nil
}

// formRowKey is the key handling while the keys move between rows.
//
//nolint:cyclop // a key table is a list of cases; splitting it hides the table.
func (m *model) formRowKey(key string) tea.Cmd {
	f := m.editor.form

	row, ok := f.row()
	if !ok {
		return nil
	}

	switch key {
	case "esc":
		m.leaveForm()

		return nil
	case "up", "k":
		f.move(-1)

		return nil
	case "down", "j":
		f.move(1)

		return nil
	case "left", "h":
		f.cycle(row, -1)
	case "right", "l":
		f.cycle(row, 1)
	case "enter":
		return m.enterRow(row)
	case "a":
		f.add(row)

		return m.startTyping()
	case "x", "d":
		f.remove(row)
	case "K":
		f.shift(row, -1)
	case "J":
		f.shift(row, 1)
	default:
		return nil
	}

	return m.checkForm()
}

// enterRow is what enter does to the focused row: a text row is typed into, a
// choice row moves on, and a list field gains an element, which is then typed
// into, since an element is added in order to write one.
func (m *model) enterRow(row formRow) tea.Cmd {
	f := m.editor.form

	switch row.kind {
	case rowChoice:
		f.cycle(row, 1)

		return m.checkForm()
	case rowList:
		f.add(row)

		return m.startTyping()
	case rowText, rowItem, rowWhere, rowWhereValue:
		return m.startTyping()
	case rowHeading:
		return nil
	}

	return nil
}

// startTyping opens the input over the focused row, unless the row is not one
// that takes typing.
func (m *model) startTyping() tea.Cmd {
	f := m.editor.form

	row, ok := f.row()
	if !ok || row.kind == rowHeading || row.kind == rowChoice ||
		row.kind == rowList {
		return nil
	}

	in := textinput.New()
	in.Prompt = ""

	// A steady cursor rather than a blinking one: the blink is a timer that
	// repaints the screen twice a second for as long as a field is open, which
	// is the thing the one-second clock in tui.go is coarse to avoid.
	styles := in.Styles()
	styles.Cursor.Blink = false
	in.SetStyles(styles)

	in.SetValue(row.text)
	in.CursorEnd()
	in.SetWidth(max(m.width-formLabelWidth-8, 8))

	cmd := in.Focus()

	f.input = &in

	return cmd
}

// leaveForm closes the form, asking first when there is something in it that
// was not saved.
func (m *model) leaveForm() {
	e := m.editor

	if !e.form.dirty {
		e.form = nil

		return
	}

	e.confirm = &editorConfirm{
		question: "Leave " + e.form.id + " without saving the changes?",
		act:      confirmDiscard,
	}
}

// saveEditedRule sends the form's rule to the daemon. A rule that will not
// parse or will not validate leaves the form open, since somebody is in the
// middle of writing it.
//
// A renamed rule takes the old one with it: the id is what the rules are kept
// by, so leaving the old id behind would quietly double the rule.
func (m *model) saveEditedRule() tea.Cmd {
	e := m.editor
	f := e.form

	if e.loading {
		return nil
	}

	r, err := f.rule(m.now)
	if err != nil {
		f.err = sentenceOf(err.Error())

		return nil
	}

	if f.creating && m.ruleExists(r.ID) {
		f.err = "There is already a rule called " + r.ID +
			": give this one another id, or edit that one to replace it."

		return nil
	}

	wire, err := wireOfRule(r)
	if err != nil {
		f.err = sentenceOf(err.Error())

		return nil
	}

	f.err = ""
	renamed := ""

	if old := f.original.ID; !f.creating && old != "" && old != r.ID {
		renamed = old
	}

	request := e.request
	e.loading = true

	return func() tea.Msg {
		if _, err := m.rules.SaveToolRule(wire); err != nil {
			return rulesListMsg{err: fmt.Errorf("the rule was not saved: %w", err)}
		}

		note := "Rule " + r.ID + " saved."

		if renamed != "" {
			if _, err := m.rules.DeleteToolRule(renamed); err != nil {
				note += " " + renamed + ", which it was renamed from, was left: " + err.Error()
			} else {
				note += " The rule it was renamed from, " + renamed + ", is gone."
			}
		}

		rules, err := m.rules.ToolRules(request, nil)

		return rulesListMsg{rules: rules, err: err, note: note, closeForm: err == nil}
	}
}

// ruleExists reports whether the rules already hold that id, which is what
// makes a new rule a replacement rather than an addition.
func (m *model) ruleExists(id string) bool {
	return slices.ContainsFunc(m.editor.list, func(r toolrules.Rule) bool {
		return r.ID == id
	})
}
