package desktopui

import (
	"image/color"
	"strconv"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// The grant picker: "approve for a while", asked as the two questions it is
// (decision V) — who the promise is made to, and then how long it runs.
//
// It lays out desktop.GrantModel and keeps none of its own state: the reach
// buttons choose, the hour and minute fields set the length and are only
// ever offered what the model allows, a suggestion sets both at once, and
// the confirming button says what it would promise in the words the log
// will use and is pressable only inside the offer's bounds. The bridge
// enforces the same bounds again. Decision X's trust note is not here: it
// is prose to read before promising, and the card draws it in the body.

// grantPicker is one card's picker. Use it on the UI goroutine.
type grantPicker struct {
	model  *desktop.GrantModel
	answer func(bridge.AnswerBody)

	// reach are the reach buttons. On a grant-only request they are the
	// approval and the footer draws them beside Deny (decision AO);
	// otherwise they are a quieter row of their own.
	reach []*answerButton

	// picker is the length, shown once a reach is chosen.
	picker  *fyne.Container
	promise *widget.Label
	hours   *escSelect
	minutes *escSelect
	chips   []*widget.Button
	confirm *answerButton

	// setting says the fields are being set from the model, so that what
	// they report back is not taken for somebody's choice.
	setting bool
}

// newGrantPicker builds the picker for a card's offer, or nil when nothing
// may be promised. escape is what Escape does in its fields.
func newGrantPicker(answer desktop.AnswerModel, send func(bridge.AnswerBody),
	escape func(),
) *grantPicker {
	model := desktop.NewGrantModel(answer)
	if model == nil {
		return nil
	}

	g := grantPicker{model: model, answer: send}

	for _, reach := range model.Reaches {
		scope := reach.Scope

		b := newAnswerButton(reach.Label, kit.ButtonSecondary, func() {
			g.choose(scope)
		}, escape)
		b.Icon = kit.ThemedIcon(kit.IconHistory, theme.ColorNameForeground)

		if model.Prominent {
			b.Style = kit.ButtonPrimary
			b.Icon = kit.LineIcon(kit.IconHistory, color.White, 2)
		}

		g.reach = append(g.reach, b)
	}

	g.promise = widget.NewLabel("")
	g.promise.Wrapping = fyne.TextWrapWord

	g.hours = newEscSelect(func(string) {
		g.lengthChanged()
	}, escape)
	g.minutes = newEscSelect(func(string) {
		g.lengthChanged()
	}, escape)

	hours := make([]string, 0, model.MaxHours()+1)
	for h := range model.MaxHours() + 1 {
		hours = append(hours, strconv.FormatInt(h, 10)+" h")
	}

	g.hours.Options = hours

	row := []fyne.CanvasObject{g.hours, g.minutes}

	for _, seconds := range model.Suggestions {
		chip := widget.NewButton(bridge.HumanDuration(time.Duration(seconds)*time.Second), func() {
			g.model.SetSeconds(seconds)
			g.refresh()
		})
		chip.Importance = widget.LowImportance

		g.chips = append(g.chips, chip)
		row = append(row, chip)
	}

	g.confirm = newAnswerButton("", kit.ButtonPrimary, g.approve, escape)

	g.picker = container.NewVBox(g.promise, container.NewHBox(row...),
		container.NewHBox(g.confirm))
	g.picker.Hide()

	g.refresh()

	return &g
}

// choose picks a reach, which is what opens the length.
func (g *grantPicker) choose(scope string) {
	if err := g.model.Choose(scope); err != nil {
		return
	}

	for i, b := range g.reach {
		// The chosen reach is marked as chosen; on a grant-only request
		// every reach is an approval and stays coloured like one, and the
		// promise over the length says which was picked.
		b.Selected = g.model.Reaches[i].Scope == scope
		b.Style = kit.ButtonSecondary
		b.Icon = kit.ThemedIcon(kit.IconHistory, theme.ColorNameForeground)

		if g.model.Prominent || b.Selected {
			b.Style = kit.ButtonPrimary
			b.Icon = kit.LineIcon(kit.IconHistory, color.White, 2)
		}

		b.Refresh()
	}

	g.promise.SetText(g.model.Promise())
	g.picker.Show()
	g.refresh()
}

// lengthChanged is somebody moving a field.
func (g *grantPicker) lengthChanged() {
	if g.setting {
		return
	}

	g.model.SetLength(int64(max(g.hours.SelectedIndex(), 0)),
		int64(max(g.minutes.SelectedIndex(), 0)))
	g.refresh()
}

// refresh sets the fields and the confirming button from the model. The
// minute field is offered only the minutes the hours leave room for.
func (g *grantPicker) refresh() {
	g.setting = true
	defer func() {
		g.setting = false
	}()

	hours, minutes := g.model.Length()

	options := make([]string, 0, g.model.MaxMinutes()+1)
	for m := range g.model.MaxMinutes() + 1 {
		options = append(options, strconv.FormatInt(m, 10)+" min")
	}

	g.minutes.SetOptions(options)
	g.hours.SetSelectedIndex(int(hours))
	g.minutes.SetSelectedIndex(int(minutes))

	g.confirm.SetText(g.model.Label())

	if g.model.Enabled() {
		g.confirm.Enable()
	} else {
		g.confirm.Disable()
	}
}

// approve is the confirming button.
func (g *grantPicker) approve() {
	body, err := g.model.Answer()
	if err != nil {
		return
	}

	g.answer(body)
}

// disable turns off everything in the picker that answers or changes the
// answer while an answer is on its way, and back on when it failed.
func (g *grantPicker) disable(on bool) {
	for _, b := range g.reach {
		setDisabled(b, on)
	}

	for _, chip := range g.chips {
		setDisabled(chip, on)
	}

	if on {
		g.confirm.Disable()
		g.hours.Disable()
		g.minutes.Disable()

		return
	}

	g.hours.Enable()
	g.minutes.Enable()
	g.refresh()
}

// disableable is a widget that can be turned off.
type disableable interface {
	Enable()
	Disable()
}

func setDisabled(w disableable, on bool) {
	if on {
		w.Disable()

		return
	}

	w.Enable()
}
