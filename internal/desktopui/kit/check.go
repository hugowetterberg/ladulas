package kit

import (
	"image/color"
	"math"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// Check is a check box that draws itself (the touch and feedback kit): ticked,
// the box pops a little past its size and settles, and the tick strokes in;
// held down, the box shrinks under the pointer.
//
// Everything it does happens to the box. Nothing tints the row or flashes
// behind it — Fyne's own check lights a circle behind the box under the
// pointer and on focus, which reads as the whole row being pressed, and that
// was the one change asked of the design: the feedback stays on the box
// itself. Focus is a ring round the box.
//
// It is a widget.Check with its own renderer, so OnChanged, SetChecked,
// Disable and Space are Fyne's. Use it on the UI goroutine.
type Check struct {
	widget.Check

	hovered bool
	pressed bool
	focused bool

	// scale is the box's size against its rest, tick how much of the
	// tick is drawn, and drawn the state they were last animated to.
	scale float32
	tick  float32
	drawn bool

	popAnim   *fyne.Animation
	pressAnim *fyne.Animation
}

var (
	_ desktop.Mouseable = (*Check)(nil)
	_ desktop.Hoverable = (*Check)(nil)
)

// The box: its side, its corners and its border.
const (
	checkBox    = 18
	checkRadius = 5
	checkBorder = 1.5
	checkGap    = 10
)

// NewCheck makes a check box.
func NewCheck(label string, changed func(bool)) *Check {
	c := &Check{scale: 1}
	c.Text = label
	c.OnChanged = changed
	c.ExtendBaseWidget(c)

	return c
}

// MouseIn implements desktop.Hoverable.
func (c *Check) MouseIn(ev *desktop.MouseEvent) {
	c.hovered = true
	c.Check.MouseIn(ev)
}

// MouseOut implements desktop.Hoverable.
func (c *Check) MouseOut() {
	c.hovered = false

	if c.pressed {
		c.release()
	}

	c.Check.MouseOut()
}

// MouseDown implements desktop.Mouseable: the box shrinks under the
// pointer.
func (c *Check) MouseDown(*desktop.MouseEvent) {
	if c.Disabled() {
		return
	}

	c.pressed = true

	stop(c.pressAnim)

	from := c.scale
	c.pressAnim = animate(PressTime, EaseOut, func(p float32) {
		c.scale = from + (0.88-from)*p
		c.Refresh()
	})
}

// MouseUp implements desktop.Mouseable.
func (c *Check) MouseUp(*desktop.MouseEvent) {
	c.release()
}

func (c *Check) release() {
	if !c.pressed {
		return
	}

	c.pressed = false

	// A release that ticked the box is the pop's to finish; one that did
	// not comes back by itself.
	if c.Checked != c.drawn {
		return
	}

	stop(c.pressAnim)

	from := c.scale
	c.pressAnim = animate(ReleaseTime, Spring, func(p float32) {
		c.scale = from + (1-from)*p
		c.Refresh()
	})
}

// FocusGained implements fyne.Focusable.
func (c *Check) FocusGained() {
	c.focused = true
	c.Check.FocusGained()
}

// FocusLost implements fyne.Focusable.
func (c *Check) FocusLost() {
	c.focused = false
	c.Check.FocusLost()
}

// changed is the renderer seeing the state move: ticking pops and draws,
// clearing is at once.
func (c *Check) changed() {
	c.drawn = c.Checked

	stop(c.popAnim)
	stop(c.pressAnim)

	if !c.Checked {
		c.tick, c.scale = 0, 1

		return
	}

	from := min(c.scale, 0.88)
	c.tick = 0

	c.popAnim = animate(PopTime, nil, func(p float32) {
		// The box: from where the press left it to 1.12 and back to 1.
		switch {
		case p < 0.6:
			c.scale = from + (1.12-from)*EaseOut(p/0.6)
		default:
			c.scale = 1.12 - 0.12*Spring((p-0.6)/0.4)
		}

		// The tick: after its delay, stroked in over the rest.
		at := float32(PopTime) * p
		c.tick = EaseOut(min(max((at-float32(TickDelay))/float32(TickTime), 0), 1))

		if p >= 1 {
			c.scale, c.tick = 1, 1
		}

		c.Refresh()
	})
}

// CreateRenderer implements fyne.Widget.
func (c *Check) CreateRenderer() fyne.WidgetRenderer {
	r := &checkRenderer{
		c:     c,
		ring:  canvas.NewRectangle(color.Transparent),
		box:   canvas.NewRectangle(color.Transparent),
		tick1: canvas.NewLine(color.White),
		tick2: canvas.NewLine(color.White),
		label: canvas.NewText("", color.Black),
	}

	c.drawn = c.Checked
	if c.Checked {
		c.tick = 1
	}

	r.Refresh()

	return r
}

type checkRenderer struct {
	c *Check

	ring, box    *canvas.Rectangle
	tick1, tick2 *canvas.Line
	label        *canvas.Text
}

func (r *checkRenderer) MinSize() fyne.Size {
	text := fyne.MeasureText(r.c.Text, theme.TextSize()+1, fyne.TextStyle{})

	return fyne.NewSize(checkBox+checkGap+text.Width+4, max(checkBox, text.Height)+12)
}

// The tick, in a 12-unit square centred in the box: the design's path
// M2 6.2 L4.8 9 L10 3.
var tickPoints = [3][2]float32{{2, 6.2}, {4.8, 9}, {10, 3}}

func (r *checkRenderer) Layout(size fyne.Size) {
	c := r.c
	top := (size.Height - checkBox) / 2

	side := checkBox * c.scale
	at := fyne.NewPos((checkBox-side)/2, top+(checkBox-side)/2)

	r.box.Move(at)
	r.box.Resize(fyne.NewSquareSize(side))
	r.box.CornerRadius = checkRadius * c.scale

	r.ring.Move(fyne.NewPos(-3, top-3))
	r.ring.Resize(fyne.NewSquareSize(checkBox + 6))

	// The tick is drawn as far as it has got along its two strokes.
	unit := side / checkBox
	origin := at.AddXY(3*unit, 3*unit)
	point := func(i int) fyne.Position {
		return origin.AddXY(tickPoints[i][0]*unit, tickPoints[i][1]*unit)
	}

	seg := func(a, b int) float32 {
		dx := tickPoints[b][0] - tickPoints[a][0]
		dy := tickPoints[b][1] - tickPoints[a][1]

		return float32(math.Hypot(float64(dx), float64(dy)))
	}

	first, second := seg(0, 1), seg(1, 2)
	along := c.tick * (first + second)

	r.tick1.Position1 = point(0)
	r.tick2.Position1 = point(1)

	lerp := func(a, b fyne.Position, f float32) fyne.Position {
		return fyne.NewPos(a.X+(b.X-a.X)*f, a.Y+(b.Y-a.Y)*f)
	}

	r.tick1.Position2 = lerp(point(0), point(1), min(along/first, 1))
	r.tick2.Position2 = lerp(point(1), point(2), min(max(along-first, 0)/second, 1))
	r.tick1.Hidden = along <= 0
	r.tick2.Hidden = along <= first

	label := r.label.MinSize()
	r.label.Move(fyne.NewPos(checkBox+checkGap, (size.Height-label.Height)/2))
	r.label.Resize(label)
}

func (r *checkRenderer) Refresh() {
	c := r.c

	if c.Checked != c.drawn {
		c.changed()
	}

	accent := theme.Color(theme.ColorNamePrimary)
	fg := theme.Color(theme.ColorNameForeground)
	bg := theme.Color(theme.ColorNameInputBackground)

	border := Mix(fg, theme.Color(theme.ColorNameBackground), 0.68)
	if c.hovered && !c.Disabled() {
		border = Mix(fg, theme.Color(theme.ColorNameBackground), 0.5)
	}

	r.box.StrokeWidth = checkBorder
	r.box.FillColor, r.box.StrokeColor = bg, border

	if c.Checked {
		r.box.FillColor, r.box.StrokeColor = accent, accent
	}

	label := fg

	if c.Disabled() {
		label = theme.Color(theme.ColorNameDisabled)
		r.box.StrokeColor = theme.Color(theme.ColorNameDisabled)

		if c.Checked {
			r.box.FillColor = theme.Color(theme.ColorNameDisabled)
		}
	}

	r.ring.FillColor = color.Transparent
	r.ring.StrokeWidth = 0
	r.ring.CornerRadius = checkRadius + 3

	if c.focused && !c.Disabled() {
		r.ring.StrokeColor = accent
		r.ring.StrokeWidth = 2
	}

	onBox := theme.Color(theme.ColorNameForegroundOnPrimary)

	for _, l := range []*canvas.Line{r.tick1, r.tick2} {
		l.StrokeColor = onBox
		l.StrokeWidth = 2
	}

	r.label.Text = c.Text
	r.label.Color = label
	r.label.TextSize = theme.TextSize() + 1

	r.Layout(c.Size())

	for _, o := range r.Objects() {
		o.Refresh()
	}
}

func (r *checkRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.ring, r.box, r.tick1, r.tick2, r.label}
}

func (r *checkRenderer) Destroy() {
	stop(r.c.popAnim)
	stop(r.c.pressAnim)
}
