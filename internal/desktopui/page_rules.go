package desktopui

import (
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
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

// rulesPage lists the rules, says whether they are answering, and holds the
// read-only switch. Call it on the UI goroutine.
func (u *UI) rulesPage(in bridge.InstanceView) fyne.CanvasObject {
	holder := container.NewStack(page(kit.Heading(desktop.RulesTitle), kit.Muted("Reading the rules…")))

	rules := u.host.Rules()
	if rules == nil {
		return page(kit.Heading(desktop.RulesTitle),
			kit.Wrapped("This window cannot reach the tool rules."))
	}

	u.Go(func() {
		list, err := rules.ToolRules("", nil)

		u.do(func() {
			if u.page != holder {
				return
			}

			holder.Objects = []fyne.CanvasObject{u.rulesBody(in, list, err)}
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

	rows := make([]fyne.CanvasObject, 0, len(list.Rules))
	now := time.Now()

	for _, rule := range list.Rules {
		title, detail := desktop.RuleRow(rule, now)

		edit := widget.NewButton("Edit", func() {
			u.openRuleSheet("", &rule)
		})
		edit.Importance = widget.LowImportance

		remove := widget.NewButton("Delete", func() {
			u.Confirm("Delete "+rule.ID+"?",
				"Requests it answered will be asked about again.", "Delete", func() {
					u.Go(func() {
						_, err := u.host.Rules().DeleteToolRule(rule.ID)

						if err != nil {
							u.toast(sentence(err.Error()))

							return
						}

						u.do(func() {
							u.navigate(desktop.Route{Name: desktop.RouteRules})
						})
					})
				})
		})
		remove.Importance = widget.DangerImportance

		name := kit.Bold(title)
		name.Truncation = fyne.TextTruncateEllipsis

		text := container.New(kit.HeadBody{}, name, kit.Wrapped(detail))

		rows = append(rows, container.NewBorder(nil, nil, nil,
			kit.InsetTrailing(container.NewHBox(edit, remove)), text))
	}

	if len(rows) == 0 {
		rows = append(rows, note("No rules yet. Write one from a tool request, "+
			"or start one here."))
	}

	add := widget.NewButton(desktop.NewRuleLabel, func() {
		u.openRuleSheet("", nil)
	})

	return page(
		kit.Heading(desktop.RulesTitle),
		kit.Wrapped(desktop.RulesNote),
		kit.Section("Who answers", presence,
			container.New(kit.HeadBody{}, kit.InsetLeading(readOnly), note(desktop.ReadOnlyNote))),
		kit.Section(titled("Rules", len(list.Rules)), list.Path, rows...),
		// On the page rather than on a card: lined up with the cards' edges.
		container.NewHBox(add),
		u.executionSection(),
	)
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

// openRuleSheet writes a rule: from the request with the given id, starting
// from the rule proposed for it and checked against it as it is typed, or
// from an existing rule, or from nothing. Call it on the UI goroutine.
func (u *UI) openRuleSheet(requestID string, existing *frontend.ToolRule) {
	rules := u.host.Rules()
	if rules == nil {
		return
	}

	u.openSheet(desktop.RuleSheetTitle, func(s *sheet) []fyne.CanvasObject {
		id, idField := textField("Name", "gh-pr-view", "")

		match := widget.NewMultiLineEntry()
		match.SetMinRowsVisible(5)
		match.TextStyle = fyne.TextStyle{Monospace: true}

		reason, reasonField := textField("Reason, shown when it denies", "", "")

		labels := make([]string, 0, len(desktop.RuleEffects))
		for _, e := range desktop.RuleEffects {
			labels = append(labels, e.Label)
		}

		effect := widget.NewSelect(labels, nil)
		effect.SetSelected(labels[0])

		expiryLabels := make([]string, 0, len(desktop.RuleExpiries))
		for _, e := range desktop.RuleExpiries {
			expiryLabels = append(expiryLabels, e.Label)
		}

		expiry := widget.NewSelect(expiryLabels, nil)
		expiry.SetSelected(expiryLabels[0])

		check := note("")
		said := newSaid()

		if existing != nil {
			id.SetText(existing.ID)
			match.SetText(existing.Match)
			reason.SetText(existing.Reason)
			effect.SetSelected(desktop.RuleEffectOf(*existing).Label)
		}

		candidate := func() frontend.ToolRule {
			rule := frontend.ToolRule{ID: id.Text, Match: match.Text, Reason: reason.Text}

			for _, e := range desktop.RuleEffects {
				if e.Label == effect.Selected {
					rule.Effect, rule.Class = e.Effect, e.Class
				}
			}

			for _, e := range desktop.RuleExpiries {
				if e.Label == expiry.Selected && e.For > 0 {
					at := time.Now().Add(e.For)
					rule.Expires = &at
				}
			}

			return rule
		}

		// The live check: each change asks the daemon whether the rule
		// as it stands matches the request, and only the latest answer
		// is drawn.
		var asked int

		recheck := func() {
			if requestID == "" {
				return
			}

			asked++
			mine := asked
			rule := candidate()

			u.Go(func() {
				result, err := rules.ToolRules(requestID, &rule)

				u.do(func() {
					if mine != asked || s.closed {
						return
					}

					if err != nil {
						check.SetText(sentence(err.Error()))

						return
					}

					check.SetText(desktop.CheckLine(result))
				})
			})
		}

		match.OnChanged = func(string) { recheck() }
		effect.OnChanged = func(string) { recheck() }
		id.OnChanged = func(string) { recheck() }

		if requestID != "" && existing == nil {
			check.SetText("Proposing a rule from the request…")

			u.Go(func() {
				result, err := rules.ToolRules(requestID, nil)

				u.do(func() {
					if s.closed {
						return
					}

					if err != nil || result.Proposed == nil {
						check.SetText("This request is no longer waiting; the rule " +
							"can still be written and saved.")

						return
					}

					id.SetText(result.Proposed.ID)
					match.SetText(result.Proposed.Match)
					recheck()
				})
			})
		}

		save := widget.NewButton("Save the rule", nil)
		save.Importance = widget.HighImportance
		save.OnTapped = func() {
			save.Disable()
			setSaid(said, "")

			rule := candidate()

			u.Go(func() {
				_, err := rules.SaveToolRule(rule)

				u.do(func() {
					if err != nil {
						save.Enable()
						setSaid(said, sentence(err.Error()))

						return
					}

					s.close()
				})

				if err == nil {
					u.toast("Rule " + rule.ID + " saved.")
				}
			})
		}

		return []fyne.CanvasObject{
			note("A rule answers every request it matches, from now on, without " +
				"asking — while somebody is at this machine. Deny always wins over allow."),
			idField,
			field("What it does", effect),
			field("Match", match),
			note(desktop.MatchNote),
			check,
			reasonField,
			field("How long", expiry),
			buttons(save),
			said,
		}
	})
}
