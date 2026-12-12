package kit

import (
	"sync"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// Hint is a small warning triangle that says its text when the pointer is
// over it, or when it is tapped: a caveat about the value beside it, kept
// out of the way until somebody wants it.
//
// Fyne has no tooltips, and its pop-up is no stand-in for one: a pop-up
// covers the whole canvas to catch the tap that dismisses it, so the
// pointer leaves the triangle the moment the pop-up appears, the triangle
// hides it, the pointer is back over the triangle, and the tip flickers for
// as long as the pointer moves. So the tip is drawn into the window's tip
// layer (WithTips), which lies over everything else and catches nothing.
//
// The text is the whole of what the triangle means, so it is never only
// colour. Use it on the UI goroutine.
type Hint struct {
	widget.BaseWidget

	text string
	// tag, when set, is drawn as a small amber pill in place of the
	// triangle: whose word a value is, in two or three words, with the
	// whole of it in the tip.
	tag string
	tip fyne.CanvasObject
	// layer is the layer the tip is in while it is shown.
	layer *fyne.Container
}

// hintSize is the triangle's size: a little under the text it sits by.
const hintSize = 14

// hintWidth is the widest the tip's text gets before it wraps.
const hintWidth = 300

// tipLayers are the windows' tip layers, by canvas.
var tipLayers sync.Map

// WithTips lays a window's content out under a layer for hints to draw
// their tips in, and registers that layer for the window's canvas. Use what
// it returns as the window's content; DropTips forgets the layer when the
// window goes.
func WithTips(w fyne.Window, content fyne.CanvasObject) fyne.CanvasObject {
	layer := container.NewWithoutLayout()
	tipLayers.Store(w.Canvas(), layer)

	return container.NewStack(content, layer)
}

// DropTips forgets a window's tip layer.
func DropTips(w fyne.Window) {
	tipLayers.Delete(w.Canvas())
}

// NewHint makes a warning triangle saying text.
func NewHint(text string) *Hint {
	h := &Hint{text: text}
	h.ExtendBaseWidget(h)

	return h
}

// NewTagHint makes a hint drawn as a tag saying tag, whose tip says text:
// "headless says", over "Reported by headless. Nothing here can check it."
func NewTagHint(tag, text string) *Hint {
	h := &Hint{text: text, tag: tag}
	h.ExtendBaseWidget(h)

	return h
}

// Tag is the hint's tag, empty for a triangle.
func (h *Hint) Tag() string {
	return h.tag
}

// Text is what the hint says.
func (h *Hint) Text() string {
	return h.text
}

// CreateRenderer implements fyne.Widget.
func (h *Hint) CreateRenderer() fyne.WidgetRenderer {
	if h.tag != "" {
		pill := NewPill(h.tag)
		pill.SetTone(ToneCount)

		return widget.NewSimpleRenderer(container.NewCenter(pill))
	}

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
// hover.
func (h *Hint) Tapped(*fyne.PointEvent) {
	if h.layer != nil {
		h.hide()

		return
	}

	h.show()
}

func (h *Hint) show() {
	if h.layer != nil {
		return
	}

	app := fyne.CurrentApp()
	if app == nil {
		return
	}

	c := app.Driver().CanvasForObject(h)
	if c == nil {
		return
	}

	found, ok := tipLayers.Load(c)
	if !ok {
		return
	}

	layer, ok := found.(*fyne.Container)
	if !ok {
		return
	}

	label := widget.NewLabel(h.text)
	label.Wrapping = fyne.TextWrapWord

	width := min(hintWidth, fyne.MeasureText(h.text, theme.TextSize(), fyne.TextStyle{}).Width+
		2*theme.InnerPadding()+2)
	label.Resize(fyne.NewSize(width, label.MinSize().Height))

	size := fyne.NewSize(width, label.MinSize().Height)
	tip := container.NewStack(NewSurface(theme.ColorNameOverlayBackground, ColorNameBorder, 8), label)

	driver := app.Driver()
	at := driver.AbsolutePositionForObject(h).
		Subtract(driver.AbsolutePositionForObject(layer)).
		AddXY(0, h.Size().Height+4)

	// Kept inside the window: a triangle at the right edge opens leftwards.
	if over := at.X + size.Width - layer.Size().Width; over > 0 {
		at.X = max(at.X-over, 0)
	}

	tip.Move(at)
	tip.Resize(size)

	layer.Add(tip)
	h.tip, h.layer = tip, layer
}

func (h *Hint) hide() {
	if h.layer == nil {
		return
	}

	h.layer.Remove(h.tip)
	h.tip, h.layer = nil, nil
}
