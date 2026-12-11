package kit

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// PageMargin is the page's side margin, which the header and the tab bar
// keep and the scrolling content puts inside its scroll, so that the
// scroll reaches the window's edge.
const PageMargin = 36

// TabItem is one tab: its name and what it shows.
type TabItem struct {
	Text    string
	Content fyne.CanvasObject
}

// Tabs is a page's tabs: a bar of names kept to the page's margins, as
// Fyne's AppTabs cannot, over the selected tab's content, which runs to
// the edges. Use it on the UI goroutine.
type Tabs struct {
	Items []*TabItem
	// OnSelected is called when another tab is put on screen.
	OnSelected func(*TabItem)

	selected int
	buttons  []*tabButton
	content  *fyne.Container
	obj      fyne.CanvasObject
}

// PageScroll is a page, or a tab's content, that scrolls with the page: a
// scroll from edge to edge, with the margins inside it.
//
// It asks for no width of its own. A page is laid out at the window's
// width, and something on it that cannot wrap — a check's label, a line
// with no spaces in it — is cut off at the edge rather than widening the
// window: Fyne grows a window to the minimum width of what it holds, and a
// window grown that way from inside was left redrawing the new strip
// half-blank until it lost the focus.
func PageScroll(content fyne.CanvasObject) fyne.CanvasObject {
	return container.NewVScroll(container.New(widthFree{}, Pad(16, 24, PageMargin, PageMargin, content)))
}

// widthFree lays its objects out over the whole of its size and asks for
// their height but none of their width.
type widthFree struct{}

// Layout implements fyne.Layout.
func (widthFree) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	for _, o := range objs {
		o.Move(fyne.NewPos(0, 0))
		o.Resize(size)
	}
}

// MinSize implements fyne.Layout.
func (widthFree) MinSize(objs []fyne.CanvasObject) fyne.Size {
	var h float32
	for _, o := range objs {
		h = max(h, o.MinSize().Height)
	}

	return fyne.NewSize(0, h)
}

// PageInset is a tab's content that scrolls by itself, such as a list:
// kept to the margins.
func PageInset(content fyne.CanvasObject) fyne.CanvasObject {
	return Pad(16, 16, PageMargin, PageMargin, content)
}

// NewTabs makes tabs of items, the first on screen.
func NewTabs(items ...*TabItem) *Tabs {
	t := Tabs{Items: items, content: container.NewStack()}

	bar := container.NewHBox()

	for i, it := range items {
		b := newTabButton(it.Text, func() {
			t.SelectIndex(i)
		})
		t.buttons = append(t.buttons, b)
		bar.Add(b)
		t.content.Add(it.Content)
	}

	// The bar scrolls sideways rather than widen a narrow page.
	head := container.NewVBox(container.NewHScroll(bar), container.New(Hairline{},
		NewSurface(ColorNameBorder, "", 0)))

	t.obj = container.NewBorder(Pad(0, 0, PageMargin, PageMargin, head), nil, nil, nil, t.content)
	t.show()

	return &t
}

// Object is what to put on the page.
func (t *Tabs) Object() fyne.CanvasObject {
	return t.obj
}

// Selected is the tab on screen.
func (t *Tabs) Selected() *TabItem {
	return t.Items[t.selected]
}

// SelectIndex puts a tab on screen by its place.
func (t *Tabs) SelectIndex(i int) {
	if i < 0 || i >= len(t.Items) || i == t.selected {
		return
	}

	t.selected = i
	t.show()

	if t.OnSelected != nil {
		t.OnSelected(t.Items[i])
	}
}

// Select puts a tab on screen.
func (t *Tabs) Select(it *TabItem) {
	for i, x := range t.Items {
		if x == it {
			t.SelectIndex(i)
		}
	}
}

func (t *Tabs) show() {
	for i, it := range t.Items {
		ShowIf(it.Content, i == t.selected)
		t.buttons[i].setSelected(i == t.selected)
	}

	t.content.Refresh()
}

// tabButton is a tab's name in the bar: bold, in the accent and
// underlined while its tab is on screen.
type tabButton struct {
	widget.BaseWidget

	text     string
	selected bool
	hovered  bool
	onTapped func()
}

var (
	_ fyne.Tappable      = (*tabButton)(nil)
	_ desktop.Hoverable  = (*tabButton)(nil)
	_ desktop.Cursorable = (*tabButton)(nil)
)

func newTabButton(text string, tapped func()) *tabButton {
	b := tabButton{text: text, onTapped: tapped}
	b.ExtendBaseWidget(&b)

	return &b
}

func (b *tabButton) setSelected(on bool) {
	if b.selected != on {
		b.selected = on
		b.Refresh()
	}
}

// Tapped implements fyne.Tappable.
func (b *tabButton) Tapped(*fyne.PointEvent) {
	if b.onTapped != nil {
		b.onTapped()
	}
}

// Cursor implements desktop.Cursorable.
func (b *tabButton) Cursor() desktop.Cursor {
	return desktop.PointerCursor
}

// MouseIn implements desktop.Hoverable.
func (b *tabButton) MouseIn(*desktop.MouseEvent) {
	b.hovered = true
	b.Refresh()
}

// MouseMoved implements desktop.Hoverable.
func (b *tabButton) MouseMoved(*desktop.MouseEvent) {
	// Hovering is decided on the way in and out.
}

// MouseOut implements desktop.Hoverable.
func (b *tabButton) MouseOut() {
	b.hovered = false
	b.Refresh()
}

// CreateRenderer implements fyne.Widget.
func (b *tabButton) CreateRenderer() fyne.WidgetRenderer {
	r := tabRenderer{b: b, text: canvas.NewText(b.text, nil), line: canvas.NewRectangle(nil)}
	r.Refresh()

	return &r
}

type tabRenderer struct {
	b    *tabButton
	text *canvas.Text
	line *canvas.Rectangle
}

// The tab's room round its name, and the gap to the next one.
const (
	tabPadX = 0
	tabGap  = 24
	tabPadY = 10
)

func (r *tabRenderer) Layout(size fyne.Size) {
	ts := r.text.MinSize()
	r.text.Move(fyne.NewPos(tabPadX, (size.Height-ts.Height)/2-1))
	r.text.Resize(ts)
	r.line.Move(fyne.NewPos(0, size.Height-2))
	r.line.Resize(fyne.NewSize(ts.Width+2*tabPadX, 2))
}

func (r *tabRenderer) MinSize() fyne.Size {
	// Bold or not, the same room, so that the bar does not shift.
	bold := fyne.MeasureText(r.b.text, theme.TextSize(), fyne.TextStyle{Bold: true})

	return fyne.NewSize(bold.Width+2*tabPadX+tabGap, bold.Height+2*tabPadY)
}

func (r *tabRenderer) Refresh() {
	r.text.Text = r.b.text
	r.text.TextSize = theme.TextSize()
	r.text.TextStyle.Bold = true
	r.text.Color = theme.Color(theme.ColorNameForeground)
	r.line.FillColor = theme.Color(theme.ColorNamePrimary)
	r.line.Hidden = !r.b.selected

	switch {
	case r.b.selected:
		r.text.Color = theme.Color(theme.ColorNamePrimary)
	case r.b.hovered:
		r.text.Color = theme.Color(theme.ColorNamePlaceHolder)
	}

	r.text.Refresh()
	r.line.Refresh()
}

func (r *tabRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.text, r.line}
}

func (r *tabRenderer) Destroy() {
	// Nothing to release.
}
