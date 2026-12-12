package desktopui

import (
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	fynedesktop "fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// Rules: the tool rules (decision BC), and the sheet a rule is written in.
//
// The page holds no text field, so the poll may redraw it (decision AF); a
// rule is written in a sheet. The rules are not in the instance view — the
// bridge does not carry them, because a phone serves the bridge too — so the
// page reads them itself when it is drawn.
//
// The landing page lists what the rules are about — a row per command, a
// row per MCP server, and Other — and a row opens that group's rules on a
// page of its own (desktop.RuleGroupRoute), which slides in over the list.
// A rule there is drawn as chips rather than as its JSON.

// rulesPage is the Rules page at route: the list of groups, or one group.
// Call it on the UI goroutine.
func (u *UI) rulesPage(in bridge.InstanceView, route desktop.Route) fyne.CanvasObject {
	title := kit.Heading(desktop.RulesTitle)
	if route.ID != "" {
		title = kit.Heading(desktop.RuleGroupOf(route.ID, nil).Title())
	}

	holder := container.NewStack(page(title, kit.Muted("Reading the rules…")))

	rules := u.host.Rules()
	if rules == nil {
		return page(kit.Heading(desktop.RulesTitle),
			kit.Wrapped("This window cannot reach the tool rules."))
	}

	u.Go(func() {
		list, err := rules.ToolRules("", nil)

		u.do(func() {
			if err == nil {
				u.nav.setRuleProblems(len(list.Problems))
			}

			if u.page != holder {
				return
			}

			body := u.rulesBody(in, list, err)
			if route.ID != "" {
				body = u.ruleGroupBody(route.ID, list, err)
			}

			holder.Objects = []fyne.CanvasObject{body}
			holder.Refresh()
		})
	})

	return holder
}

func (u *UI) rulesBody(in bridge.InstanceView, list frontend.ToolRules, err error) fyne.CanvasObject {
	if err != nil {
		return page(kit.Heading(desktop.RulesTitle),
			kit.Wrapped(sentence("the rules could not be read: "+err.Error())))
	}

	presence := desktop.HereNote
	if in.Away {
		presence = desktop.AwayNote
	}

	readOnly := widget.NewCheck(desktop.ReadOnlyLabel, nil)
	readOnly.SetChecked(list.ReadOnlyAutoApprove)
	readOnly.OnChanged = func(on bool) {
		readOnly.Disable()

		u.Go(func() {
			_, err := u.host.Rules().SetReadOnlyAutoApprove(on)

			u.do(func() {
				readOnly.Enable()

				if err != nil {
					readOnly.SetChecked(!on)
				}
			})

			if err != nil {
				u.toast(sentence(err.Error()))
			}
		})
	}

	groups := desktop.RuleGroups(list.Rules)
	rows := make([]fyne.CanvasObject, 0, len(groups))

	for _, g := range groups {
		key := g.Key

		rows = append(rows, newTapRow(ruleGroupRow(g), func() {
			u.navigate(desktop.RuleGroupRoute(key))
		}))
	}

	if len(rows) == 0 {
		rows = append(rows, note("No rules yet. Write one from a tool request, "+
			"or start one here."))
	}

	add := widget.NewButton(desktop.NewRuleLabel, func() {
		u.openRuleSheet("", nil)
	})

	parts := []fyne.CanvasObject{kit.Heading(desktop.RulesTitle)}

	if len(list.Problems) > 0 {
		parts = append(parts, u.ruleProblemsBanner(list.Problems))
	}

	if !list.Loaded && list.Path != "" {
		parts = append(parts, warningLabel(desktop.RulesSealedNote, false))
	}

	return page(append(parts,
		kit.Wrapped(desktop.RulesNote),
		kit.Section(titled("Rules", len(list.Rules)), list.Path, rows...),
		// On the page rather than on a card: lined up with the cards' edges.
		container.NewHBox(add),
		kit.Section("Who answers", presence,
			container.New(kit.HeadBody{}, kit.InsetLeading(readOnly), note(desktop.ReadOnlyNote))),
		u.executionSection(),
	)...)
}

// ruleProblemsBanner is what the daemon does not believe about the rules
// (decision BP), each with the way to clear it: Remove for a row on disk,
// which DeleteToolRule deletes whether or not it verifies, and one Sign for
// what no row stands for, a rule removed outside ladulasd or a list that
// does not verify. Until they are gone no rule allows anything.
func (u *UI) ruleProblemsBanner(problems []frontend.RuleProblem) fyne.CanvasObject {
	head := kit.Bold(desktop.RuleProblemsHeading)
	head.Importance = widget.WarningImportance

	text := kit.Wrapped(desktop.RuleProblemsNote)

	rows := []fyne.CanvasObject{
		container.NewBorder(nil, nil,
			container.NewCenter(kit.NewIconView(kit.IconAlert, theme.ColorNameWarning, 16)), nil, head),
		text,
	}

	unrowed := false

	for _, p := range problems {
		line := kit.Wrapped(sentence(p.Text))

		if p.Rule == "" {
			unrowed = true

			rows = append(rows, line)

			continue
		}

		id := p.Rule
		remove := widget.NewButton(desktop.RemoveRowLabel, func() {
			u.Confirm("Remove rule "+id+"?", desktop.RemoveRowNote, desktop.RemoveRowLabel, func() {
				u.act("Removed rule "+id+".", func() error {
					_, err := u.host.Rules().DeleteToolRule(id)
					if err == nil {
						u.do(u.repaintRules)
					}

					return err
				})
			})
		})
		remove.Importance = widget.DangerImportance

		rows = append(rows, container.NewBorder(nil, nil, nil, container.NewCenter(remove), line))
	}

	if unrowed {
		sign := widget.NewButton(desktop.SignRulesLabel, func() {
			u.Confirm(desktop.SignRulesLabel+"?", desktop.SignRulesNote, "Sign", func() {
				u.act("Signed the rules.", func() error {
					_, err := u.host.Rules().SignToolRules()
					if err == nil {
						u.do(u.repaintRules)
					}

					return err
				})
			})
		})

		rows = append(rows, container.NewHBox(kit.Secondary(sign)))
	}

	return kit.Banner(container.NewVBox(rows...))
}

// repaintRules draws the Rules page again after a change, if it is the page
// on screen.
func (u *UI) repaintRules() {
	if u.route.Name == desktop.RouteRules {
		u.navigate(u.route)
	}
}

// ruleGroupRow is a group's row on the landing page: its name, what it is
// and how many rules it holds, and a chevron saying the row opens.
func ruleGroupRow(g desktop.RuleGroup) fyne.CanvasObject {
	name := kit.Bold(g.Title())
	name.Truncation = fyne.TextTruncateEllipsis

	if g.Kind != desktop.GroupOther {
		name.TextStyle.Monospace = true
	}

	summary := kit.Muted(g.Summary())
	summary.Truncation = fyne.TextTruncateEllipsis

	chevron := widget.NewIcon(theme.NavigateNextIcon())

	return container.NewBorder(nil, nil, nil, kit.InsetTrailing(container.NewCenter(chevron)),
		container.New(kit.HeadBody{}, name, summary))
}

// ruleGroupBody is one group's rules, each drawn as chips, under a way back
// to the list.
func (u *UI) ruleGroupBody(key string, list frontend.ToolRules, err error) fyne.CanvasObject {
	back := widget.NewButtonWithIcon(desktop.BackToRulesLabel, theme.NavigateBackIcon(), func() {
		u.navigate(desktop.Route{Name: desktop.RouteRules})
	})
	back.Importance = widget.LowImportance

	head := container.NewHBox(back)

	if err != nil {
		return page(head, kit.Heading(desktop.RulesTitle),
			kit.Wrapped(sentence("the rules could not be read: "+err.Error())))
	}

	g := desktop.RuleGroupOf(key, list.Rules)
	now := time.Now()

	rows := make([]fyne.CanvasObject, 0, len(g.Rules))

	for _, rule := range g.Rules {
		rows = append(rows, u.ruleView(rule, key, now))
	}

	if len(rows) == 0 {
		rows = append(rows, note("No rules are left here."))
	}

	// Broken anywhere rather than cut short: a command's name is the one
	// thing on the page there is no other way to read.
	title := kit.Heading(g.Title())
	title.Wrapping = fyne.TextWrapBreak

	if g.Kind != desktop.GroupOther {
		title.TextStyle.Monospace = true
	}

	return page(
		head,
		title,
		kit.Section(g.Summary(), "", rows...),
	)
}

// ruleView is one rule, drawn: what it does, the command line
// it matches as chips, its other conditions, the reason and the expiry,
// and Edit and Delete.
func (u *UI) ruleView(rule frontend.ToolRule, key string, now time.Time) fyne.CanvasObject {
	edit := widget.NewButton("Edit", func() {
		u.openRuleSheet("", &rule)
	})
	edit.Importance = widget.LowImportance

	remove := widget.NewButton("Delete", func() {
		u.Confirm("Delete this rule?",
			"Requests it answered will be asked about again.", "Delete", func() {
				u.Go(func() {
					_, err := u.host.Rules().DeleteToolRule(rule.ID)

					if err != nil {
						u.toast(sentence(err.Error()))

						return
					}

					u.do(func() {
						u.navigate(desktop.RuleGroupRoute(key))
					})
				})
			})
	})
	remove.Importance = widget.DangerImportance

	// A rule's id is the daemon's bookkeeping, and the chips under the
	// pill say what the rule is better than any name could.
	word, tone := desktop.RulePill(rule)

	head := container.NewBorder(nil, nil,
		kit.InsetLeading(container.NewCenter(pill(word, tone))),
		kit.InsetTrailing(container.NewHBox(edit, remove)), nil)

	parts := []fyne.CanvasObject{head}

	m, err := desktop.ParseRuleMatch(rule.Match)
	if err != nil {
		raw := kit.Mono(rule.Match)
		raw.Wrapping = fyne.TextWrapBreak

		parts = append(parts, note("This match does not read as a rule: "+err.Error()), raw)
	} else {
		line, conditions := desktop.MatchChips(m)

		parts = append(parts, kit.InsetSides(newChipFlow(line...)))

		if len(conditions) > 0 {
			parts = append(parts, kit.InsetSides(newChipFlow(conditions...)))
		}
	}

	if rule.Reason != "" {
		parts = append(parts, kit.Wrapped(rule.Reason))
	}

	if expiry := desktop.RuleExpiryLine(rule, now); expiry != "" {
		parts = append(parts, kit.Muted(expiry))
	}

	return container.NewVBox(parts...)
}

// tapRow is a whole row that opens something, with the pointing cursor and
// a wash under it while the pointer is over it. Use it on the UI goroutine.
type tapRow struct {
	widget.BaseWidget

	content fyne.CanvasObject
	tapped  func()
	hovered bool
}

var (
	_ fyne.Tappable          = (*tapRow)(nil)
	_ fynedesktop.Cursorable = (*tapRow)(nil)
	_ fynedesktop.Hoverable  = (*tapRow)(nil)
)

func newTapRow(content fyne.CanvasObject, tapped func()) *tapRow {
	r := &tapRow{content: content, tapped: tapped}
	r.ExtendBaseWidget(r)

	return r
}

// Tapped implements fyne.Tappable.
func (r *tapRow) Tapped(*fyne.PointEvent) {
	if r.tapped != nil {
		r.tapped()
	}
}

// Cursor implements desktop.Cursorable.
func (r *tapRow) Cursor() fynedesktop.Cursor {
	return fynedesktop.PointerCursor
}

// MouseIn implements desktop.Hoverable.
func (r *tapRow) MouseIn(*fynedesktop.MouseEvent) {
	r.hovered = true
	r.Refresh()
}

// MouseMoved implements desktop.Hoverable.
func (r *tapRow) MouseMoved(*fynedesktop.MouseEvent) {
	// Nothing changes as the pointer moves within the row.
}

// MouseOut implements desktop.Hoverable.
func (r *tapRow) MouseOut() {
	r.hovered = false
	r.Refresh()
}

// CreateRenderer implements fyne.Widget.
func (r *tapRow) CreateRenderer() fyne.WidgetRenderer {
	bg := canvas.NewRectangle(theme.Color(theme.ColorNameHover))
	bg.CornerRadius = 6
	bg.Hide()

	return &tapRowRenderer{r: r, bg: bg}
}

type tapRowRenderer struct {
	r  *tapRow
	bg *canvas.Rectangle
}

func (t *tapRowRenderer) Layout(size fyne.Size) {
	// The wash reaches a little past the row, into the card's padding.
	t.bg.Move(fyne.NewPos(-4, -2))
	t.bg.Resize(size.AddWidthHeight(8, 4))
	t.r.content.Resize(size)
}

func (t *tapRowRenderer) MinSize() fyne.Size {
	return t.r.content.MinSize()
}

func (t *tapRowRenderer) Refresh() {
	t.bg.FillColor = theme.Color(theme.ColorNameHover)
	kit.ShowIf(t.bg, t.r.hovered)
	t.bg.Refresh()
	t.r.content.Refresh()
}

func (t *tapRowRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{t.bg, t.r.content}
}

func (t *tapRowRenderer) Destroy() {
	// Nothing to release.
}

// executionSection is docat's take-over (decision BE), which is `T` in the
// terminal: pin the agent machines' execution to this machine, or hand it
// back to presence. Neither button is pressed twice, since each undoes the
// other. What the daemon said stays under the buttons.
func (u *UI) executionSection() fyne.CanvasObject {
	said := newSaid()

	var take, release *widget.Button

	ask := func(claim bool) {
		take.Disable()
		release.Disable()
		setSaid(said, "Telling the agent machines…")

		u.Go(func() {
			told, unreachable, err := u.host.Rules().TakeExecution(claim)

			text := ""
			if err != nil {
				text = sentence(err.Error())
			} else {
				text, _ = desktop.Took(claim, told, unreachable)
			}

			u.do(func() {
				take.Enable()
				release.Enable()
				setSaid(said, text)
			})
		})
	}

	take = widget.NewButton(desktop.TakeExecutionLabel, func() { ask(true) })
	release = widget.NewButton(desktop.ReleaseExecutionLabel, func() { ask(false) })
	release.Importance = widget.LowImportance

	return kit.Section(desktop.ExecutionHeading, desktop.ExecutionNote,
		buttons(take, release), said)
}
