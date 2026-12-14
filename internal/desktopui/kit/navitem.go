package kit

import (
	"image/color"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// NavItem is a sidebar entry as the design draws it: an icon and a name
// in a 32 px row with 8 px corners, a count pill on the right, and while
// its page is on screen a raised background with a hairline ring and a
// bold name. Use it on the UI goroutine.
type NavItem struct {
	widget.BaseWidget

	icon  string
	text  string
	badge string
	// quiet draws the badge as a plain count rather than as something
	// waiting: the Tools entries' sizes (SetCount).
	quiet bool
	// tone is SetMark's: a word the badge's text does not carry.
	tone Tone
	// dot is SetDot's: a status dot in place of the badge, and dotted
	// says there is one.
	dot      Tone
	dotted   bool
	selected bool
	hovered  bool
	onTapped func()
}

var (
	_ fyne.Tappable     = (*NavItem)(nil)
	_ desktop.Hoverable = (*NavItem)(nil)
)

// NewNavItem makes an entry with a line icon and a name.
func NewNavItem(icon, text string, tapped func()) *NavItem {
	n := NavItem{icon: icon, text: text, onTapped: tapped}
	n.ExtendBaseWidget(&n)

	return &n
}

// SetSelected marks whether the entry's page is on screen.
func (n *NavItem) SetSelected(on bool) {
	if n.selected != on {
		n.selected = on
		n.Refresh()
	}
}

// Selected says whether the entry's page is on screen.
func (n *NavItem) Selected() bool {
	return n.selected
}

// SetText renames the entry.
func (n *NavItem) SetText(text string) {
	if n.text != text {
		n.text = text
		n.Refresh()
	}
}

// Text is the entry's name.
func (n *NavItem) Text() string {
	return n.text
}

// SetBadge sets the count pill; empty hides it.
func (n *NavItem) SetBadge(text string) {
	if n.badge != text || n.quiet || n.tone != ToneAuto || n.dotted {
		n.dotted = false
		n.badge = text
		n.quiet = false
		n.tone = ToneAuto
		n.Refresh()
	}
}

// SetMark sets a badge in a tone of its own: a quiet sign that something
// on the page is wrong, which is not a count of anything waiting. Empty
// hides it.
func (n *NavItem) SetMark(text string, tone Tone) {
	if n.badge != text || n.quiet || n.tone != tone || n.dotted {
		n.dotted = false
		n.badge = text
		n.quiet = false
		n.tone = tone
		n.Refresh()
	}
}

// SetCount sets a quiet count, which says how many there are rather than
// that something wants a person; empty hides it.
func (n *NavItem) SetCount(text string) {
	if n.badge != text || !n.quiet || n.dotted {
		n.dotted = false
		n.badge = text
		n.quiet = true
		n.tone = ToneAuto
		n.Refresh()
	}
}

// SetDot shows a status dot in a tone in place of the badge: a machine's
// entry says whether it can be reached without the words, which its own
// page and Home's tiles carry (decision CC).
func (n *NavItem) SetDot(tone Tone) {
	if !n.dotted || n.dot != tone || n.badge != "" {
		n.dot, n.dotted = tone, true
		n.badge = ""
		n.Refresh()
	}
}

// Dot is the status dot's tone, and whether there is one.
func (n *NavItem) Dot() (Tone, bool) {
	return n.dot, n.dotted
}

// Badge is the count pill's text, empty while it is hidden.
func (n *NavItem) Badge() string {
	return n.badge
}

// Tapped implements fyne.Tappable.
func (n *NavItem) Tapped(*fyne.PointEvent) {
	if n.onTapped != nil {
		n.onTapped()
	}
}

// MouseIn implements desktop.Hoverable.
func (n *NavItem) MouseIn(*desktop.MouseEvent) {
	n.hovered = true
	n.Refresh()
}

// MouseMoved implements desktop.Hoverable.
func (n *NavItem) MouseMoved(*desktop.MouseEvent) {
	// Hovering is decided on the way in and out.
}

// MouseOut implements desktop.Hoverable.
func (n *NavItem) MouseOut() {
	n.hovered = false
	n.Refresh()
}

// CreateRenderer implements fyne.Widget.
func (n *NavItem) CreateRenderer() fyne.WidgetRenderer {
	r := navRenderer{
		n:     n,
		bg:    canvas.NewRectangle(nil),
		icon:  NewIconView(n.icon, theme.ColorNameForeground, 16),
		label: widget.NewRichText(&widget.TextSegment{Style: widget.RichTextStyleInline}),
		pill:  NewPill(""),
		dot:   canvas.NewCircle(nil),
	}

	dot := container.NewGridWrap(fyne.NewSquareSize(NavDot), r.dot)
	r.dotBox = container.NewCenter(dot)

	row := container.NewBorder(nil, nil,
		container.New(layout.NewCustomPaddedLayout(0, 0, 10, 0), r.icon),
		container.New(layout.NewCustomPaddedLayout(0, 0, 0, 10),
			container.NewStack(container.NewCenter(r.pill), r.dotBox)),
		r.label)
	r.content = container.NewStack(r.bg, row)
	r.Refresh()

	return &r
}

type navRenderer struct {
	n       *NavItem
	bg      *canvas.Rectangle
	icon    *IconView
	label   *widget.RichText
	pill    *Pill
	dot     *canvas.Circle
	dotBox  *fyne.Container
	content *fyne.Container
}

// NavDot is the size of a sidebar entry's status dot.
const NavDot = 8

func (r *navRenderer) Layout(size fyne.Size) {
	r.content.Resize(size)
}

func (r *navRenderer) MinSize() fyne.Size {
	return fyne.NewSize(r.content.MinSize().Width, 32)
}

func (r *navRenderer) Refresh() {
	r.bg.CornerRadius = 8
	r.bg.StrokeWidth = 0

	// The entry on screen is a tint in the accent's colour with its text and
	// icon in a deeper shade of it, as in the home screen design (decision
	// CC). It was a white card with a hairline ring, which on the light
	// sidebar read as a box drawn round a word rather than as where the
	// window is.
	text, ink := theme.ColorNameForeground, theme.ColorNameForeground

	switch {
	case r.n.selected:
		r.bg.FillColor = theme.Color(ColorNameNavSelected)
		text, ink = ColorNameNavSelectedText, ColorNameNavSelectedText
	case r.n.hovered:
		r.bg.FillColor = theme.Color(theme.ColorNameHover)
	default:
		r.bg.FillColor = nil
	}

	r.label.Truncation = fyne.TextTruncateEllipsis

	if seg, ok := r.label.Segments[0].(*widget.TextSegment); ok {
		seg.Text = r.n.text
		seg.Style.ColorName = text
		seg.Style.TextStyle.Bold = r.n.selected
	}

	r.label.Refresh()
	r.icon.Set(r.n.icon, ink)
	r.icon.Refresh()
	r.pill.Set(r.n.badge)

	if r.n.dotted {
		r.dot.FillColor = ToneColor(r.n.dot)
		r.dot.Refresh()
		r.dotBox.Show()
	} else {
		r.dotBox.Hide()
	}

	if r.n.quiet {
		r.pill.SetTone(ToneNeutral)
	} else {
		r.pill.SetTone(r.n.tone)
	}

	r.bg.Refresh()
	// The pill's size follows its text: lay the row out again.
	r.content.Refresh()
}

func (r *navRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.content}
}

func (r *navRenderer) Destroy() {
	// Nothing to release.
}

// Pill is a short state or a count on a tinted, fully rounded background,
// coloured by its Tone. Empty, it takes no room. Use it on the UI goroutine.
type Pill struct {
	widget.BaseWidget

	text string
	// tone is set by SetTone; ToneAuto takes it from the text.
	tone Tone
}

// Tone is what a pill's colour says.
type Tone int

const (
	// ToneAuto reads the tone off the text (ToneOf).
	ToneAuto Tone = iota
	// ToneGood is green: connected, in sync, unlocked, approved.
	ToneGood
	// ToneWarn is amber: something wants a person, or is on its way.
	ToneWarn
	// ToneBad is red: offline, refused, sealed, broken.
	ToneBad
	// ToneNeutral is grey: a fact with no judgement in it.
	ToneNeutral
	// ToneCount is the badge's orange, for a number.
	ToneCount
)

// toneWords are the words a pill's tone is read from, most specific first:
// "not connected" has to be found before "connected", "unlocked" before
// "locked", "offline" before "online".
var toneWords = []struct {
	word string
	tone Tone
}{
	{"not connected", ToneBad},
	{"unreachable", ToneBad},
	{"offline", ToneBad},
	{"disconnected", ToneBad},
	{"not applied", ToneWarn},
	{"unlocked", ToneGood},
	{"sealed", ToneBad},
	{"denied", ToneBad},
	{"deny", ToneBad},
	{"refused", ToneBad},
	{"failed", ToneBad},
	{"error", ToneBad},
	{"blocked", ToneBad},
	{"conflict", ToneBad},
	{"down", ToneBad},
	{"stopped", ToneBad},
	{"retracted", ToneBad},
	{"revoked", ToneBad},
	{"expired", ToneBad},
	{"deleted", ToneBad},
	{"locked", ToneWarn},
	{"waiting", ToneWarn},
	{"pending", ToneWarn},
	{"requested", ToneWarn},
	{"behind", ToneWarn},
	{"needs", ToneWarn},
	{"degraded", ToneWarn},
	{"restarting", ToneWarn},
	{"starting", ToneWarn},
	{"syncing", ToneWarn},
	{"modified", ToneWarn},
	{"renamed", ToneWarn},
	{"connected", ToneGood},
	{"online", ToneGood},
	{"in sync", ToneGood},
	{"approved", ToneGood},
	{"allow", ToneGood},
	{"available", ToneGood},
	{"held here", ToneGood},
	{"signing", ToneGood},
	{"running", ToneGood},
	{"ready", ToneGood},
	{"active", ToneGood},
	{"paired", ToneGood},
	{"all well", ToneGood},
	{"added", ToneGood},
}

// ToneColor is a status dot's colour for a tone: green, amber, red, or the
// idle grey for anything without a judgement in it.
func ToneColor(tone Tone) color.Color {
	switch tone {
	case ToneGood:
		return theme.Color(theme.ColorNameSuccess)
	case ToneWarn:
		return theme.Color(theme.ColorNameWarning)
	case ToneBad:
		return theme.Color(theme.ColorNameError)
	case ToneAuto, ToneNeutral, ToneCount:
	}

	return ColorIdle
}

// ToneOf is the tone a pill's text reads as: a number is a count, a word
// from toneWords takes its tone, and anything else is neutral.
func ToneOf(text string) Tone {
	t := strings.ToLower(strings.TrimSpace(text))
	if t == "" {
		return ToneNeutral
	}

	if _, err := strconv.Atoi(t); err == nil {
		return ToneCount
	}

	for _, w := range toneWords {
		if strings.Contains(t, w.word) {
			return w.tone
		}
	}

	return ToneNeutral
}

// SetTone fixes the pill's tone, for a pill whose words do not say it.
func (p *Pill) SetTone(t Tone) {
	if p.tone != t {
		p.tone = t
		p.Refresh()
	}
}

// look is the pill's fill and text colour for its tone.
func (p *Pill) look() (fill, text color.Color) {
	tone := p.tone
	if tone == ToneAuto {
		tone = ToneOf(p.text)
	}

	wash := func(name fyne.ThemeColorName) (color.Color, color.Color) {
		c := theme.Color(name)

		n, ok := color.NRGBAModel.Convert(c).(color.NRGBA)
		if !ok {
			return c, theme.Color(theme.ColorNameForeground)
		}

		n.A = 0x2e

		return n, c
	}

	switch tone {
	case ToneGood:
		return wash(theme.ColorNameSuccess)
	case ToneWarn:
		return wash(theme.ColorNameWarning)
	case ToneBad:
		return wash(theme.ColorNameError)
	case ToneCount:
		return theme.Color(ColorNameBadge), theme.Color(ColorNameBadgeText)
	default:
		return theme.Color(theme.ColorNameButton), theme.Color(theme.ColorNamePlaceHolder)
	}
}

// NewPill makes a pill showing text.
func NewPill(text string) *Pill {
	p := Pill{text: text}
	p.ExtendBaseWidget(&p)

	return &p
}

// Set changes the pill's text; empty hides it.
func (p *Pill) Set(text string) {
	if p.text != text {
		p.text = text
		p.Refresh()
	}
}

// Text is the pill's text.
func (p *Pill) Text() string {
	return p.text
}

// CreateRenderer implements fyne.Widget.
func (p *Pill) CreateRenderer() fyne.WidgetRenderer {
	r := pillRenderer{p: p, bg: canvas.NewRectangle(nil), text: canvas.NewText("", nil)}
	r.text.TextStyle.Bold = true
	r.Refresh()

	return &r
}

type pillRenderer struct {
	p    *Pill
	bg   *canvas.Rectangle
	text *canvas.Text
}

func (r *pillRenderer) Layout(size fyne.Size) {
	r.bg.Resize(size)
	r.bg.CornerRadius = size.Height / 2

	ts := r.text.MinSize()
	r.text.Move(fyne.NewPos((size.Width-ts.Width)/2, (size.Height-ts.Height)/2))
	r.text.Resize(ts)
}

func (r *pillRenderer) MinSize() fyne.Size {
	if r.p.text == "" {
		return fyne.NewSize(0, 0)
	}

	ts := r.text.MinSize()

	return fyne.NewSize(max(ts.Width+14, ts.Height+2), ts.Height+2)
}

func (r *pillRenderer) Refresh() {
	r.text.Text = r.p.text
	r.text.TextSize = theme.Size(theme.SizeNameCaptionText)
	r.bg.FillColor, r.text.Color = r.p.look()

	if r.p.text == "" {
		r.bg.Hide()
		r.text.Hide()
	} else {
		r.bg.Show()
		r.text.Show()
	}

	r.Layout(r.p.Size())
	r.bg.Refresh()
	r.text.Refresh()
}

func (r *pillRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.bg, r.text}
}

func (r *pillRenderer) Destroy() {
	// Nothing to release.
}
