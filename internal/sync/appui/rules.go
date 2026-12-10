package appui

import (
	"context"
	"fmt"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/hugowetterberg/ladulas/internal/sync/app"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// Rule kinds as the rules panel offers them.
const (
	kindIgnore  = "Ignore"
	kindDemote  = "Poll instead of watch"
	kindApprove = "Approve large files"
)

var kindLabels = map[localv1.RuleKind]string{
	localv1.RuleKind_RULE_KIND_IGNORE:  kindIgnore,
	localv1.RuleKind_RULE_KIND_DEMOTE:  kindDemote,
	localv1.RuleKind_RULE_KIND_APPROVE: kindApprove,
}

// kindGroups are the headings rules are grouped under, in order.
var kindGroups = []struct {
	kind  localv1.RuleKind
	title string
}{
	{localv1.RuleKind_RULE_KIND_IGNORE, "Ignored"},
	{localv1.RuleKind_RULE_KIND_DEMOTE, "Polled instead of watched"},
	{localv1.RuleKind_RULE_KIND_APPROVE, "Approved large files"},
}

// rulesPanel shows and edits the rules of one scope, global, a parent
// folder or a project, which the page it sits on decides; the rules the
// scope inherits are listed under it, folded. It is used on the UI
// goroutine apart from load.
type rulesPanel struct {
	u   *UI
	obj fyne.CanvasObject

	tier              localv1.RuleTier
	folderID, project string

	title     *widget.Label
	pattern   *widget.Entry
	kind      *widget.Select
	add       *widget.Button
	header    fyne.CanvasObject
	own       *fyne.Container
	inherited *fyne.Container

	// rules are the scope's own rules on screen.
	rules []*localv1.Rule
	// open holds the inherited scopes unfolded, by title, and last what
	// was shown last, to show again when one is folded or unfolded.
	open map[string]bool
	last struct {
		all   []*localv1.Rule
		names map[string]string
		snap  *snapshot
	}
}

func newRulesPanel(u *UI, tier localv1.RuleTier) *rulesPanel {
	r := rulesPanel{
		u: u, tier: tier, title: subheading("Rules"), pattern: widget.NewEntry(),
		own: container.NewVBox(), inherited: container.NewVBox(), open: map[string]bool{},
	}
	r.pattern.SetPlaceHolder("/build or *.log")
	r.pattern.OnSubmitted = func(string) { r.addRule() }

	kinds := []string{kindIgnore, kindDemote}
	if tier == localv1.RuleTier_RULE_TIER_PROJECT {
		kinds = append(kinds, kindApprove)
	}

	r.kind = widget.NewSelect(kinds, nil)
	r.kind.SetSelected(kindIgnore)

	r.add = widget.NewButton("Add", r.addRule)
	r.add.Importance = widget.HighImportance

	// The field would like 240 px beside the title; stacked under it, it
	// takes the width there is.
	form := container.New(&preferred{width: 240 + r.kind.MinSize().Width + r.add.MinSize().Width + 16},
		container.NewBorder(nil, nil, nil, container.NewHBox(r.kind, r.add),
			container.New(&shrinkable{width: 96}, r.pattern)))
	r.header = newAdaptive(false, 8, 0, r.title, form)

	r.obj = container.NewVBox(r.own, r.inherited)

	return &r
}

// setScope points the panel at a folder or a project.
func (r *rulesPanel) setScope(folderID, project string) {
	r.folderID, r.project = folderID, project
}

func (r *rulesPanel) scope() *localv1.RuleScope {
	return &localv1.RuleScope{Tier: r.tier, Folder: r.folderID, Project: r.project}
}

func (r *rulesPanel) addRule() {
	kind := lookup(kindLabels, r.kind.Selected)
	scope := r.scope()
	pattern := strings.TrimSpace(r.pattern.Text)

	r.u.act(func(ctx context.Context, s *app.Session) error {
		rule, err := s.AddRule(ctx, kind, scope, pattern)
		if err != nil {
			return err //nolint:wrapcheck // described by app.Describe
		}

		r.u.do(func() { r.pattern.SetText("") })
		r.u.ruleChanged(ctx, s, rule.GetId(), fmt.Sprintf("Added %s: %s", strings.ToLower(kindLabels[kind]), pattern))

		return nil
	})
}

func lookup[K comparable](m map[K]string, name string) K {
	for k, n := range m {
		if n == name {
			return k
		}
	}

	var zero K

	return zero
}

// inScope reports whether a rule belongs to a tier, folder and project.
func inScope(rule *localv1.Rule, tier localv1.RuleTier, folderID, project string) bool {
	if rule.GetTier() != tier {
		return false
	}

	switch tier {
	case localv1.RuleTier_RULE_TIER_PARENT:
		return rule.GetFolderId() == folderID
	case localv1.RuleTier_RULE_TIER_PROJECT:
		return rule.GetFolderId() == folderID && rule.GetProject() == project
	case localv1.RuleTier_RULE_TIER_GLOBAL, localv1.RuleTier_RULE_TIER_UNSPECIFIED:
	}

	return true
}

func (r *rulesPanel) load(ctx context.Context, s *app.Session, snap *snapshot) (func(), error) {
	all, err := s.Rules(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // described by app.Describe
	}

	return func() { r.set(all, snap) }, nil
}

// Patterns lists the patterns of the scope's own rules, for tests.
func (r *rulesPanel) Patterns() []string {
	out := make([]string, 0, len(r.rules))
	for _, rule := range r.rules {
		out = append(out, rule.GetPattern())
	}

	return out
}

func (r *rulesPanel) set(all []*localv1.Rule, snap *snapshot) {
	switch r.tier {
	case localv1.RuleTier_RULE_TIER_PROJECT:
		r.title.SetText("Rules for " + r.project)
	case localv1.RuleTier_RULE_TIER_PARENT:
		r.title.SetText("Rules for every project in " + folderName(snap.folder(r.folderID).GetPath()))
	case localv1.RuleTier_RULE_TIER_GLOBAL, localv1.RuleTier_RULE_TIER_UNSPECIFIED:
		r.title.SetText("Rules for every folder")
	}

	r.rules = nil

	for _, rule := range all {
		if inScope(rule, r.tier, r.folderID, r.project) {
			r.rules = append(r.rules, rule)
		}
	}

	names := snap.names()

	var rows []fyne.CanvasObject

	for _, g := range kindGroups {
		first := true

		for _, rule := range r.rules {
			if rule.GetKind() != g.kind {
				continue
			}

			if first {
				rows = append(rows, newGroupLabel(g.title))
				first = false
			}

			rows = append(rows, r.ruleRow(rule, names, snap, true))
		}
	}

	if len(r.rules) == 0 {
		rows = append(rows, muted("No rules here yet."))
	}

	r.own.Objects = []fyne.CanvasObject{card(r.header, rows...)}
	r.own.Refresh()

	r.last.all, r.last.names, r.last.snap = all, names, snap
	r.setInherited(all, names, snap)
}

// setInherited lists the wider scopes' rules, folded, each with a way to
// where they are edited.
func (r *rulesPanel) setInherited(all []*localv1.Rule, names map[string]string, snap *snapshot) {
	type wider struct {
		tier  localv1.RuleTier
		title func(n int) string
		edit  string
		goTo  func()
	}

	var scopes []wider

	if r.tier == localv1.RuleTier_RULE_TIER_PROJECT {
		folderID := r.folderID
		name := folderName(snap.folder(folderID).GetPath())

		scopes = append(scopes, wider{
			tier:  localv1.RuleTier_RULE_TIER_PARENT,
			title: func(n int) string { return plural(n, "rule", "rules") + " from the " + name + " folder" },
			edit:  "Edit in folder",
			goTo:  func() { r.u.ShowFolder(folderID) },
		})
	}

	if r.tier != localv1.RuleTier_RULE_TIER_GLOBAL {
		scopes = append(scopes, wider{
			tier:  localv1.RuleTier_RULE_TIER_GLOBAL,
			title: func(n int) string { return plural(n, "global rule", "global rules") },
			edit:  "Edit in Settings",
			goTo:  func() { r.u.Show(PageGlobalRules) },
		})
	}

	var rows []fyne.CanvasObject

	for _, w := range scopes {
		var (
			lines    []fyne.CanvasObject
			patterns []string
		)

		for _, rule := range all {
			if inScope(rule, w.tier, r.folderID, r.project) {
				lines = append(lines, r.ruleRow(rule, names, snap, false))
				patterns = append(patterns, rule.GetPattern())
			}
		}

		if len(lines) == 0 {
			continue
		}

		rows = append(rows, r.foldRow(w.title(len(lines)), patterns, hyperlink(w.edit, w.goTo), lines))
	}

	r.inherited.Objects = nil
	if len(rows) > 0 {
		r.inherited.Objects = []fyne.CanvasObject{gap(16), framed(container.New(tightVBox{}, joinRows(rows)...))}
	}

	r.inherited.Refresh()
}

// foldRow is an inherited scope: a chevron, its title, the first few
// patterns and a link to where they are edited; unfolded, its rules
// below.
func (r *rulesPanel) foldRow(
	title string, patterns []string, edit fyne.CanvasObject, lines []fyne.CanvasObject,
) fyne.CanvasObject {
	open := r.open[title]

	toggle := func() {
		r.open[title] = !r.open[title]
		r.setInherited(r.last.all, r.last.names, r.last.snap)
		r.u.main.Refresh()
	}

	chevron := iconChevronRight
	if open {
		chevron = iconChevronDown
	}

	preview := patterns[:min(len(patterns), 4)]

	more := ""
	if len(patterns) > len(preview) {
		more = fmt.Sprintf("  +%d", len(patterns)-len(preview))
	}

	// The preview gives way first, then the title is cut short; the
	// chevron and the link stay.
	previewLabel := widget.NewLabelWithStyle(strings.Join(preview, "  ")+more, fyne.TextAlignLeading,
		fyne.TextStyle{Monospace: true})
	previewLabel.Importance = widget.LowImportance
	name := newTapLabel(title, fyne.TextStyle{Bold: true}, toggle)
	name.Truncation = fyne.TextTruncateEllipsis

	head := newFitRow(
		fitItem{obj: newIconView(chevron, theme.ColorNamePlaceHolder, 14), prio: prioKeep},
		fitItem{obj: name, main: true},
		fitItem{obj: previewLabel, prio: prioDetail},
		fitItem{obj: edit, prio: prioKeep, right: true},
	)

	out := []fyne.CanvasObject{pad(4, 4, 8, 8, head)}

	if open {
		for _, l := range lines {
			out = append(out, pad(0, 0, 38, 8, l))
		}

		out = append(out, gap(6))
	}

	return container.New(tightVBox{}, out...)
}

// joinRows puts a hairline between rows.
func joinRows(rows []fyne.CanvasObject) []fyne.CanvasObject {
	out := make([]fyne.CanvasObject, 0, 2*len(rows))

	for i, r := range rows {
		if i > 0 {
			out = append(out, divider())
		}

		out = append(out, r)
	}

	return out
}

// ruleRow is one rule: its pattern, who changed it last and when, and,
// for the scope's own rules, a menu to edit, promote or delete it.
func (r *rulesPanel) ruleRow(rule *localv1.Rule, names map[string]string, snap *snapshot, own bool) fyne.CanvasObject {
	who := actorName(rule.GetModifiedBy(), names)
	note := muted(ownerLabel(rule.GetOwner()) + " · " + who + " · " + clock(rule.GetModified().AsTime(), snap.now))

	if !own {
		return fill(mono(rule.GetPattern()), muted(strings.ToLower(kindLabels[rule.GetKind()])), note)
	}

	var more *widget.Button

	more = widget.NewButtonWithIcon("", themedIcon("more", theme.ColorNameForeground), func() {
		items := []*fyne.MenuItem{fyne.NewMenuItem("Edit…", func() { r.editRule(rule) })}
		items = append(items, r.promoteItems(rule)...)

		if rule.GetOwner() != localv1.RuleOwner_RULE_OWNER_PERSON {
			items = append(items, fyne.NewMenuItem("Protect from agents", func() { r.protectRule(rule) }))
		}

		items = append(items, fyne.NewMenuItem("Delete", func() { r.deleteRule(rule) }))

		menu := fyne.NewMenu("", items...)
		widget.ShowPopUpMenuAtRelativePosition(menu, r.u.Window.Canvas(), fyne.NewPos(0, more.Size().Height), more)
	})
	more.Importance = widget.LowImportance

	return fill(mono(rule.GetPattern()), note, more)
}

func (r *rulesPanel) editRule(rule *localv1.Rule) {
	entry := widget.NewEntry()
	entry.SetText(rule.GetPattern())

	dialog.ShowForm("Edit rule", "Save", "Cancel",
		[]*widget.FormItem{widget.NewFormItem("Pattern", entry)},
		func(ok bool) {
			if !ok {
				return
			}

			pattern := entry.Text

			r.u.act(func(ctx context.Context, s *app.Session) error {
				_, err := s.EditRule(ctx, rule.GetId(), pattern)
				if err != nil {
					return err //nolint:wrapcheck // described by app.Describe
				}

				r.u.ruleChanged(ctx, s, rule.GetId(), "Changed the rule to "+pattern)

				return nil
			})
		}, r.u.Window)
}

// promoteItems are the menu items that move a rule to a broader tier: to
// the parent folder and to global for a project rule, to global for a
// parent folder rule. Approvals belong to their project and get none.
func (r *rulesPanel) promoteItems(rule *localv1.Rule) []*fyne.MenuItem {
	if rule.GetKind() == localv1.RuleKind_RULE_KIND_APPROVE {
		return nil
	}

	toGlobal := fyne.NewMenuItem("Make global", func() {
		r.promoteRule(rule, localv1.RuleTier_RULE_TIER_GLOBAL, "Made the rule "+rule.GetPattern()+" global")
	})

	switch rule.GetTier() {
	case localv1.RuleTier_RULE_TIER_PROJECT:
		toFolder := fyne.NewMenuItem("Move to parent folder", func() {
			r.promoteRule(rule, localv1.RuleTier_RULE_TIER_PARENT,
				"Moved the rule "+rule.GetPattern()+" to the parent folder")
		})

		return []*fyne.MenuItem{toFolder, toGlobal}
	case localv1.RuleTier_RULE_TIER_PARENT:
		return []*fyne.MenuItem{toGlobal}
	case localv1.RuleTier_RULE_TIER_GLOBAL, localv1.RuleTier_RULE_TIER_UNSPECIFIED:
	}

	return nil
}

func (r *rulesPanel) promoteRule(rule *localv1.Rule, tier localv1.RuleTier, msg string) {
	r.u.act(func(ctx context.Context, s *app.Session) error {
		_, err := s.PromoteRule(ctx, rule.GetId(), tier)
		if err != nil {
			return err //nolint:wrapcheck // described by app.Describe
		}

		r.u.ruleChanged(ctx, s, rule.GetId(), msg)

		return nil
	})
}

// ownerLabel says whose a rule is (decision BM).
func ownerLabel(o localv1.RuleOwner) string {
	switch o {
	case localv1.RuleOwner_RULE_OWNER_PERSON:
		return "a person's"
	case localv1.RuleOwner_RULE_OWNER_AGENT:
		return "an agent's"
	case localv1.RuleOwner_RULE_OWNER_UNSPECIFIED:
	}

	return "nobody's"
}

// protectRule makes an agent's rule a person's: for an ignore rule, no
// agent can then change it or undo it with a rule of its own.
func (r *rulesPanel) protectRule(rule *localv1.Rule) {
	r.u.act(func(ctx context.Context, s *app.Session) error {
		_, err := s.ProtectRule(ctx, rule.GetId())
		if err != nil {
			return err //nolint:wrapcheck // described by app.Describe
		}

		r.u.ruleChanged(ctx, s, rule.GetId(), "Protected the rule "+rule.GetPattern()+" from agents")

		return nil
	})
}

func (r *rulesPanel) deleteRule(rule *localv1.Rule) {
	r.u.act(func(ctx context.Context, s *app.Session) error {
		err := s.DeleteRule(ctx, rule.GetId())
		if err != nil {
			return err //nolint:wrapcheck // described by app.Describe
		}

		r.u.ruleChanged(ctx, s, rule.GetId(), "Deleted the rule "+rule.GetPattern())

		return nil
	})
}

// actorName names who made a change: "you" for this app, the CLI or MCP
// by name, and a peer by its name.
func actorName(actor string, names map[string]string) string {
	switch actor {
	case "":
		return "unknown"
	case app.Actor:
		return "you"
	case "cli":
		return "the CLI"
	case "mcp":
		return "MCP"
	}

	if n, ok := names[actor]; ok {
		return n
	}

	return shortID(actor)
}
