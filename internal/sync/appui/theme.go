package appui

import (
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
)

// The look is Ladulås's: these pages are drawn inside its window, under
// kit.Theme, which was copied from psync's own theme and is the same palette.
// psync set its theme on the whole app; mounted in Ladulås's window that would
// have rethemed every other screen, so its colour names are kit's and the
// app's theme draws them.

// Colours shared by the theme and the status dots.
var (
	colorAccent = kit.ColorAccent
	colorGood   = kit.ColorGood
	colorWarn   = kit.ColorWarn
	colorBad    = kit.ColorBad
	colorIdle   = kit.ColorIdle
)

// The kit's colour names, under the names psync's pages use.
const (
	colorNameBorder      = kit.ColorNameBorder
	colorNameSidebar     = kit.ColorNameSidebar
	colorNameNavSelected = kit.ColorNameNavSelected
	colorNameNavRing     = kit.ColorNameNavRing
	colorNameBadge       = kit.ColorNameBadge
	colorNameBadgeText   = kit.ColorNameBadgeText
	colorNameTint        = kit.ColorNameTint
	colorNameToast       = kit.ColorNameToast
	colorNameGoodTint    = kit.ColorNameGoodTint
)

// The status dots' size and the width of a project dot's ring.
const (
	dotSize = 12
	dotRing = 2.5
)

// restFill fills the dot of a resting project: a grey that stands apart
// from the rings in the light and the dark variant alike.
func restFill() color.Color {
	return theme.Color(theme.ColorNameInputBorder)
}

// dot is a status dot of a colour.
func dot(c color.Color) fyne.CanvasObject {
	return ringDot(c, c)
}

// ringDot is a status dot with a fill and a ring.
func ringDot(fill, ring color.Color) fyne.CanvasObject {
	circle := canvas.NewCircle(fill)
	circle.StrokeColor = ring
	circle.StrokeWidth = dotRing

	return container.NewCenter(container.NewGridWrap(fyne.NewSize(dotSize, dotSize), circle))
}

// panel draws a rounded, bordered box round content.
func panel(content fyne.CanvasObject) fyne.CanvasObject {
	bg := newSurface(theme.ColorNameBackground, colorNameBorder, 12)

	return container.NewStack(bg, container.NewPadded(content))
}

// banner is a panel tinted to ask for attention. The tint is see-through,
// so it works on light and dark alike.
func banner(content fyne.CanvasObject) fyne.CanvasObject {
	bg := canvas.NewRectangle(color.NRGBA{R: 0xc2, G: 0x6a, B: 0x0a, A: 0x1a})
	bg.CornerRadius = 12
	bg.StrokeColor = color.NRGBA{R: 0xc2, G: 0x6a, B: 0x0a, A: 0x55}
	bg.StrokeWidth = 1

	return container.NewStack(bg, container.NewPadded(content))
}

// surface is a rounded rectangle in theme colours. Unlike a bare
// rectangle it is a widget, so it takes the new colours when the theme
// changes.
type surface struct {
	widget.BaseWidget

	fill, stroke fyne.ThemeColorName
	radius       float32
}

// newSurface makes a surface; an empty stroke draws no border.
func newSurface(fill, stroke fyne.ThemeColorName, radius float32) *surface {
	s := surface{fill: fill, stroke: stroke, radius: radius}
	s.ExtendBaseWidget(&s)

	return &s
}

// CreateRenderer implements fyne.Widget.
func (s *surface) CreateRenderer() fyne.WidgetRenderer {
	r := surfaceRenderer{s: s, rect: canvas.NewRectangle(color.Transparent)}
	r.Refresh()

	return &r
}

type surfaceRenderer struct {
	s    *surface
	rect *canvas.Rectangle
}

func (r *surfaceRenderer) Layout(size fyne.Size) {
	r.rect.Resize(size)
}

func (r *surfaceRenderer) MinSize() fyne.Size {
	return fyne.NewSize(0, 0)
}

func (r *surfaceRenderer) Refresh() {
	r.rect.FillColor = theme.Color(r.s.fill)
	r.rect.CornerRadius = r.s.radius

	if r.s.stroke != "" {
		r.rect.StrokeColor = theme.Color(r.s.stroke)
		r.rect.StrokeWidth = 1
	}

	r.rect.Refresh()
}

func (r *surfaceRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.rect}
}

func (r *surfaceRenderer) Destroy() {}

// dotView is a status dot whose colours can change.
type dotView struct {
	widget.BaseWidget

	circle *canvas.Circle
}

func newDotView() *dotView {
	d := dotView{circle: canvas.NewCircle(colorIdle)}
	d.circle.StrokeWidth = dotRing
	d.ExtendBaseWidget(&d)

	return &d
}

// set colours the dot.
func (d *dotView) set(fill, ring color.Color) {
	d.circle.FillColor, d.circle.StrokeColor = fill, ring
	d.circle.Refresh()
}

// CreateRenderer implements fyne.Widget.
func (d *dotView) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(container.NewCenter(
		container.NewGridWrap(fyne.NewSquareSize(dotSize), d.circle)))
}

func rgb(hex uint32) color.NRGBA {
	return color.NRGBA{
		R: uint8(hex >> 16), G: uint8(hex >> 8), B: uint8(hex), A: 0xff, //nolint:gosec // The bytes of a colour literal.
	}
}
