package desktopui

import (
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/internal/frontend"
)

// The rule sheet: a rule written from a request in front of you, from an
// existing rule, or from nothing.
//
// Written from a request with a command line, it starts with docat's
// argument selector: the request's command line as chips, the arguments the
// rule pins highlighted, "**" after them and the rest dimmed, with ← and →
// (buttons, and the arrow keys while no field has the focus) pinning one
// fewer or one more. Every move asks the daemon for the proposal at that
// many pinned arguments — match and id — rather than the window making one
// of its own, so the window and the terminal propose the same rule; the live
// check then runs on what came back. The match as text is one link away, for
// whatever the selector cannot say.

// ruleSheet is the sheet's state between its fields. Use it on the UI
// goroutine.
type ruleSheet struct {
	u         *UI
	s         *sheet
	rules     desktop.Rules
	requestID string

	id, match, reason *widget.Entry
	effect, expiry    *widget.Select
	check             *widget.Label

	// matchLine and matchConditions draw the match as it stands.
	matchLine, matchConditions *chipFlow
	// text is the match as text, hidden behind editAsText while the
	// selector speaks for it.
	text       *fyne.Container
	editAsText *widget.Hyperlink

	// The argument selector, when the request has a command line.
	selector     *fyne.Container
	selectorLine *chipFlow
	pinnedNote   *widget.Label
	fewer, more  *widget.Button
	command      string
	argv         []string
	pinned       int

	// checked and proposed count the calls asked, so that only the
	// latest answer of each is drawn.
	checked, proposed int
}

// openRuleSheet writes a rule: from the request with the given id, starting
// from the rule proposed for it and checked against it as it is changed, or
// from an existing rule, or from nothing. Call it on the UI goroutine.
func (u *UI) openRuleSheet(requestID string, existing *frontend.ToolRule) {
	rules := u.host.Rules()
	if rules == nil {
		return
	}

	r := &ruleSheet{u: u, rules: rules, requestID: requestID}

	s := u.openSheet(desktop.RuleSheetTitle, func(s *sheet) []fyne.CanvasObject {
		r.s = s

		return r.build(existing)
	})

	if requestID == "" {
		return
	}

	// The arrow keys move the selector while no field has the focus; a
	// focused field keeps them for its cursor. Escape still closes.
	u.Window.Canvas().SetOnTypedKey(func(ev *fyne.KeyEvent) {
		switch ev.Name {
		case fyne.KeyEscape:
			s.close()
		case fyne.KeyLeft:
			r.move(-1)
		case fyne.KeyRight:
			r.move(1)
		}
	})
}

func (r *ruleSheet) build(existing *frontend.ToolRule) []fyne.CanvasObject {
	var idField, reasonField fyne.CanvasObject

	r.id, idField = textField("Name", "gh-pr-view", "")
	r.reason, reasonField = textField("Reason, shown when it denies", "", "")

	r.match = widget.NewMultiLineEntry()
	r.match.SetMinRowsVisible(5)
	r.match.TextStyle = fyne.TextStyle{Monospace: true}

	labels := make([]string, 0, len(desktop.RuleEffects))
	for _, e := range desktop.RuleEffects {
		labels = append(labels, e.Label)
	}

	r.effect = widget.NewSelect(labels, nil)
	r.effect.SetSelected(labels[0])

	expiryLabels := make([]string, 0, len(desktop.RuleExpiries))
	for _, e := range desktop.RuleExpiries {
		expiryLabels = append(expiryLabels, e.Label)
	}

	r.expiry = widget.NewSelect(expiryLabels, nil)
	r.expiry.SetSelected(expiryLabels[0])

	r.check = note("")
	said := newSaid()

	r.matchLine = newChipFlow()
	r.matchConditions = newChipFlow()
	r.matchConditions.Hide()

	r.text = container.NewVBox(field("Match", r.match), note(desktop.MatchNote))
	r.editAsText = kit.Hyperlink(desktop.EditAsTextLabel, func() {
		r.text.Show()
		r.editAsText.Hide()
	})
	r.editAsText.Hide()

	r.buildSelector()

	if existing != nil {
		r.id.SetText(existing.ID)
		r.match.SetText(existing.Match)
		r.reason.SetText(existing.Reason)
		r.effect.SetSelected(desktop.RuleEffectOf(*existing).Label)
		r.showMatch()
	}

	r.match.OnChanged = func(string) {
		r.showMatch()
		r.recheck()
	}
	r.effect.OnChanged = func(string) { r.recheck() }
	r.id.OnChanged = func(string) { r.recheck() }

	if r.requestID != "" && existing == nil {
		r.check.SetText("Proposing a rule from the request…")
		r.start()
	}

	save := widget.NewButton("Save the rule", nil)
	save.Importance = widget.HighImportance
	save.OnTapped = func() {
		save.Disable()
		setSaid(said, "")

		rule := r.candidate()

		r.u.Go(func() {
			_, err := r.rules.SaveToolRule(rule)

			r.u.do(func() {
				if err != nil {
					save.Enable()
					setSaid(said, sentence(err.Error()))

					return
				}

				r.s.close()

				// The Rules page under the sheet drew the rules
				// as they were.
				if r.u.route.Name == desktop.RouteRules {
					r.u.navigate(r.u.route)
				}
			})

			if err == nil {
				r.u.toast("Rule " + rule.ID + " saved.")
			}
		})
	}

	return []fyne.CanvasObject{
		note("A rule answers every request it matches, from now on, without " +
			"asking — while somebody is at this machine. Deny always wins over allow."),
		r.selector,
		idField,
		field("What it does", r.effect),
		field(desktop.RuleMatchesLabel, container.NewVBox(r.matchLine, r.matchConditions)),
		container.NewHBox(r.editAsText),
		r.text,
		r.check,
		reasonField,
		field("How long", r.expiry),
		buttons(save),
		said,
	}
}

// buildSelector makes the argument selector, hidden until the request it
// is for has been read.
func (r *ruleSheet) buildSelector() {
	r.selectorLine = newChipFlow()
	r.pinnedNote = note("")

	r.fewer = widget.NewButtonWithIcon(desktop.FewerArgsLabel, theme.NavigateBackIcon(), func() {
		r.move(-1)
	})
	r.more = widget.NewButtonWithIcon(desktop.MoreArgsLabel, theme.NavigateNextIcon(), func() {
		r.move(1)
	})
	r.more.IconPlacement = widget.ButtonIconTrailingText

	r.selector = container.NewVBox(
		field(desktop.SelectorLabel, r.selectorLine),
		container.NewHBox(r.fewer, r.more),
		r.pinnedNote,
		note(desktop.SelectorNote),
	)
	r.selector.Hide()
}

// start reads the request the rule is written from. One with a command
// line gets the selector, starting where docat's did: the arguments before
// the first flag or identifier pinned. Anything else starts from the rule
// "always allow this" would save.
func (r *ruleSheet) start() {
	r.u.Go(func() {
		result, err := r.rules.ToolRules(r.requestID, nil)

		r.u.do(func() {
			if r.s.closed {
				return
			}

			if err != nil || result.Proposed == nil {
				r.check.SetText("This request is no longer waiting; the rule " +
					"can still be written and saved.")
				r.text.Show()

				return
			}

			sub := result.Subject
			if sub == nil || sub.Command == "" || len(sub.Argv) == 0 {
				r.id.SetText(result.Proposed.ID)
				r.match.SetText(result.Proposed.Match)
				r.recheck()

				return
			}

			r.command, r.argv = sub.Command, sub.Argv
			r.pinned = desktop.ClampPinned(sub.LiteralArgs, sub.Argv)

			r.selector.Show()
			r.text.Hide()
			r.editAsText.Show()
			r.drawSelector()
			r.propose()
		})
	})
}

// move pins one argument fewer or one more. Without a selector, or at
// either end, it does nothing.
func (r *ruleSheet) move(delta int) {
	if r.s.closed || r.argv == nil {
		return
	}

	n := desktop.ClampPinned(r.pinned+delta, r.argv)
	if n == r.pinned {
		return
	}

	r.pinned = n
	r.drawSelector()
	r.propose()
}

// drawSelector draws the command line at the pinned count.
func (r *ruleSheet) drawSelector() {
	r.selectorLine.set(desktop.ArgvSelectorChips(r.command, r.argv, r.pinned)...)
	r.pinnedNote.SetText(desktop.PinnedLine(r.pinned, r.argv))

	enable(r.fewer, r.pinned > 0)
	enable(r.more, r.pinned < len(r.argv))
}

// propose asks the daemon for the rule at the pinned count, and puts its
// match and id in the fields, which runs the live check.
func (r *ruleSheet) propose() {
	r.proposed++
	mine := r.proposed
	n := r.pinned

	r.u.Go(func() {
		result, err := r.rules.ProposeToolRule(r.requestID, n)

		r.u.do(func() {
			if mine != r.proposed || r.s.closed {
				return
			}

			if err != nil {
				r.check.SetText(sentence(err.Error()))

				return
			}

			if result.Proposed == nil {
				return
			}

			r.id.SetText(result.Proposed.ID)
			r.match.SetText(result.Proposed.Match)
		})
	})
}

// showMatch draws the match as it stands as chips, or nothing while it does
// not read.
func (r *ruleSheet) showMatch() {
	m, err := desktop.ParseRuleMatch(r.match.Text)
	if err != nil {
		r.matchLine.set()
		r.matchConditions.set()
		r.matchConditions.Hide()

		return
	}

	line, conditions := desktop.MatchChips(m)

	r.matchLine.set(line...)
	r.matchConditions.set(conditions...)
	kit.ShowIf(r.matchConditions, len(conditions) > 0)
}

// candidate is the rule as the sheet stands.
func (r *ruleSheet) candidate() frontend.ToolRule {
	rule := frontend.ToolRule{ID: r.id.Text, Match: r.match.Text, Reason: r.reason.Text}

	for _, e := range desktop.RuleEffects {
		if e.Label == r.effect.Selected {
			rule.Effect, rule.Class = e.Effect, e.Class
		}
	}

	for _, e := range desktop.RuleExpiries {
		if e.Label == r.expiry.Selected && e.For > 0 {
			at := time.Now().Add(e.For)
			rule.Expires = &at
		}
	}

	return rule
}

// recheck is the live check: each change asks the daemon whether the rule
// as it stands matches the request, and only the latest answer is drawn.
func (r *ruleSheet) recheck() {
	if r.requestID == "" {
		return
	}

	r.checked++
	mine := r.checked
	rule := r.candidate()

	r.u.Go(func() {
		result, err := r.rules.ToolRules(r.requestID, &rule)

		r.u.do(func() {
			if mine != r.checked || r.s.closed {
				return
			}

			if err != nil {
				r.check.SetText(sentence(err.Error()))

				return
			}

			r.check.SetText(desktop.CheckLine(result))
		})
	})
}

// enable enables or disables a button.
func enable(b *widget.Button, on bool) {
	if on {
		b.Enable()
	} else {
		b.Disable()
	}
}
