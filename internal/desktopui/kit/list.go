package kit

import (
	"image/color"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// Heading is a page's title.
func Heading(text string) *widget.Label {
	l := widget.NewLabelWithStyle(text, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	l.SizeName = theme.SizeNameHeadingText
	l.Wrapping = fyne.TextWrapWord

	return l
}

// Subheading is a section's title.
func Subheading(text string) *widget.Label {
	l := widget.NewLabelWithStyle(text, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	l.SizeName = theme.SizeNameSubHeadingText

	return l
}

// Muted is a quiet line of text.
func Muted(text string) *widget.Label {
	l := widget.NewLabel(text)
	l.Importance = widget.LowImportance

	return l
}

// Wrapped is a paragraph.
func Wrapped(text string) *widget.Label {
	l := widget.NewLabel(text)
	l.Wrapping = fyne.TextWrapWord

	return l
}

// Bold is a line of bold text.
func Bold(text string) *widget.Label {
	return widget.NewLabelWithStyle(text, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
}

// Mono is a line of monospaced text, cut short with an ellipsis, as for
// a fingerprint or a path.
func Mono(text string) *widget.Label {
	l := widget.NewLabelWithStyle(text, fyne.TextAlignLeading, fyne.TextStyle{Monospace: true})
	l.Truncation = fyne.TextTruncateEllipsis

	return l
}

// Hyperlink is text in the accent colour that goes somewhere in the app.
func Hyperlink(text string, tapped func()) *widget.Hyperlink {
	h := widget.NewHyperlink(text, nil)
	h.OnTapped = tapped

	return h
}

// SectionLabel is a small upper-case label over a group, as in the
// sidebar.
func SectionLabel(text string) *widget.Label {
	l := widget.NewLabelWithStyle(strings.ToUpper(text), fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	l.Importance = widget.LowImportance
	l.SizeName = theme.SizeNameCaptionText

	return l
}

// Row lays out a line of a list: what is on the left, then what is on
// the right, with the middle stretching.
//
// When the row runs short of room, what matters least gives way first: a
// quiet note on the left, then quiet text on the right (a state or a
// time); the first label on the left names the row and is cut short only
// after that. Dots, icons and buttons stay.
//
// A row sits on a card, so whatever is drawn at either end — a dot, a pill,
// a filled button — is inset by TextInset to line up with the card's text.
func Row(left []fyne.CanvasObject, right ...fyne.CanvasObject) fyne.CanvasObject {
	items := make([]FitItem, 0, len(left)+len(right))
	named := false

	for _, o := range left {
		it := FitItem{Obj: o, Prio: PrioKeep}

		switch l := o.(type) {
		case *widget.Label:
			if !named {
				it.Main, named = true, true
				l.Truncation = fyne.TextTruncateEllipsis
			} else {
				it.Prio = PrioDetail
			}
		case *TapLabel:
			if !named {
				it.Main, named = true, true
				l.Truncation = fyne.TextTruncateEllipsis
			} else {
				it.Prio = PrioDetail
			}
		}

		items = append(items, it)
	}

	for _, o := range right {
		items = append(items, RightItem(o))
	}

	return newFitRow(true, items...)
}

// RightItem is an item at the right of a row: text gives way, the rest
// stays.
func RightItem(o fyne.CanvasObject) FitItem {
	it := FitItem{Obj: o, Prio: PrioKeep, Right: true}

	if l, ok := o.(*widget.Label); ok {
		it.Prio = PrioInfo
		if l.Importance != widget.LowImportance {
			it.Prio = PrioInfo + 1
		}
	}

	return it
}

// Fill lays out a line whose main item, such as a path, takes the room
// left by what is on the right, and is cut short if it must be. Like Row,
// it insets what is drawn at its ends.
func Fill(main fyne.CanvasObject, right ...fyne.CanvasObject) fyne.CanvasObject {
	if l, ok := main.(*widget.Label); ok {
		l.Truncation = fyne.TextTruncateEllipsis
	}

	items := []FitItem{{Obj: main, Main: true}}
	for _, o := range right {
		items = append(items, RightItem(o))
	}

	return newFitRow(true, items...)
}

// Section is a titled panel of rows, as the design draws a card: the
// title inset, a quiet note under it, and each row in from the sides
// with a hairline above it that runs from edge to edge.
func Section(title, note string, rows ...fyne.CanvasObject) fyne.CanvasObject {
	head := []fyne.CanvasObject{Subheading(title)}

	if note != "" {
		n := Wrapped(note)
		n.Importance = widget.LowImportance
		head = append(head, n)
	}

	return Card(container.New(HeadBody{}, head...), rows...)
}

// Card is a panel with a header and rows below it, divided by
// hairlines. The header may be nil.
func Card(header fyne.CanvasObject, rows ...fyne.CanvasObject) fyne.CanvasObject {
	var objs []fyne.CanvasObject
	if header != nil {
		objs = append(objs, Pad(4, 2, 8, 8, header))
	}

	afterLabel := false

	for i, r := range rows {
		// A group's label sits on its first row, with no line between,
		// and the first row of a panel without a header has none above.
		if (i > 0 || header != nil) && !afterLabel {
			objs = append(objs, Divider())
		}

		afterLabel = isGroupLabel(r)
		if afterLabel {
			objs = append(objs, Pad(8, 0, 8, 8, r))
		} else {
			objs = append(objs, Pad(4, 4, 8, 8, r))
		}
	}

	return Framed(container.New(layout.NewCustomPaddedLayout(4, 4, 0, 0), container.New(TightVBox{}, objs...)))
}

// Framed draws a panel's rounded border round content, without padding
// the content's sides: rows reach the border.
func Framed(content fyne.CanvasObject) fyne.CanvasObject {
	return container.NewStack(NewSurface(theme.ColorNameBackground, ColorNameBorder, 12), content)
}

// Divider is a hairline across a panel.
func Divider() fyne.CanvasObject {
	return container.New(Hairline{}, NewSurface(theme.ColorNameSeparator, "", 0))
}

// Hairline lays out its one object as a full-width line one pixel high.
type Hairline struct{}

// Layout implements fyne.Layout.
func (Hairline) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	for _, o := range objs {
		o.Move(fyne.NewPos(0, 0))
		o.Resize(fyne.NewSize(size.Width, 1))
	}
}

// MinSize implements fyne.Layout.
func (Hairline) MinSize([]fyne.CanvasObject) fyne.Size {
	return fyne.NewSize(0, 1)
}

// TightVBox stacks objects with no gap between them, each at its own
// height and the full width.
type TightVBox struct{}

// Layout implements fyne.Layout.
func (TightVBox) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	y := float32(0)

	for _, o := range objs {
		if !o.Visible() {
			continue
		}

		h := o.MinSize().Height
		o.Move(fyne.NewPos(0, y))
		o.Resize(fyne.NewSize(size.Width, h))
		y += h
	}
}

// MinSize implements fyne.Layout.
func (TightVBox) MinSize(objs []fyne.CanvasObject) fyne.Size {
	var out fyne.Size

	for _, o := range objs {
		if !o.Visible() {
			continue
		}

		m := o.MinSize()
		out.Width = max(out.Width, m.Width)
		out.Height += m.Height
	}

	return out
}

// TextInset is the room a label keeps round its own text: the theme's inner
// padding. A card insets its rows by the same amount whatever they hold, so
// text sits that much further in than an icon, a picture or a pill beside
// it; padding the graphic by TextInset on its outer side lines the two up.
func TextInset() float32 {
	return theme.InnerPadding()
}

// KeepsTextInset says whether an object keeps TextInset round what it draws
// on its own, so that on a card's edge it lines up with the text without
// help: a label of any kind, a hyperlink, and an unfilled button, whose icon
// and text sit TextInset inside it.
func KeepsTextInset(o fyne.CanvasObject) bool {
	switch w := o.(type) {
	case *widget.Label, *TapLabel, *GroupLabel, *widget.Hyperlink:
		return true
	case *widget.Button:
		return w.Importance == widget.LowImportance
	}

	return false
}

// edgeInset is how far an object on a card's edge is padded on that side to
// line up with the text: nothing for one that keeps the inset itself, a
// little for a check, which draws its box half an inner padding and a
// border in from its edge, and TextInset for anything else drawn.
func edgeInset(o fyne.CanvasObject) float32 {
	if KeepsTextInset(o) {
		return 0
	}

	if _, ok := o.(*widget.Check); ok {
		return TextInset() - theme.InnerPadding()/2 - theme.InputBorderSize()
	}

	return TextInset()
}

// InsetLeading pads an object on a card row's left edge so that what it
// draws lines up with the text above and below it.
func InsetLeading(o fyne.CanvasObject) fyne.CanvasObject {
	if in := edgeInset(o); in > 0 {
		return Pad(0, 0, in, 0, o)
	}

	return o
}

// InsetTrailing pads an object on a card row's right edge, as InsetLeading
// does its left.
func InsetTrailing(o fyne.CanvasObject) fyne.CanvasObject {
	if in := edgeInset(o); in > 0 {
		return Pad(0, 0, 0, in, o)
	}

	return o
}

// InsetSides pads an object that spans a card row, such as an entry or a
// full-width button, on both edges.
func InsetSides(o fyne.CanvasObject) fyne.CanvasObject {
	if in := edgeInset(o); in > 0 {
		return Pad(0, 0, in, in, o)
	}

	return o
}

// HeadBody stacks a heading over the text it heads, each at its own height
// and the full width, half as far apart as two labels would sit: each label
// keeps TextInset above and below its text, and the two insets between a
// heading and its body read as a gap that belongs to neither.
type HeadBody struct{}

// Layout implements fyne.Layout.
func (HeadBody) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	y := float32(0)
	first := true

	for _, o := range objs {
		if !o.Visible() {
			continue
		}

		if !first {
			y -= TextInset()
		}

		first = false

		h := o.MinSize().Height
		o.Move(fyne.NewPos(0, y))
		o.Resize(fyne.NewSize(size.Width, h))
		y += h
	}
}

// MinSize implements fyne.Layout.
func (HeadBody) MinSize(objs []fyne.CanvasObject) fyne.Size {
	var out fyne.Size

	n := 0

	for _, o := range objs {
		if !o.Visible() {
			continue
		}

		m := o.MinSize()
		out.Width = max(out.Width, m.Width)
		out.Height += m.Height
		n++
	}

	if n > 1 {
		out.Height -= TextInset() * float32(n-1)
	}

	return out
}

// Pad surrounds an object with room, in pixels: top, bottom, left,
// right.
func Pad(top, bottom, left, right float32, o fyne.CanvasObject) fyne.CanvasObject {
	return container.New(layout.NewCustomPaddedLayout(top, bottom, left, right), o)
}

// Secondary draws a button as the design's secondary button: the page's
// background with a one-pixel border.
func Secondary(b *widget.Button) fyne.CanvasObject {
	b.Importance = widget.LowImportance

	return container.NewStack(NewSurface(theme.ColorNameBackground, theme.ColorNameInputBorder, 8), b)
}

// Gap is empty room of a height.
func Gap(h float32) fyne.CanvasObject {
	r := canvas.NewRectangle(color.Transparent)
	r.SetMinSize(fyne.NewSize(0, h))

	return r
}

// Spacer is a flexible gap in a box.
func Spacer() fyne.CanvasObject {
	return layout.NewSpacer()
}

// ShowIf shows o when on and hides it otherwise.
func ShowIf(o fyne.CanvasObject, on bool) {
	if on {
		o.Show()
	} else {
		o.Hide()
	}
}

// TapLabel is text that does something when tapped, such as a name in a
// list, with a pointing cursor.
type TapLabel struct {
	widget.Label

	onTapped func()
}

var (
	_ fyne.Tappable      = (*TapLabel)(nil)
	_ desktop.Cursorable = (*TapLabel)(nil)
)

// NewTapLabel makes a label that calls tapped when tapped.
func NewTapLabel(text string, style fyne.TextStyle, tapped func()) *TapLabel {
	l := TapLabel{onTapped: tapped}
	l.Text = text
	l.TextStyle = style
	l.ExtendBaseWidget(&l)

	return &l
}

// Tapped implements fyne.Tappable.
func (l *TapLabel) Tapped(*fyne.PointEvent) {
	if l.onTapped != nil {
		l.onTapped()
	}
}

// Cursor implements desktop.Cursorable.
func (l *TapLabel) Cursor() desktop.Cursor {
	return desktop.PointerCursor
}

// GroupLabel heads a group of rows in a Card: it sits on the group's
// first row with no hairline between.
type GroupLabel struct {
	widget.Label
}

// NewGroupLabel makes a group's label, in small capitals.
func NewGroupLabel(text string) *GroupLabel {
	l := GroupLabel{}
	l.Text = strings.ToUpper(text)
	l.TextStyle.Bold = true
	l.Importance = widget.LowImportance
	l.SizeName = theme.SizeNameCaptionText
	l.ExtendBaseWidget(&l)

	return &l
}

func isGroupLabel(o fyne.CanvasObject) bool {
	_, ok := o.(*GroupLabel)

	return ok
}

// Column holds o at the trailing edge of a column at least width wide, its
// own size and centred on the row: a list's right-hand columns, which line
// up from row to row only if each takes the same room whatever its words.
func Column(width float32, o fyne.CanvasObject) *fyne.Container {
	return container.New(&column{width: width}, o)
}

type column struct {
	width float32
}

// Layout implements fyne.Layout.
func (c *column) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	for _, o := range objs {
		m := o.MinSize()
		o.Resize(m)
		o.Move(fyne.NewPos(size.Width-m.Width, (size.Height-m.Height)/2))
	}
}

// MinSize implements fyne.Layout.
func (c *column) MinSize(objs []fyne.CanvasObject) fyne.Size {
	out := fyne.NewSize(c.width, 0)
	for _, o := range objs {
		out = out.Max(o.MinSize())
	}

	return out
}
