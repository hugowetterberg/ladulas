package desktopui

import (
	"strconv"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
)

// clockPicker lays out desktop.Clock: an hour and a minute field, each only
// ever offered what the clock allows, the lengths worth one press, and the
// confirming button saying what it would do, pressable only inside the
// bounds. It is the grant picker's length without the reach, for the two
// sheets that ask the same question: how much longer a promise runs, and how
// long a signing request waits. Use it on the UI goroutine.
type clockPicker struct {
	clock *desktop.Clock
	obj   fyne.CanvasObject

	hours   *widget.Select
	minutes *widget.Select
	chips   []*widget.Button
	confirm *widget.Button

	// setting says the fields are being set from the clock, so that what
	// they report back is not taken for somebody's choice.
	setting bool
}

func newClockPicker(label string, clock *desktop.Clock, confirm func()) *clockPicker {
	c := clockPicker{clock: clock}

	c.hours = widget.NewSelect(nil, func(string) {
		c.changed()
	})
	c.minutes = widget.NewSelect(nil, func(string) {
		c.changed()
	})

	hours := make([]string, 0, clock.MaxHours()+1)
	for h := range clock.MaxHours() + 1 {
		hours = append(hours, strconv.FormatInt(h, 10)+" h")
	}

	c.hours.Options = hours

	chips := make([]fyne.CanvasObject, 0, len(clock.Suggestions))

	for _, suggestion := range clock.Suggestions {
		seconds := suggestion.Seconds

		chip := widget.NewButton(suggestion.Label, func() {
			c.clock.SetSeconds(seconds)
			c.refresh()
		})

		c.chips = append(c.chips, chip)
		chips = append(chips, chip)
	}

	c.confirm = widget.NewButton("", confirm)
	c.confirm.Importance = widget.HighImportance

	c.obj = container.NewVBox(
		field(label, container.NewHBox(c.hours, c.minutes)),
		kit.InsetLeading(container.NewGridWrap(fyne.NewSize(150, 36), chips...)),
	)

	c.refresh()

	return &c
}

// changed is somebody moving a field.
func (c *clockPicker) changed() {
	if c.setting {
		return
	}

	c.clock.SetLength(int64(max(c.hours.SelectedIndex(), 0)),
		int64(max(c.minutes.SelectedIndex(), 0)))
	c.refresh()
}

// refresh sets the fields and the button from the clock. The minute field is
// offered only the minutes the hours leave room for.
func (c *clockPicker) refresh() {
	c.setting = true
	defer func() {
		c.setting = false
	}()

	hours, minutes := c.clock.Length()

	options := make([]string, 0, c.clock.MaxMinutes()+1)
	for m := range c.clock.MaxMinutes() + 1 {
		options = append(options, strconv.FormatInt(m, 10)+" min")
	}

	c.minutes.SetOptions(options)
	c.hours.SetSelectedIndex(int(hours))
	c.minutes.SetSelectedIndex(int(minutes))

	c.confirm.SetText(c.clock.Label())
	setDisabled(c.confirm, !c.clock.Enabled())
}

// busy turns everything off while the call is on its way, and back on when
// it failed.
func (c *clockPicker) busy(on bool) {
	setDisabled(c.hours, on)
	setDisabled(c.minutes, on)

	for _, chip := range c.chips {
		setDisabled(chip, on)
	}

	if on {
		c.confirm.Disable()

		return
	}

	c.refresh()
}
