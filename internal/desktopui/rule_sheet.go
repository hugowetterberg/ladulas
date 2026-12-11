package desktopui

import (
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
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
	u *UI
	// s is where the rule is being written: a sheet over the main window,
	// or the approval card's own place (see answerView.writeRule).
	s         ruleHost
	rules     desktop.Rules
	requestID string

	id, match, reason *widget.Entry
	effect, expiry    *widget.Select
	check             *widget.Label

	// matchLine and matchConditions draw the match as it stands, under
	// matches, which is hidden while the selector shows the same thing.
	matchLine, matchConditions *chipFlow
	matches                    fyne.CanvasObject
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

	// save is the footer's primary button, and said the line above the
	// footer that says why a save failed. The host places the footer.
	save *widget.Button
	said *widget.Label
}

// footer is the rule writer's two buttons, Save as the primary action at
// the right with Cancel beside it.
func (r *ruleSheet) footer(cancel func()) []fyne.CanvasObject {
	c := widget.NewButton("Cancel", cancel)

	return []fyne.CanvasObject{c, r.save}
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
		r.s = sheetHost{s}

		return r.build(existing)
	})

	s.rule = r
	s.dlg.SetButtons(r.footer(s.close))

	if requestID == "" {
		return
	}

	// The arrow keys move the selector while no field has the focus; a
	// focused field keeps them for its cursor. Escape still closes.
	u.Window.Canvas().SetOnTypedKey(r.keys(s.close))
}

// keys is the canvas's key handling while the rule is being written: the
// arrows move the selector, and Escape does leave.
func (r *ruleSheet) keys(leave func()) func(*fyne.KeyEvent) {
	return func(ev *fyne.KeyEvent) {
		switch ev.Name {
		case fyne.KeyEscape:
			leave()
		case fyne.KeyLeft:
			r.move(-1)
		case fyne.KeyRight:
			r.move(1)
		}
	}
}

// ruleHost is where a rule is being written.
type ruleHost interface {
	// isClosed says the rule's place has gone, and an answer arriving for
	// it is dropped.
	isClosed() bool
	// saved is the rule having been saved: the place closes.
	saved()
}

// sheetHost is a rule written in a sheet over the main window.
type sheetHost struct {
	s *sheet
}

func (h sheetHost) isClosed() bool {
	return h.s.closed
}

func (h sheetHost) saved() {
	h.s.close()
}

// inlineHost is a rule written in the approval card's place, in the popup
// or on the request page: the window the request is answered in, so that
// writing the rule never puts a sheet behind a popup that stays on top.
type inlineHost struct {
	closed bool
	leave  func()
}

func (h *inlineHost) isClosed() bool {
	return h.closed
}

func (h *inlineHost) saved() {
	h.leave()
}

// newInlineRule builds the rule writer for a request in place, and leave is
// what takes it away again, saved or not. It returns what to draw and the
// key handling to give the canvas while it is drawn.
func (u *UI) newInlineRule(requestID string, leave func()) (fyne.CanvasObject, func(*fyne.KeyEvent), *inlineHost) {
	rules := u.host.Rules()
	if rules == nil {
		return nil, nil, nil
	}

	host := &inlineHost{leave: leave}
	r := &ruleSheet{u: u, rules: rules, requestID: requestID, s: host}

	parts := append([]fyne.CanvasObject{kit.Subheading(desktop.RuleSheetTitle)}, r.build(nil)...)

	body := container.NewVScroll(kit.Pad(16, 16, kit.PageMargin, kit.PageMargin, container.NewVBox(parts...)))

	// Cancel goes back to the request, still waiting; Save is the primary
	// action, at the right, as it is on the card's own footer.
	buttons := append([]fyne.CanvasObject{layout.NewSpacer()}, r.footer(leave)...)
	foot := container.NewVBox(widget.NewSeparator(),
		kit.Pad(8, 12, kit.PageMargin, kit.PageMargin, container.NewHBox(buttons...)))

	obj := container.NewBorder(nil, foot, nil, nil, body)

	return obj, r.keys(leave), host
}

func (r *ruleSheet) build(existing *frontend.ToolRule) []fyne.CanvasObject {
	var reasonField fyne.CanvasObject

	// A rule's id is the daemon's: proposed with the match, kept when a
	// rule is edited, and assigned on saving when there is none. Nobody
	// types one.
	r.id = widget.NewEntry()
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
	r.said = newSaid()
	said := r.said

	r.matchLine = newChipFlow()
	r.matchConditions = newChipFlow()
	r.matchConditions.Hide()
	r.matches = field(desktop.RuleMatchesLabel, container.NewVBox(r.matchLine, r.matchConditions))

	r.text = container.NewVBox(field("Match", r.match))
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

	if r.requestID != "" && existing == nil {
		r.check.SetText("Proposing a rule from the request…")
		r.start()
	}

	save := widget.NewButton("Save", nil)
	save.Importance = widget.HighImportance
	r.save = save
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

				r.s.saved()

				// The Rules page under the sheet drew the rules
				// as they were.
				if r.u.route.Name == desktop.RouteRules {
					r.u.navigate(r.u.route)
				}
			})

			if err == nil {
				r.u.toast("Rule saved.")
			}
		})
	}

	return []fyne.CanvasObject{
		r.selector,
		container.NewGridWithColumns(2, field("What it does", r.effect), field("How long", r.expiry)),
		r.matches,
		container.NewHBox(r.editAsText),
		r.text,
		r.check,
		reasonField,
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
			if r.s.isClosed() {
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
			r.matches.Hide()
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
	if r.s.isClosed() || r.argv == nil {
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
			if mine != r.proposed || r.s.isClosed() {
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
			if mine != r.checked || r.s.isClosed() {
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
