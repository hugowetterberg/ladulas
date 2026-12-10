package appui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// The page's side margin, which the header and the tab bar keep and the
// scrolling content puts inside its scroll, so that the scroll reaches
// the window's edge.
const pageMargin = 36

// tabItem is one tab: its name and what it shows.
type tabItem struct {
	Text    string
	Content fyne.CanvasObject
}

// tabs is a page's tabs: a bar of names kept to the page's margins, as
// Fyne's AppTabs cannot, over the selected tab's content, which runs to
// the edges. It is used on the UI goroutine.
type tabs struct {
	Items      []*tabItem
	OnSelected func(*tabItem)

	selected int
	buttons  []*tabButton
	content  *fyne.Container
	obj      fyne.CanvasObject
}

// pageScroll is a tab's content that scrolls with the page: a scroll from
// edge to edge, with the margins inside it.
func pageScroll(content fyne.CanvasObject) fyne.CanvasObject {
	return container.NewVScroll(pad(16, 24, pageMargin, pageMargin, content))
}

// pageInset is a tab's content that scrolls by itself, such as a list:
// kept to the margins.
func pageInset(content fyne.CanvasObject) fyne.CanvasObject {
	return pad(16, 16, pageMargin, pageMargin, content)
}

func newTabs(items ...*tabItem) *tabs {
	t := tabs{Items: items, content: container.NewStack()}

	bar := container.NewHBox()

	for i, it := range items {
		b := newTabButton(it.Text, func() { t.SelectIndex(i) })
		t.buttons = append(t.buttons, b)
		bar.Add(b)
		t.content.Add(it.Content)
	}

	// The bar scrolls sideways rather than widen a narrow page.
	head := container.NewVBox(container.NewHScroll(bar), container.New(&hairline{},
		newSurface(colorNameBorder, "", 0)))

	t.obj = container.NewBorder(pad(0, 0, pageMargin, pageMargin, head), nil, nil, nil, t.content)
	t.show()

	return &t
}

// Selected is the tab on screen.
func (t *tabs) Selected() *tabItem {
	return t.Items[t.selected]
}

// SelectIndex puts a tab on screen by its place.
func (t *tabs) SelectIndex(i int) {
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
func (t *tabs) Select(it *tabItem) {
	for i, x := range t.Items {
		if x == it {
			t.SelectIndex(i)
		}
	}
}

func (t *tabs) show() {
	for i, it := range t.Items {
		showIf(it.Content, i == t.selected)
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
func (b *tabButton) MouseMoved(*desktop.MouseEvent) {}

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

func (r *tabRenderer) Destroy() {}
