package kit

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// Hint is a small warning triangle that says its text when the pointer is
// over it, or when it is tapped: a caveat about the value beside it, kept
// out of the way until somebody wants it. Fyne has no tooltips, so this is
// one: a pop-up under the triangle that goes when the pointer leaves, or at
// the next tap anywhere.
//
// The text is the whole of what the triangle means, so it is never only
// colour: the pop-up says it in words. Use it on the UI goroutine.
type Hint struct {
	widget.BaseWidget

	text string
	pop  *widget.PopUp
}

// hintSize is the triangle's size: a little under the text it sits by.
const hintSize = 14

// hintWidth is the widest the pop-up's text gets before it wraps.
const hintWidth = 300

// NewHint makes a warning triangle saying text.
func NewHint(text string) *Hint {
	h := &Hint{text: text}
	h.ExtendBaseWidget(h)

	return h
}

// Text is what the hint says.
func (h *Hint) Text() string {
	return h.text
}

// CreateRenderer implements fyne.Widget.
func (h *Hint) CreateRenderer() fyne.WidgetRenderer {
	icon := NewIconView(IconAlert, theme.ColorNameWarning, hintSize)

	return widget.NewSimpleRenderer(container.NewCenter(icon))
}

// MouseIn implements desktop.Hoverable.
func (h *Hint) MouseIn(*desktop.MouseEvent) {
	h.show()
}

// MouseMoved implements desktop.Hoverable.
func (h *Hint) MouseMoved(*desktop.MouseEvent) {}

// MouseOut implements desktop.Hoverable.
func (h *Hint) MouseOut() {
	h.hide()
}

// Tapped implements fyne.Tappable: the hint for a pointer that cannot
// hover, and a way to keep it up.
func (h *Hint) Tapped(*fyne.PointEvent) {
	if h.pop != nil && h.pop.Visible() {
		h.hide()

		return
	}

	h.show()
}

func (h *Hint) show() {
	app := fyne.CurrentApp()
	if app == nil {
		return
	}

	c := app.Driver().CanvasForObject(h)
	if c == nil {
		return
	}

	label := widget.NewLabel(h.text)
	label.Wrapping = fyne.TextWrapWord

	width := min(hintWidth, fyne.MeasureText(h.text, theme.TextSize(), fyne.TextStyle{}).Width+
		2*theme.InnerPadding()+2)
	label.Resize(fyne.NewSize(width, label.MinSize().Height))

	if h.pop != nil {
		h.pop.Hide()
	}

	h.pop = widget.NewPopUp(label, c)

	size := fyne.NewSize(width, label.MinSize().Height)
	at := app.Driver().AbsolutePositionForObject(h).AddXY(0, h.Size().Height+4)

	// Kept on the canvas: a triangle at the right edge opens leftwards.
	if over := at.X + size.Width + 2*theme.Padding() - c.Size().Width; over > 0 {
		at.X = max(at.X-over, 0)
	}

	h.pop.ShowAtPosition(at)
	h.pop.Resize(size)
}

func (h *Hint) hide() {
	if h.pop != nil {
		h.pop.Hide()
		h.pop = nil
	}
}
