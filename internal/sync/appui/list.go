package appui

import (
	"fmt"
	"image/color"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
)

// picker is a list of items, one line each, with at most one selected.
// It is used only on the UI goroutine.
type picker[T any] struct {
	List     *widget.List
	items    []T
	selected int
	line     func(T) string
	key      func(T) string
	// onSelect is called with the selected item, or with nothing when
	// the selection goes.
	onSelect func(item T, ok bool)
}

func newPicker[T any](line, key func(T) string, onSelect func(T, bool)) *picker[T] {
	p := picker[T]{selected: -1, line: line, key: key, onSelect: onSelect}

	p.List = widget.NewList(
		func() int { return len(p.items) },
		func() fyne.CanvasObject {
			l := widget.NewLabel("")
			l.Truncation = fyne.TextTruncateEllipsis

			return l
		},
		func(id widget.ListItemID, o fyne.CanvasObject) {
			if id < len(p.items) {
				o.(*widget.Label).SetText(p.line(p.items[id]))
			}
		},
	)

	p.List.OnSelected = func(id widget.ListItemID) {
		p.selected = id
		if id < len(p.items) {
			p.onSelect(p.items[id], true)
		}
	}

	p.List.OnUnselected = func(widget.ListItemID) {
		p.selected = -1

		var zero T

		p.onSelect(zero, false)
	}

	return &p
}

// template draws each item with its own objects instead of a line of
// text; Line still gives the text, for tests.
func (p *picker[T]) template(create func() fyne.CanvasObject, update func(T, fyne.CanvasObject)) {
	p.List.CreateItem = create
	p.List.UpdateItem = func(id widget.ListItemID, o fyne.CanvasObject) {
		if id < len(p.items) {
			update(p.items[id], o)
		}
	}
}

// set replaces the items, keeping the selection on the item with the
// same key if there still is one.
func (p *picker[T]) set(items []T) {
	var prev string

	hadSelection := p.selected >= 0 && p.selected < len(p.items)
	if hadSelection {
		prev = p.key(p.items[p.selected])
	}

	p.items = items
	p.selected = -1
	p.List.UnselectAll()
	p.List.Refresh()

	if !hadSelection {
		return
	}

	for i, it := range items {
		if p.key(it) == prev {
			p.List.Select(i)

			return
		}
	}

	var zero T

	p.onSelect(zero, false)
}

// Selected returns the selected item.
func (p *picker[T]) Selected() (T, bool) {
	if p.selected < 0 || p.selected >= len(p.items) {
		var zero T

		return zero, false
	}

	return p.items[p.selected], true
}

// Len is the number of items.
func (p *picker[T]) Len() int { return len(p.items) }

// Line is the text of an item.
func (p *picker[T]) Line(i int) string { return p.line(p.items[i]) }

// size formats a byte count.
func size(n int64) string {
	const unit = 1024

	if n < unit {
		return fmt.Sprintf("%d B", n)
	}

	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}

	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// when formats a time for a list.
func when(t time.Time) string {
	if t.IsZero() || t.Unix() == 0 {
		return "never"
	}

	return t.Local().Format("2006-01-02 15:04")
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}

	return id
}

// heading is a page's title.
func heading(text string) *widget.Label {
	l := widget.NewLabelWithStyle(text, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	l.SizeName = theme.SizeNameHeadingText
	l.Wrapping = fyne.TextWrapWord

	return l
}

// titleBlock stacks a page's heading over the line that describes it, as
// one thing. Each label pads itself above and below, so in an ordinary box
// the two sat a blank line apart and read as a heading and a separate
// paragraph; the line is drawn up under the heading instead.
func titleBlock(title fyne.CanvasObject, below ...fyne.CanvasObject) fyne.CanvasObject {
	objs := []fyne.CanvasObject{title}
	for _, o := range below {
		objs = append(objs, kit.Pad(-titleTuck, 0, 0, 0, o))
	}

	return container.New(kit.TightVBox{}, objs...)
}

// titleTuck is how far the line under a heading is drawn up into the
// padding the two labels leave between them.
const titleTuck = 10

// subheading is a section's title.
func subheading(text string) *widget.Label {
	l := widget.NewLabelWithStyle(text, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	l.SizeName = theme.SizeNameSubHeadingText

	return l
}

// muted is a quiet line of text.
func muted(text string) *widget.Label {
	l := widget.NewLabel(text)
	l.Importance = widget.LowImportance

	return l
}

// wrapped is a paragraph.
func wrapped(text string) *widget.Label {
	l := widget.NewLabel(text)
	l.Wrapping = fyne.TextWrapWord

	return l
}

func bold(text string) *widget.Label {
	return widget.NewLabelWithStyle(text, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
}

func mono(text string) *widget.Label {
	l := widget.NewLabelWithStyle(text, fyne.TextAlignLeading, fyne.TextStyle{Monospace: true})
	l.Truncation = fyne.TextTruncateEllipsis

	return l
}

// hyperlink is text in the accent colour that goes somewhere in the app.
func hyperlink(text string, tapped func()) *widget.Hyperlink {
	h := widget.NewHyperlink(text, nil)
	h.OnTapped = tapped

	return h
}

// row lays out a line of a list: what is on the left, then what is on
// the right, with the middle stretching.
//
// When the row runs short of room, what matters least gives way first: a
// quiet note on the left (such as a project's folder), then quiet text on
// the right (a state or a time); the first label on the left names the
// row and is cut short only after that. Dots, icons and buttons stay.
func row(left []fyne.CanvasObject, right ...fyne.CanvasObject) fyne.CanvasObject {
	items := make([]fitItem, 0, len(left)+len(right))
	named := false

	for _, o := range left {
		it := fitItem{obj: o, prio: prioKeep}

		switch l := o.(type) {
		case *widget.Label:
			if !named {
				it.main, named = true, true
				l.Truncation = fyne.TextTruncateEllipsis
			} else {
				it.prio = prioDetail
			}
		case *tapLabel:
			if !named {
				it.main, named = true, true
				l.Truncation = fyne.TextTruncateEllipsis
			} else {
				it.prio = prioDetail
			}
		}

		items = append(items, it)
	}

	for _, o := range right {
		items = append(items, rightItem(o))
	}

	return newFitRow(items...)
}

// rightItem is an item at the right of a row: text gives way, the rest
// stays.
func rightItem(o fyne.CanvasObject) fitItem {
	it := fitItem{obj: o, prio: prioKeep, right: true}

	if l, ok := o.(*widget.Label); ok {
		it.prio = prioInfo
		if l.Importance != widget.LowImportance {
			it.prio = prioInfo + 1
		}
	}

	return it
}

// fill lays out a line whose main item, such as a path, takes the room
// left by what is on the right, and is cut short if it must be.
func fill(main fyne.CanvasObject, right ...fyne.CanvasObject) fyne.CanvasObject {
	if l, ok := main.(*widget.Label); ok {
		l.Truncation = fyne.TextTruncateEllipsis
	}

	items := []fitItem{{obj: main, main: true}}
	for _, o := range right {
		items = append(items, rightItem(o))
	}

	return newFitRow(items...)
}

// section is a titled panel of rows, as the design draws a card: the
// title inset 16 px, a quiet note under it, and each row 16 px in from
// the sides with a hairline above it that runs from edge to edge.
func section(title, note string, rows ...fyne.CanvasObject) fyne.CanvasObject {
	head := []fyne.CanvasObject{subheading(title)}

	if note != "" {
		n := wrapped(note)
		n.Importance = widget.LowImportance
		head = append(head, n)
	}

	return card(container.NewVBox(head...), rows...)
}

// card is a panel with a header and rows below it, divided by
// hairlines.
func card(header fyne.CanvasObject, rows ...fyne.CanvasObject) fyne.CanvasObject {
	var objs []fyne.CanvasObject
	if header != nil {
		objs = append(objs, pad(4, 2, 8, 8, header))
	}

	afterLabel := false

	for i, r := range rows {
		// A group's label sits on its first row, with no line between,
		// and the first row of a panel without a header has none above.
		if (i > 0 || header != nil) && !afterLabel {
			objs = append(objs, divider())
		}

		afterLabel = isGroupLabel(r)
		if afterLabel {
			objs = append(objs, pad(8, 0, 8, 8, r))
		} else {
			objs = append(objs, pad(4, 4, 8, 8, r))
		}
	}

	return framed(container.New(layout.NewCustomPaddedLayout(4, 4, 0, 0), container.New(tightVBox{}, objs...)))
}

// framed draws a panel's rounded border round content, without
// padding the content's sides: rows reach the border.
func framed(content fyne.CanvasObject) fyne.CanvasObject {
	return container.NewStack(newSurface(theme.ColorNameBackground, colorNameBorder, 12), content)
}

// divider is a hairline across a panel.
func divider() fyne.CanvasObject {
	return container.New(hairline{}, newSurface(theme.ColorNameSeparator, "", 0))
}

// tightVBox stacks objects with no gap between them, each at its own
// height and the full width.
type tightVBox struct{}

// Layout implements fyne.Layout.
func (tightVBox) Layout(objs []fyne.CanvasObject, size fyne.Size) {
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
func (tightVBox) MinSize(objs []fyne.CanvasObject) fyne.Size {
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

// secondary draws a button as the design's secondary button: the page's
// background with a one-pixel border.
func secondary(b *widget.Button) fyne.CanvasObject {
	b.Importance = widget.LowImportance

	return container.NewStack(newSurface(theme.ColorNameButton, theme.ColorNameInputBorder, 8), b)
}

// clock formats a time for people: the time of day today, "yesterday"
// and the time, or the date.
func clock(t, now time.Time) string {
	if t.IsZero() || t.Unix() == 0 {
		return "never"
	}

	t, now = t.Local(), now.Local()

	day := func(t time.Time) string {
		return t.Format("2006-01-02")
	}

	switch {
	case day(t) == day(now):
		return t.Format("15:04")
	case day(t) == day(now.AddDate(0, 0, -1)):
		return "yesterday " + t.Format("15:04")
	case t.Year() == now.Year():
		return t.Format("2 Jan 15:04")
	}

	return t.Format("2 Jan 2006")
}

// gap is empty room of a height.
func gap(h float32) fyne.CanvasObject {
	r := canvas.NewRectangle(color.Transparent)
	r.SetMinSize(fyne.NewSize(0, h))

	return r
}

// spacer is a flexible gap in a box.
func spacer() fyne.CanvasObject {
	return layout.NewSpacer()
}

// tapLabel is text that does something when tapped, such as a project's
// name in a list, with a pointing cursor.
type tapLabel struct {
	widget.Label

	onTapped func()
}

var (
	_ fyne.Tappable      = (*tapLabel)(nil)
	_ desktop.Cursorable = (*tapLabel)(nil)
)

func newTapLabel(text string, style fyne.TextStyle, tapped func()) *tapLabel {
	l := tapLabel{onTapped: tapped}
	l.Text = text
	l.TextStyle = style
	l.ExtendBaseWidget(&l)

	return &l
}

// Tapped implements fyne.Tappable.
func (l *tapLabel) Tapped(*fyne.PointEvent) {
	if l.onTapped != nil {
		l.onTapped()
	}
}

// Cursor implements desktop.Cursorable.
func (l *tapLabel) Cursor() desktop.Cursor {
	return desktop.PointerCursor
}

// groupLabel heads a group of rows in a panel.
type groupLabel struct {
	widget.Label
}

func newGroupLabel(text string) *groupLabel {
	l := groupLabel{}
	l.Text = strings.ToUpper(text)
	l.TextStyle.Bold = true
	l.Importance = widget.LowImportance
	l.SizeName = theme.SizeNameCaptionText
	l.ExtendBaseWidget(&l)

	return &l
}

func isGroupLabel(o fyne.CanvasObject) bool {
	_, ok := o.(*groupLabel)

	return ok
}

func showIf(o fyne.CanvasObject, on bool) {
	if on {
		o.Show()
	} else {
		o.Hide()
	}
}

func nameOr(name, fallback string) string {
	if name == "" {
		return fallback
	}

	return name
}

func enable(b *widget.Button, on bool) {
	if on {
		b.Enable()
	} else {
		b.Disable()
	}
}
