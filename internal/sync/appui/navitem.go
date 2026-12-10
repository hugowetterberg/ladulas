package appui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// navItem is a sidebar entry as the design draws it: an icon and a name
// in a 32 px row with 8 px corners, a count pill on the right, and while
// its page is on screen a raised background with a hairline ring and a
// bold name.
type navItem struct {
	widget.BaseWidget

	icon     string
	text     string
	badge    string
	selected bool
	hovered  bool
	onTapped func()
}

var (
	_ fyne.Tappable     = (*navItem)(nil)
	_ desktop.Hoverable = (*navItem)(nil)
)

func newNavItem(icon, text string, tapped func()) *navItem {
	n := navItem{icon: icon, text: text, onTapped: tapped}
	n.ExtendBaseWidget(&n)

	return &n
}

// setSelected marks whether the entry's page is on screen.
func (n *navItem) setSelected(on bool) {
	if n.selected != on {
		n.selected = on
		n.Refresh()
	}
}

// setBadge sets the count pill; empty hides it.
func (n *navItem) setBadge(text string) {
	if n.badge != text {
		n.badge = text
		n.Refresh()
	}
}

// Tapped implements fyne.Tappable.
func (n *navItem) Tapped(*fyne.PointEvent) {
	if n.onTapped != nil {
		n.onTapped()
	}
}

// MouseIn implements desktop.Hoverable.
func (n *navItem) MouseIn(*desktop.MouseEvent) {
	n.hovered = true
	n.Refresh()
}

// MouseMoved implements desktop.Hoverable.
func (n *navItem) MouseMoved(*desktop.MouseEvent) {}

// MouseOut implements desktop.Hoverable.
func (n *navItem) MouseOut() {
	n.hovered = false
	n.Refresh()
}

// CreateRenderer implements fyne.Widget.
func (n *navItem) CreateRenderer() fyne.WidgetRenderer {
	r := navRenderer{
		n:     n,
		bg:    canvas.NewRectangle(nil),
		icon:  newIconView(n.icon, theme.ColorNameForeground, 16),
		label: widget.NewLabel(n.text),
		pill:  newPill(""),
	}

	row := container.NewBorder(nil, nil,
		container.New(layout.NewCustomPaddedLayout(0, 0, 10, 0), r.icon),
		container.New(layout.NewCustomPaddedLayout(0, 0, 0, 8), container.NewCenter(r.pill)),
		r.label)
	r.content = container.NewStack(r.bg, row)
	r.Refresh()

	return &r
}

type navRenderer struct {
	n       *navItem
	bg      *canvas.Rectangle
	icon    *iconView
	label   *widget.Label
	pill    *pill
	content *fyne.Container
}

func (r *navRenderer) Layout(size fyne.Size) {
	r.content.Resize(size)
}

func (r *navRenderer) MinSize() fyne.Size {
	return fyne.NewSize(r.content.MinSize().Width, 32)
}

func (r *navRenderer) Refresh() {
	r.bg.CornerRadius = 8
	r.bg.StrokeWidth = 0

	switch {
	case r.n.selected:
		r.bg.FillColor = theme.Color(colorNameNavSelected)
		r.bg.StrokeColor = theme.Color(colorNameNavRing)
		r.bg.StrokeWidth = 1
	case r.n.hovered:
		r.bg.FillColor = theme.Color(theme.ColorNameHover)
	default:
		r.bg.FillColor = nil
	}

	r.label.TextStyle.Bold = r.n.selected
	r.label.SetText(r.n.text)
	r.icon.set(r.n.icon, theme.ColorNameForeground)
	r.icon.Refresh()
	r.pill.set(r.n.badge)
	r.bg.Refresh()
	// The pill's size follows its text: lay the row out again.
	r.content.Refresh()
}

func (r *navRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.content}
}

func (r *navRenderer) Destroy() {}

// pill is a small count on a tinted, fully rounded background.
type pill struct {
	widget.BaseWidget

	text string
}

func newPill(text string) *pill {
	p := pill{text: text}
	p.ExtendBaseWidget(&p)

	return &p
}

func (p *pill) set(text string) {
	if p.text != text {
		p.text = text
		p.Refresh()
	}
}

// Text is the pill's count, for tests.
func (p *pill) Text() string {
	return p.text
}

// CreateRenderer implements fyne.Widget.
func (p *pill) CreateRenderer() fyne.WidgetRenderer {
	r := pillRenderer{p: p, bg: canvas.NewRectangle(nil), text: canvas.NewText("", nil)}
	r.text.TextStyle.Bold = true
	r.Refresh()

	return &r
}

type pillRenderer struct {
	p    *pill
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
	r.text.Color = theme.Color(colorNameBadgeText)
	r.bg.FillColor = theme.Color(colorNameBadge)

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

func (r *pillRenderer) Destroy() {}
