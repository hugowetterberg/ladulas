package kit

import (
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// NavRow is a row that goes somewhere (the touch and feedback kit): under
// the pointer it tints over HoverTime and its chevron leans ChevronLean
// pixels towards where it goes; pressed, it darkens a step. The content is
// the caller's, laid out to the left of the chevron. Use it on the UI
// goroutine.
//
// A list's row that lays itself out in columns, chevron and all, is
// NewListNavRow instead: the same feedback over content that keeps the
// whole row.
type NavRow struct {
	widget.BaseWidget

	Content  fyne.CanvasObject
	OnTapped func()

	// list is a row made by NewListNavRow, and chevron the NavChevron
	// its content draws, nil for none.
	list    bool
	chevron *NavChevron

	hovered bool
	pressed bool
	// tint is the hover's strength and lean the chevron's, 0 to 1.
	tint, lean float32
	anim       *fyne.Animation
}

var (
	_ fyne.Tappable     = (*NavRow)(nil)
	_ desktop.Hoverable = (*NavRow)(nil)
	_ desktop.Mouseable = (*NavRow)(nil)
)

// NewNavRow makes a row of content that calls tapped.
func NewNavRow(content fyne.CanvasObject, tapped func()) *NavRow {
	r := &NavRow{Content: content, OnTapped: tapped}
	r.ExtendBaseWidget(r)

	return r
}

// NewListNavRow makes a list's row go somewhere: content is laid out across
// the whole row, as the rows round it are, and the tint reaches a little
// past it into the card's padding. The chevron is the content's own, a
// NavChevron in whichever column the row keeps it in, which leans as
// NewNavRow's does; a row with none, such as a choice in a picker, tints
// and darkens and nothing leans.
func NewListNavRow(content fyne.CanvasObject, tapped func()) *NavRow {
	r := &NavRow{Content: content, OnTapped: tapped, list: true, chevron: findChevron(content)}
	r.ExtendBaseWidget(r)

	return r
}

// findChevron is the first NavChevron in o's containers.
func findChevron(o fyne.CanvasObject) *NavChevron {
	switch c := o.(type) {
	case *NavChevron:
		return c
	case *fyne.Container:
		for _, child := range c.Objects {
			if found := findChevron(child); found != nil {
				return found
			}
		}
	}

	return nil
}

// Tapped implements fyne.Tappable.
func (n *NavRow) Tapped(*fyne.PointEvent) {
	if n.OnTapped != nil {
		n.OnTapped()
	}
}

// Cursor implements desktop.Cursorable.
func (n *NavRow) Cursor() desktop.Cursor {
	return desktop.PointerCursor
}

// MouseIn implements desktop.Hoverable.
func (n *NavRow) MouseIn(*desktop.MouseEvent) {
	n.hovered = true
	n.move(1)
}

// MouseMoved implements desktop.Hoverable.
func (n *NavRow) MouseMoved(*desktop.MouseEvent) {}

// MouseOut implements desktop.Hoverable.
func (n *NavRow) MouseOut() {
	n.hovered, n.pressed = false, false
	n.move(0)
}

// MouseDown implements desktop.Mouseable.
func (n *NavRow) MouseDown(*desktop.MouseEvent) {
	n.pressed = true
	n.Refresh()
}

// MouseUp implements desktop.Mouseable.
func (n *NavRow) MouseUp(*desktop.MouseEvent) {
	n.pressed = false
	n.Refresh()
}

// move takes the tint and the lean to a state: the tint eased over
// HoverTime, the chevron on the release spring.
func (n *NavRow) move(to float32) {
	stop(n.anim)

	fromTint, fromLean := n.tint, n.lean

	n.anim = animate(ReleaseTime, nil, func(p float32) {
		n.tint = fromTint + (to-fromTint)*EaseOut(min(p*float32(ReleaseTime)/float32(HoverTime), 1))
		n.lean = fromLean + (to-fromLean)*Spring(p)

		if Reduced() {
			n.lean = 0
		}

		if n.chevron != nil {
			n.chevron.setLean(n.lean)
		}

		n.Refresh()
	})
}

// CreateRenderer implements fyne.Widget.
func (n *NavRow) CreateRenderer() fyne.WidgetRenderer {
	r := &navRowRenderer{
		n:       n,
		bg:      canvas.NewRectangle(color.Transparent),
		chevron: NewIconView(IconChevronRight, theme.ColorNamePlaceHolder, 16),
	}
	r.Refresh()

	return r
}

type navRowRenderer struct {
	n *NavRow

	bg      *canvas.Rectangle
	chevron *IconView
}

const navRowPad = 12

func (r *navRowRenderer) MinSize() fyne.Size {
	content := r.n.Content.MinSize()

	if r.n.list {
		return content
	}

	return fyne.NewSize(content.Width+2*navRowPad+16+ChevronLean+8, max(content.Height, 16)+4)
}

func (r *navRowRenderer) Layout(size fyne.Size) {
	if r.n.list {
		// The wash reaches a little past the row, into the card's
		// padding, so that the row's own edge lines up with its
		// neighbours'.
		r.bg.Move(fyne.NewPos(-4, -2))
		r.bg.Resize(size.AddWidthHeight(8, 4))
		r.bg.CornerRadius = 6
		r.chevron.Hide()
		r.n.Content.Move(fyne.NewPos(0, 0))
		r.n.Content.Resize(size)

		return
	}

	r.bg.Resize(size)
	r.bg.CornerRadius = 8

	right := size.Width - navRowPad - 16 - ChevronLean
	r.chevron.Move(fyne.NewPos(right+r.n.lean*ChevronLean, (size.Height-16)/2))
	r.chevron.Resize(fyne.NewSquareSize(16))

	r.n.Content.Move(fyne.NewPos(navRowPad, 2))
	r.n.Content.Resize(fyne.NewSize(right-navRowPad-8, size.Height-4))
}

func (r *navRowRenderer) Refresh() {
	n := r.n

	tint := WithAlpha(theme.Color(theme.ColorNameHover), n.tint)
	if n.pressed {
		tint = color.NRGBAModel.Convert(theme.Color(theme.ColorNamePressed)).(color.NRGBA) //nolint:forcetypeassert // the model's own type
	}

	r.bg.FillColor = tint
	r.Layout(n.Size())
	r.bg.Refresh()
	r.chevron.Refresh()
	n.Content.Refresh()
}

func (r *navRowRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.bg, r.n.Content, r.chevron}
}

func (r *navRowRenderer) Destroy() {
	stop(r.n.anim)
}

// NavChevron is the chevron of a row that goes somewhere and lays itself
// out (NewListNavRow): placed in the row's own column, it leans
// ChevronLean pixels towards where the row goes as the row is hovered. It
// takes the room of the icon it replaces and leans past its right edge,
// into the padding beside it, so that a row with one lines up with a row
// without. Use it on the UI goroutine.
type NavChevron struct {
	widget.BaseWidget

	lean float32
}

// NewNavChevron makes a chevron at rest.
func NewNavChevron() *NavChevron {
	c := &NavChevron{}
	c.ExtendBaseWidget(c)

	return c
}

func (c *NavChevron) setLean(lean float32) {
	c.lean = lean
	c.Refresh()
}

// CreateRenderer implements fyne.Widget.
func (c *NavChevron) CreateRenderer() fyne.WidgetRenderer {
	return &chevronRenderer{c: c, icon: NewIconView(IconChevronRight, theme.ColorNamePlaceHolder, 16)}
}

type chevronRenderer struct {
	c    *NavChevron
	icon *IconView
}

func (r *chevronRenderer) MinSize() fyne.Size {
	return fyne.NewSquareSize(16)
}

func (r *chevronRenderer) Layout(size fyne.Size) {
	r.icon.Move(fyne.NewPos((size.Width-16)/2+r.c.lean*ChevronLean, (size.Height-16)/2))
	r.icon.Resize(fyne.NewSquareSize(16))
}

func (r *chevronRenderer) Refresh() {
	r.Layout(r.c.Size())
	r.icon.Refresh()
}

func (r *chevronRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.icon}
}

func (r *chevronRenderer) Destroy() {}
