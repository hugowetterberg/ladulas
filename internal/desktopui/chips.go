package desktopui

import (
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
)

// A rule drawn rather than spelled out: its command line as a row of chips,
// docat's argument selector made of the same chips, and the pill that says
// what a rule does. desktop.MatchChips decides what the chips are; this
// decides only how each one looks, and how a row of them wraps.

// chipGap is the room between two chips, across and down.
const chipGap = 6

// chipLook is how one chip is painted.
type chipLook struct {
	fill, stroke, text color.Color
	style              fyne.TextStyle
}

// chip is one token: a rounded box round a word, cut short with an
// ellipsis when the row it is on is narrower than it. Use it on the UI
// goroutine.
type chip struct {
	widget.BaseWidget

	text string
	look func() chipLook
}

func newChip(c desktop.Chip) *chip {
	style := c.Style

	return newChipLook(c.Text, func() chipLook {
		return lookOf(style)
	})
}

func newChipLook(text string, look func() chipLook) *chip {
	c := &chip{text: text, look: look}
	c.ExtendBaseWidget(c)

	return c
}

// pill is a rule's effect: allow, deny, or the class it gives.
func pill(text, tone string) *chip {
	return newChipLook(text, func() chipLook {
		var c fyne.ThemeColorName

		switch tone {
		case desktop.ToneGood:
			c = theme.ColorNameSuccess
		case desktop.ToneBad:
			c = theme.ColorNameError
		default:
			c = theme.ColorNamePrimary
		}

		return chipLook{
			fill:  withAlpha(theme.Color(c), 0x30),
			text:  theme.Color(c),
			style: fyne.TextStyle{Bold: true},
		}
	})
}

// lookOf is each chip style's paint.
func lookOf(style desktop.ChipStyle) chipLook {
	fg := theme.Color(theme.ColorNameForeground)
	primary := theme.Color(theme.ColorNamePrimary)
	mono := fyne.TextStyle{Monospace: true}

	switch style {
	case desktop.ChipCommand:
		return chipLook{
			fill: primary, text: theme.Color(theme.ColorNameForegroundOnPrimary),
			style: fyne.TextStyle{Monospace: true, Bold: true},
		}
	case desktop.ChipLiteral:
		return chipLook{fill: withAlpha(primary, 0x2a), text: fg, style: mono}
	case desktop.ChipGlob:
		return chipLook{fill: color.Transparent, stroke: primary, text: primary, style: mono}
	case desktop.ChipRest:
		return chipLook{
			fill: withAlpha(fg, 0x12), stroke: withAlpha(fg, 0x50), text: fg,
			style: fyne.TextStyle{Italic: true},
		}
	case desktop.ChipExclude:
		bad := theme.Color(theme.ColorNameError)

		return chipLook{fill: withAlpha(bad, 0x1c), stroke: withAlpha(bad, 0x60), text: bad, style: mono}
	case desktop.ChipUnpinned:
		return chipLook{
			fill: color.Transparent, stroke: withAlpha(fg, 0x30),
			text: theme.Color(theme.ColorNamePlaceHolder), style: mono,
		}
	default:
		return chipLook{fill: withAlpha(fg, 0x0d), stroke: theme.Color(kit.ColorNameBorder), text: fg, style: mono}
	}
}

// withAlpha is a theme colour as a wash.
func withAlpha(c color.Color, a uint8) color.Color {
	n, ok := color.NRGBAModel.Convert(c).(color.NRGBA)
	if !ok {
		return c
	}

	n.A = a

	return n
}

// CreateRenderer implements fyne.Widget.
func (c *chip) CreateRenderer() fyne.WidgetRenderer {
	r := &chipRenderer{c: c, bg: canvas.NewRectangle(color.Transparent), label: canvas.NewText("", nil)}
	r.Refresh()

	return r
}

// chipPadX and chipPadY are the room inside a chip round its word.
const (
	chipPadX = 8
	chipPadY = 3
)

type chipRenderer struct {
	c     *chip
	bg    *canvas.Rectangle
	label *canvas.Text
}

// natural is the chip at the width its whole word needs.
func (r *chipRenderer) natural() fyne.Size {
	ts := fyne.MeasureText(r.c.text, r.label.TextSize, r.label.TextStyle)

	return fyne.NewSize(ts.Width+2*chipPadX, ts.Height+2*chipPadY)
}

func (r *chipRenderer) Layout(size fyne.Size) {
	r.bg.Resize(size)
	r.bg.CornerRadius = 6

	r.label.Text = fitText(r.c.text, size.Width-2*chipPadX, r.label.TextSize, r.label.TextStyle)

	ts := r.label.MinSize()
	r.label.Move(fyne.NewPos(chipPadX, (size.Height-ts.Height)/2))
	r.label.Resize(ts)
}

// MinSize is the whole word: a row of chips decides when one has to be cut
// short, since a chip alone cannot know how wide the row is.
func (r *chipRenderer) MinSize() fyne.Size {
	return r.natural()
}

func (r *chipRenderer) Refresh() {
	look := r.c.look()

	r.bg.FillColor = look.fill
	r.bg.StrokeColor = look.stroke
	r.bg.StrokeWidth = 0

	if look.stroke != nil {
		r.bg.StrokeWidth = 1
	}

	r.label.Color = look.text
	r.label.TextStyle = look.style
	r.label.TextSize = theme.Size(theme.SizeNameText) - 1

	r.Layout(r.c.Size())
	r.bg.Refresh()
	r.label.Refresh()
}

func (r *chipRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.bg, r.label}
}

func (r *chipRenderer) Destroy() {
	// Nothing to release.
}

// fitText is text cut short with an ellipsis to fit width.
func fitText(text string, width, size float32, style fyne.TextStyle) string {
	if fyne.MeasureText(text, size, style).Width <= width {
		return text
	}

	runes := []rune(text)

	lo, hi := 0, len(runes)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if fyne.MeasureText(string(runes[:mid])+"…", size, style).Width <= width {
			lo = mid
		} else {
			hi = mid - 1
		}
	}

	return string(runes[:lo]) + "…"
}

// chipFlow is a row of chips that wraps onto more lines when it is wider
// than it is given, the way words wrap in a paragraph. A chip wider than a
// whole line is cut short rather than widening anything: a page must never
// grow the window (kit.PageScroll). Use it on the UI goroutine.
//
// Its height depends on its width, which a Fyne layout is not told when
// asked for a minimum size. So it remembers the width it was last laid out
// at, measures at that, and refreshes when a new width changes how many
// lines it takes: the canvas then asks again and lays out what holds it, as
// it does for a wrapped label.
type chipFlow struct {
	widget.BaseWidget

	objs  []fyne.CanvasObject
	lines int
}

func newChipFlow(chips ...desktop.Chip) *chipFlow {
	f := &chipFlow{}
	f.ExtendBaseWidget(f)
	f.set(chips...)

	return f
}

// set replaces the chips.
func (f *chipFlow) set(chips ...desktop.Chip) {
	f.objs = f.objs[:0]

	for _, c := range chips {
		f.objs = append(f.objs, newChip(c))
	}

	f.Refresh()
}

// Resize implements fyne.Widget, refreshing when the new width changes the
// number of lines.
func (f *chipFlow) Resize(size fyne.Size) {
	f.BaseWidget.Resize(size)

	if lines := len(flowLines(f.objs, size.Width)); lines != f.lines {
		f.lines = lines
		f.Refresh()
	}
}

// CreateRenderer implements fyne.Widget.
func (f *chipFlow) CreateRenderer() fyne.WidgetRenderer {
	return &flowRenderer{f: f}
}

// flowLines is the chips sorted into lines at width: as many to a line as
// fit, and always at least one.
func flowLines(objs []fyne.CanvasObject, width float32) [][]fyne.CanvasObject {
	var (
		lines [][]fyne.CanvasObject
		line  []fyne.CanvasObject
		x     float32
	)

	for _, o := range objs {
		if !o.Visible() {
			continue
		}

		w := o.MinSize().Width

		if len(line) > 0 && width > 0 && x+chipGap+w > width {
			lines = append(lines, line)
			line, x = nil, 0
		}

		if len(line) > 0 {
			x += chipGap
		}

		line = append(line, o)
		x += w
	}

	if len(line) > 0 {
		lines = append(lines, line)
	}

	return lines
}

type flowRenderer struct {
	f *chipFlow
}

func (r *flowRenderer) Layout(size fyne.Size) {
	y := float32(0)

	for _, line := range flowLines(r.f.objs, size.Width) {
		x, h := float32(0), float32(0)

		for _, o := range line {
			ms := o.MinSize()
			w := ms.Width

			if size.Width > 0 {
				w = min(w, size.Width-x)
			}

			o.Move(fyne.NewPos(x, y))
			o.Resize(fyne.NewSize(w, ms.Height))

			x += w + chipGap
			h = max(h, ms.Height)
		}

		y += h + chipGap
	}
}

// MinSize asks for the height of the lines at the width last laid out at,
// and for the width of a short chip only: whatever is wider wraps or is cut
// short.
func (r *flowRenderer) MinSize() fyne.Size {
	var h, w float32

	for i, line := range flowLines(r.f.objs, r.f.Size().Width) {
		lh := float32(0)
		for _, o := range line {
			ms := o.MinSize()
			lh = max(lh, ms.Height)
			w = max(w, min(ms.Width, 96))
		}

		if i > 0 {
			h += chipGap
		}

		h += lh
	}

	return fyne.NewSize(w, h)
}

func (r *flowRenderer) Refresh() {
	for _, o := range r.f.objs {
		o.Refresh()
	}

	r.Layout(r.f.Size())
	canvas.Refresh(r.f)
}

func (r *flowRenderer) Objects() []fyne.CanvasObject {
	return r.f.objs
}

func (r *flowRenderer) Destroy() {
	// Nothing to release.
}
