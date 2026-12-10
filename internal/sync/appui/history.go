package appui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
	"github.com/hugowetterberg/ladulas/internal/sync/app"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// historyLimit is how many changes the history lists.
const historyLimit = 200

// historyScope is a choice of which changes the history lists.
type historyScope struct {
	label string
	match func(*localv1.RuleChange) bool
}

// historyPanel lists changes to rules and approvals, newest first, each
// with Undo. It is used on the UI goroutine apart from load.
type historyPanel struct {
	u   *UI
	obj fyne.CanvasObject

	scopes []historyScope
	choice *widget.RadioGroup
	list   *fyne.Container

	changes []*localv1.RuleChange
	snap    *snapshot
	lines   []string
	undo    []*widget.Button
}

func newHistoryPanel(u *UI, scopes []historyScope) *historyPanel {
	h := historyPanel{u: u, scopes: scopes, list: container.NewVBox()}

	note := muted("Changes made here, from the CLI, over MCP and by peers.")
	note.Wrapping = fyne.TextWrapWord

	var top fyne.CanvasObject = note

	if len(scopes) > 1 {
		labels := make([]string, 0, len(scopes))
		for _, s := range scopes {
			labels = append(labels, s.label)
		}

		h.choice = widget.NewRadioGroup(labels, func(string) { h.show() })
		h.choice.Horizontal = true
		h.choice.Required = true
		h.choice.SetSelected(labels[0])
		top = h.choice
	}

	h.obj = container.NewBorder(top, nil, nil, nil, container.NewVScroll(h.list))

	return &h
}

func (h *historyPanel) load(ctx context.Context, s *app.Session, snap *snapshot) (func(), error) {
	changes, err := s.RuleHistory(ctx, historyLimit)
	if err != nil {
		return nil, err //nolint:wrapcheck // described by app.Describe
	}

	return func() {
		h.changes, h.snap = changes, snap
		h.show()
	}, nil
}

func (h *historyPanel) scope() historyScope {
	if h.choice != nil {
		for _, s := range h.scopes {
			if s.label == h.choice.Selected {
				return s
			}
		}
	}

	if len(h.scopes) > 0 {
		return h.scopes[0]
	}

	return historyScope{match: func(*localv1.RuleChange) bool { return true }}
}

func (h *historyPanel) show() {
	if h.snap == nil {
		return
	}

	match := h.scope().match
	names := h.snap.names()

	h.lines, h.undo = nil, nil

	var (
		rows []fyne.CanvasObject
		day  string
	)

	for _, c := range h.changes {
		if !match(c) {
			continue
		}

		at := c.GetAt().AsTime()
		if d := dayName(at, h.snap.now); d != day {
			day = d
			rows = append(rows, newGroupLabel(d))
		}

		who := actorName(c.GetActor(), names)
		what := describeChange(c, h.snap)
		line := fmt.Sprintf("%s · %s: %s", clock(at, h.snap.now), who, what)

		id := c.GetId()

		undo := widget.NewButton("Undo", func() {
			h.u.act(func(ctx context.Context, s *app.Session) error {
				_, err := s.UndoRuleChange(ctx, id)
				if err != nil {
					return err //nolint:wrapcheck // described by app.Describe
				}

				h.u.toast("Undid: "+what, nil)

				return nil
			})
		})
		enable(undo, app.Undoable(c))

		when := muted(capitalise(who) + " · " + at.Local().Format("15:04"))
		text := wrapped(what)

		if c.GetUndoneBy() != 0 {
			text.Importance = widget.LowImportance
		}

		rows = append(rows, container.NewBorder(nil, nil, nil, container.NewVBox(secondary(undo)),
			container.New(&metaColumn{width: 130, below: 440}, when, text)))
		h.lines = append(h.lines, line)
		h.undo = append(h.undo, undo)
	}

	if len(h.lines) == 0 {
		rows = append(rows, muted("No changes yet."))
	}

	h.list.Objects = []fyne.CanvasObject{card(nil, rows...)}
	h.list.Refresh()
}

// dayName names a day for people: today, yesterday, or its date.
func dayName(t, now time.Time) string {
	t, now = t.Local(), now.Local()

	switch t.Format("2006-01-02") {
	case now.Format("2006-01-02"):
		return "Today"
	case now.AddDate(0, 0, -1).Format("2006-01-02"):
		return "Yesterday"
	}

	if t.Year() == now.Year() {
		return t.Format("2 January")
	}

	return t.Format("2 January 2006")
}

func capitalise(s string) string {
	if s == "" {
		return s
	}

	return strings.ToUpper(s[:1]) + s[1:]
}

// Lines lists the changes on screen, for tests.
func (h *historyPanel) Lines() []string {
	return h.lines
}

// describeChange says what a change did, in words.
func describeChange(c *localv1.RuleChange, snap *snapshot) string {
	before, after := c.GetBefore(), c.GetAfter()

	rule := after
	if rule == nil {
		rule = before
	}

	kind := strings.ToLower(kindLabels[rule.GetKind()])
	where := ruleWhere(rule, snap)

	var out string

	switch c.GetAction() {
	case localv1.RuleAction_RULE_ACTION_ADD:
		out = fmt.Sprintf("added %s %q %s", kind, rule.GetPattern(), where)
	case localv1.RuleAction_RULE_ACTION_EDIT:
		out = fmt.Sprintf("changed %s %q to %q %s", kind, before.GetPattern(), after.GetPattern(), where)
	case localv1.RuleAction_RULE_ACTION_DELETE:
		out = fmt.Sprintf("deleted %s %q %s", kind, rule.GetPattern(), where)
	case localv1.RuleAction_RULE_ACTION_UNDO:
		out = fmt.Sprintf("undid a change to %s %q %s", kind, rule.GetPattern(), where)
	case localv1.RuleAction_RULE_ACTION_UNSPECIFIED:
		out = fmt.Sprintf("changed %s %q %s", kind, rule.GetPattern(), where)
	}

	if c.GetUndoneBy() != 0 {
		out += " (undone)"
	}

	return out
}

func ruleWhere(r *localv1.RuleSnapshot, snap *snapshot) string {
	switch r.GetTier() {
	case localv1.RuleTier_RULE_TIER_PARENT:
		return "in the " + folderName(snap.folder(r.GetFolderId()).GetPath()) + " folder"
	case localv1.RuleTier_RULE_TIER_PROJECT:
		return "in " + r.GetProject()
	case localv1.RuleTier_RULE_TIER_GLOBAL, localv1.RuleTier_RULE_TIER_UNSPECIFIED:
	}

	return "everywhere"
}

// changeIn reports whether a change's rule is in a scope, before or
// after the change.
func changeIn(c *localv1.RuleChange, tier localv1.RuleTier, folderID, project string) bool {
	for _, r := range []*localv1.RuleSnapshot{c.GetAfter(), c.GetBefore()} {
		if r == nil || r.GetTier() != tier {
			continue
		}

		switch tier {
		case localv1.RuleTier_RULE_TIER_PARENT:
			if r.GetFolderId() == folderID {
				return true
			}
		case localv1.RuleTier_RULE_TIER_PROJECT:
			if r.GetFolderId() == folderID && r.GetProject() == project {
				return true
			}
		case localv1.RuleTier_RULE_TIER_GLOBAL, localv1.RuleTier_RULE_TIER_UNSPECIFIED:
			return true
		}
	}

	return false
}

// showHistory opens the history in a dialog, on the first of scopes.
// While it is open, every refresh reloads it too. Call it on the UI
// goroutine.
func (u *UI) showHistory(scopes []historyScope) {
	h := newHistoryPanel(u, scopes)

	d := dialog.NewCustom("Rule history", "Close", h.obj, u.Window)
	d.Resize(fyne.NewSize(760, 540))
	d.SetOnClosed(func() {
		if u.overlay == h {
			u.overlay = nil
		}
	})
	d.Show()

	u.overlay = h
	u.Go(u.Refresh)
}

func everything() historyScope {
	return historyScope{label: "Everything", match: func(*localv1.RuleChange) bool { return true }}
}
