package desktopui

import (
	"strconv"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// The grant picker: "approve for a while", asked as the two questions it is
// (decision V) — who the promise is made to, and how long it runs.
//
// It lays out desktop.GrantModel and keeps none of its own state. The length
// is a toggle of the lengths the policy suggests, inside the longest the
// offer allows; "Other…" opens an hour and a minute field for any length
// inside it, which is decision V's clock. The reaches are then the buttons
// that answer: one per reach, saying in the words the log will use what it
// would promise ("Approve for 1 hour"), and pressable only while the length
// is inside the offer's bounds. The bridge enforces the same bounds again.
//
// Until 2026-12-12 a reach opened the length under it and a third button
// confirmed: three presses for the answer given most often. The toggle makes
// it one without taking the clock away. Decision X's trust note is not here:
// the answer view draws it under the section.

// otherLength is the toggle's last choice, which opens the clock.
const otherLength = "Other…"

// grantPicker is one card's picker. Use it on the UI goroutine.
type grantPicker struct {
	model  *desktop.GrantModel
	answer func(bridge.AnswerBody)

	// obj is the section.
	obj *fyne.Container

	// places is the toggle of where the promise is kept, nil when there is
	// nothing to choose (decision BY).
	places *kit.Toggle

	// lengths is the toggle and seconds what each of its choices is, 0 for
	// Other.
	lengths *kit.Toggle
	seconds []int64

	// options are the reach buttons. On a grant-only request they are the
	// approval and are drawn as one (decision AO).
	options []*answerButton

	// clock is the hour and minute fields, shown for Other.
	clock   *fyne.Container
	hours   *escSelect
	minutes *escSelect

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

	heading := "Or approve for a while"
	if model.Prominent {
		heading = "Approve for a while"
	}

	// The lengths worth one press, inside the offer, and the clock for the
	// rest.
	var labels []string

	for _, s := range model.Suggestions {
		if s < 60 || s > model.MaxSeconds {
			continue
		}

		g.seconds = append(g.seconds, s)
		labels = append(labels, shortLength(s))
	}

	g.seconds = append(g.seconds, 0)
	labels = append(labels, otherLength)

	g.lengths = kit.NewToggle(labels, g.lengthChosen)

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

	g.clock = container.NewHBox(container.NewCenter(kit.Muted("For")), g.hours, g.minutes)

	// The toggle starts on the model's length when it is one of the
	// suggestions, and on Other with the clock open when it is not.
	g.lengths.SetSelected(len(g.seconds) - 1)

	for i, s := range g.seconds {
		if s == model.Seconds() {
			g.lengths.SetSelected(i)
		}
	}

	kit.ShowIf(g.clock, g.seconds[g.lengths.Selected] == 0)

	options := make([]fyne.CanvasObject, 0, len(model.Reaches))

	for _, reach := range model.Reaches {
		scope := reach.Scope

		style := kit.ButtonOption
		if model.Prominent {
			style = kit.ButtonPrimary
		}

		b := newAnswerButton(sentence(reach.Label), style, func() {
			g.approve(scope)
		}, escape)

		g.options = append(g.options, b)
		options = append(options, b)
	}

	head := container.NewBorder(nil, nil, container.NewCenter(kit.SectionLabel(heading)),
		container.NewCenter(g.lengths))

	g.obj = container.NewVBox(head, container.NewGridWithColumns(max(len(options), 1), options...), g.clock)

	// The request reached this machine by more than one road, so the promise
	// could be kept on more than one machine: this one when it holds the
	// key, or a machine that passed it on (decision BY).
	if len(model.Places) > 1 {
		names := make([]string, 0, len(model.Places))

		for _, place := range model.Places {
			name := place.Name
			if place.Here {
				name = "this machine"
			}

			names = append(names, name)
		}

		g.places = kit.NewToggle(names, model.ChoosePlace)
		g.places.SetSelected(model.Place())

		g.obj.Add(container.NewHBox(container.NewCenter(kit.Muted("Keep it on")), g.places))
	}

	g.refresh()

	return &g
}

// shortLength is a suggestion on the toggle: "15 min", "1 hour".
func shortLength(seconds int64) string {
	d := time.Duration(seconds) * time.Second

	switch {
	case d < time.Hour && d%time.Minute == 0:
		return strconv.FormatInt(int64(d/time.Minute), 10) + " min"
	case d == time.Hour:
		return "1 hour"
	case d%time.Hour == 0:
		return strconv.FormatInt(int64(d/time.Hour), 10) + " hours"
	}

	return bridge.HumanDuration(d)
}

// lengthChosen is somebody choosing on the toggle.
func (g *grantPicker) lengthChosen(i int) {
	if i < 0 || i >= len(g.seconds) {
		return
	}

	other := g.seconds[i] == 0
	if !other {
		g.model.SetSeconds(g.seconds[i])
	}

	kit.ShowIf(g.clock, other)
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

// refresh sets the fields and the reach buttons from the model. The minute
// field is offered only the minutes the hours leave room for, and a reach is
// pressable only for a length inside the offer.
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

	seconds := g.model.Seconds()
	inside := seconds >= 60 && seconds <= g.model.MaxSeconds

	for _, b := range g.options {
		b.Detail = g.model.Label()
		setDisabled(b, !inside)
		b.Refresh()
	}
}

// approve is a reach button: the promise to that reach for the length as it
// stands.
func (g *grantPicker) approve(scope string) {
	if err := g.model.Choose(scope); err != nil {
		return
	}

	body, err := g.model.Answer()
	if err != nil {
		return
	}

	g.answer(body)
}

// option is the reach button for a scope, nil when the offer has none.
func (g *grantPicker) option(scope string) *widget.Button {
	for i, reach := range g.model.Reaches {
		if reach.Scope == scope {
			return &g.options[i].Button.Button
		}
	}

	return nil
}

// disable turns off everything in the picker that answers or changes the
// answer while an answer is on its way, and back on when it failed.
func (g *grantPicker) disable(on bool) {
	setDisabled(g.lengths, on)

	if g.places != nil {
		setDisabled(g.places, on)
	}

	setDisabled(g.hours, on)
	setDisabled(g.minutes, on)

	if on {
		for _, b := range g.options {
			b.Disable()
		}

		return
	}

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
