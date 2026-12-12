package kit

import (
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// Toggle is a small row of choices in a pill, one of them chosen: "15 min ·
// 1 hour". The chosen one is lifted out in the page's colour; the rest are
// muted letters. Left and Right move the choice while it has the focus.
//
// It is for a handful of short words. A choice that needs explaining is a
// row of ButtonOption buttons instead. Use it on the UI goroutine.
type Toggle struct {
	widget.DisableableWidget

	// Options are the choices, Selected the index of the chosen one.
	Options  []string
	Selected int
	// OnChanged is called with the index when somebody changes it.
	OnChanged func(int)

	hovered int
	focused bool
}

var (
	_ fyne.Tappable     = (*Toggle)(nil)
	_ fyne.Focusable    = (*Toggle)(nil)
	_ desktop.Hoverable = (*Toggle)(nil)
)

// The pill's insides.
const (
	toggleInset = 3
	togglePadX  = 10
	toggleItemH = 22
)

// NewToggle makes a toggle with the first option chosen.
func NewToggle(options []string, changed func(int)) *Toggle {
	t := &Toggle{Options: options, OnChanged: changed, hovered: -1}
	t.ExtendBaseWidget(t)

	return t
}

// SetSelected chooses an option without calling OnChanged.
func (t *Toggle) SetSelected(i int) {
	if i < 0 || i >= len(t.Options) {
		return
	}

	t.Selected = i
	t.Refresh()
}

func (t *Toggle) choose(i int) {
	if t.Disabled() || i < 0 || i >= len(t.Options) || i == t.Selected {
		return
	}

	t.Selected = i
	t.Refresh()

	if t.OnChanged != nil {
		t.OnChanged(i)
	}
}

func (t *Toggle) itemWidth(i int) float32 {
	return fyne.MeasureText(t.Options[i], theme.CaptionTextSize()+1, fyne.TextStyle{Bold: true}).Width +
		2*togglePadX
}

// at is the option under x, or -1.
func (t *Toggle) at(x float32) int {
	left := float32(toggleInset)

	for i := range t.Options {
		w := t.itemWidth(i)
		if x >= left && x < left+w {
			return i
		}

		left += w
	}

	return -1
}

// Tapped implements fyne.Tappable.
func (t *Toggle) Tapped(ev *fyne.PointEvent) {
	t.choose(t.at(ev.Position.X))
}

// MouseIn implements desktop.Hoverable.
func (t *Toggle) MouseIn(ev *desktop.MouseEvent) {
	t.MouseMoved(ev)
}

// MouseMoved implements desktop.Hoverable.
func (t *Toggle) MouseMoved(ev *desktop.MouseEvent) {
	if i := t.at(ev.Position.X); i != t.hovered {
		t.hovered = i
		t.Refresh()
	}
}

// MouseOut implements desktop.Hoverable.
func (t *Toggle) MouseOut() {
	t.hovered = -1
	t.Refresh()
}

// Cursor implements desktop.Cursorable.
func (t *Toggle) Cursor() desktop.Cursor {
	return desktop.PointerCursor
}

// FocusGained implements fyne.Focusable.
func (t *Toggle) FocusGained() {
	t.focused = true
	t.Refresh()
}

// FocusLost implements fyne.Focusable.
func (t *Toggle) FocusLost() {
	t.focused = false
	t.Refresh()
}

// TypedRune implements fyne.Focusable.
func (t *Toggle) TypedRune(rune) {}

// TypedKey implements fyne.Focusable: Left and Right move the choice.
func (t *Toggle) TypedKey(ev *fyne.KeyEvent) {
	switch ev.Name {
	case fyne.KeyLeft:
		t.choose(t.Selected - 1)
	case fyne.KeyRight:
		t.choose(t.Selected + 1)
	}
}

// CreateRenderer implements fyne.Widget.
func (t *Toggle) CreateRenderer() fyne.WidgetRenderer {
	r := &toggleRenderer{t: t, bg: canvas.NewRectangle(color.Transparent)}
	r.Refresh()

	return r
}

type toggleRenderer struct {
	t *Toggle

	bg    *canvas.Rectangle
	pills []*canvas.Rectangle
	texts []*canvas.Text
}

func (r *toggleRenderer) MinSize() fyne.Size {
	w := float32(2 * toggleInset)

	for i := range r.t.Options {
		w += r.t.itemWidth(i)
	}

	return fyne.NewSize(w, toggleItemH+2*toggleInset)
}

func (r *toggleRenderer) Layout(size fyne.Size) {
	r.bg.Resize(size)
	r.bg.CornerRadius = size.Height / 2

	left := float32(toggleInset)

	for i := range r.pills {
		w := r.t.itemWidth(i)

		r.pills[i].Move(fyne.NewPos(left, toggleInset))
		r.pills[i].Resize(fyne.NewSize(w, size.Height-2*toggleInset))
		r.pills[i].CornerRadius = (size.Height - 2*toggleInset) / 2

		th := r.texts[i].MinSize()
		r.texts[i].Move(fyne.NewPos(left, (size.Height-th.Height)/2))
		r.texts[i].Resize(fyne.NewSize(w, th.Height))

		left += w
	}
}

func (r *toggleRenderer) Refresh() {
	t := r.t

	for len(r.pills) < len(t.Options) {
		r.pills = append(r.pills, canvas.NewRectangle(color.Transparent))

		text := canvas.NewText("", color.Black)
		text.Alignment = fyne.TextAlignCenter
		text.TextStyle = fyne.TextStyle{Bold: true}
		r.texts = append(r.texts, text)
	}

	r.pills, r.texts = r.pills[:len(t.Options)], r.texts[:len(t.Options)]

	r.bg.FillColor = theme.Color(ColorNameSidebar)
	r.bg.StrokeWidth = 0

	if t.focused {
		r.bg.StrokeColor = theme.Color(theme.ColorNamePrimary)
		r.bg.StrokeWidth = 2
	}

	for i, option := range t.Options {
		pill, text := r.pills[i], r.texts[i]

		text.Text = option
		text.TextSize = theme.CaptionTextSize() + 1
		pill.FillColor = color.Transparent
		text.Color = theme.Color(theme.ColorNamePlaceHolder)

		switch {
		case i == t.Selected:
			pill.FillColor = theme.Color(theme.ColorNameBackground)
			text.Color = theme.Color(theme.ColorNameForeground)
		case i == t.hovered && !t.Disabled():
			text.Color = theme.Color(theme.ColorNameForeground)
		}

		if t.Disabled() {
			text.Color = theme.Color(theme.ColorNameDisabled)
		}
	}

	r.Layout(t.Size())

	for _, o := range r.Objects() {
		o.Refresh()
	}
}

func (r *toggleRenderer) Objects() []fyne.CanvasObject {
	objs := []fyne.CanvasObject{r.bg}

	for i := range r.pills {
		objs = append(objs, r.pills[i], r.texts[i])
	}

	return objs
}

func (r *toggleRenderer) Destroy() {
	// Nothing to release.
}
