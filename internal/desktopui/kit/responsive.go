package kit

import (
	"sync"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// Fyne lays a container out at whatever width it is given and has no
// breakpoints, so the window adapts through layouts of its own: a row
// that gives up what matters least when it runs out of room (FitRow),
// groups that stack when they do not fit side by side (NewAdaptive), and
// a note that moves above its text when the two do not fit side by side
// (NewMetaColumn).

// Relayout is how a layout that found the height it needs changed asks
// for its page to be laid out again: a scroll does not notice that a
// child's minimum size changed during a layout pass, so the window has
// to refresh the page after it.
//
// psync kept this in a package-level variable, which the window set when
// it was built. Here it is a value the window owns and hands to the
// layouts it builds, so two windows, or two sections of one window built
// in either order, never call each other's. A nil *Relayout asks
// nothing, which is what a test of a bare layout wants.
type Relayout struct {
	mu sync.Mutex
	fn func()
}

// NewRelayout makes a Relayout that does nothing until Set.
func NewRelayout() *Relayout {
	return &Relayout{}
}

// Set says what laying out again is. fn is called from inside a layout
// pass, so it must schedule the refresh rather than do it: psync's
// window runs it on a goroutine that then hands it back to the UI
// goroutine. Until Set is called, or after Set(nil), requests are
// dropped, as they should be while the window is still being built.
func (r *Relayout) Set(fn func()) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.fn = fn
}

// Request asks for the page to be laid out again.
func (r *Relayout) Request() {
	if r == nil {
		return
	}

	r.mu.Lock()
	fn := r.fn
	r.mu.Unlock()

	if fn != nil {
		fn()
	}
}

// Priorities of a row's items: what has the lowest is dropped first.
const (
	PrioDetail = 1  // a note, such as which key a request is for
	PrioInfo   = 2  // a state or a count
	PrioKeep   = 99 // dots, icons and buttons: never dropped
)

// FitItem is one item of a FitRow.
type FitItem struct {
	Obj fyne.CanvasObject
	// Alt is a shorter form, shown before the item is dropped.
	Alt fyne.CanvasObject
	// Prio is how much the item matters; see the Prio constants.
	Prio int
	// Main is the item that names the row. It takes the room the rest
	// leave, and is cut short with an ellipsis only once nothing else
	// can go.
	Main bool
	// Right puts the item at the row's right end.
	Right bool
}

// fitRow is a row of items, left and right, that keeps to its width:
// when the items do not fit, the least important one is swapped for its
// shorter form, or dropped, until they do. It never overlaps.
type fitRow struct {
	items []FitItem
	gap   float32
	// edges says the row is a card's, so the item shown at either end is
	// inset to line up with the card's text unless it keeps that inset
	// itself (KeepsTextInset).
	edges bool
}

// NewFitRow lays items out in a row that keeps to its width by giving up
// what matters least: an item's shorter form first, then the item.
func NewFitRow(items ...FitItem) fyne.CanvasObject {
	return newFitRow(false, items...)
}

// NewInsetFitRow is NewFitRow for a line on a card that starts at the
// card's text, such as the notes under a row's name: what it draws at
// either end is inset to line up with the text, as Row's is.
func NewInsetFitRow(items ...FitItem) fyne.CanvasObject {
	return newFitRow(true, items...)
}

func newFitRow(edges bool, items ...FitItem) fyne.CanvasObject {
	r := fitRow{items: items, gap: theme.Padding(), edges: edges}

	objs := make([]fyne.CanvasObject, 0, 2*len(items))
	for _, it := range items {
		objs = append(objs, it.Obj)
		if it.Alt != nil {
			objs = append(objs, it.Alt)
		}
	}

	return container.New(&r, objs...)
}

// natural is the width an item would like: for the main item its whole
// text, though its minimum is the ellipsis.
func natural(o fyne.CanvasObject) float32 {
	switch l := o.(type) {
	case *widget.Label:
		return labelWidth(l)
	case *TapLabel:
		return labelWidth(&l.Label)
	}

	return o.MinSize().Width
}

func labelWidth(l *widget.Label) float32 {
	size := theme.TextSize()
	if l.SizeName != "" {
		size = theme.Size(l.SizeName)
	}

	// Two pixels over: the label cuts its text short when it is wider
	// than its room by any fraction, and the rendered width is rounded.
	return fyne.MeasureText(l.Text, size, l.TextStyle).Width + 2*theme.InnerPadding() + 2
}

// Layout implements fyne.Layout.
func (r *fitRow) Layout(_ []fyne.CanvasObject, size fyne.Size) {
	// How each item is shown: 0 in full, 1 by its shorter form, 2 not.
	form := make([]int, len(r.items))

	width := func(i int) float32 {
		it := r.items[i]

		switch {
		case form[i] == 2:
			return 0
		case form[i] == 1:
			return it.Alt.MinSize().Width
		case it.Main:
			return natural(it.Obj)
		}

		return it.Obj.MinSize().Width
	}

	total := func() float32 {
		var w float32

		n := 0

		for i := range r.items {
			if form[i] != 2 {
				w += width(i)
				n++
			}
		}

		lead, trail := r.insets(form)

		return w + r.gap*float32(max(n-1, 0)) + lead + trail
	}

	for total() > size.Width {
		// The least important item still shown in full or short.
		pick := -1

		for i, it := range r.items {
			if it.Main || it.Prio >= PrioKeep || form[i] == 2 {
				continue
			}

			if pick < 0 || it.Prio < r.items[pick].Prio ||
				(it.Prio == r.items[pick].Prio && i > pick) {
				pick = i
			}
		}

		if pick < 0 {
			break
		}

		if form[pick] == 0 && r.items[pick].Alt != nil {
			form[pick] = 1
		} else {
			form[pick] = 2
		}
	}

	// What the items leave, negative when even the shortest forms do not
	// fit: the main item is then cut short by that much.
	spare := size.Width - total()

	lead, trail := r.insets(form)
	x, right := lead, size.Width-trail

	place := func(o fyne.CanvasObject, w float32, atRight bool) {
		h := min(o.MinSize().Height, size.Height)
		y := (size.Height - h) / 2

		if atRight {
			right -= w
			o.Move(fyne.NewPos(right, y))
			right -= r.gap
		} else {
			o.Move(fyne.NewPos(x, y))
			x += w + r.gap
		}

		o.Resize(fyne.NewSize(w, h))
	}

	// Right items from the right end inwards.
	for i := len(r.items) - 1; i >= 0; i-- {
		it := r.items[i]
		if it.Right {
			r.show(it, form[i])

			if form[i] != 2 {
				place(r.shown(it, form[i]), width(i), true)
			}
		}
	}

	for i, it := range r.items {
		if it.Right {
			continue
		}

		r.show(it, form[i])

		if form[i] == 2 {
			continue
		}

		w := width(i)
		if it.Main {
			// Its whole text when there is room, else what is left; the
			// room it does not need stays between left and right.
			w = min(w+min(spare, 0), right-x)
			w = max(w, it.Obj.MinSize().Width)
		}

		place(r.shown(it, form[i]), w, false)
	}
}

func (r *fitRow) shown(it FitItem, form int) fyne.CanvasObject {
	if form == 1 {
		return it.Alt
	}

	return it.Obj
}

func (r *fitRow) show(it FitItem, form int) {
	ShowIf(it.Obj, form == 0)

	if it.Alt != nil {
		ShowIf(it.Alt, form == 1)
	}
}

// MinSize implements fyne.Layout: what the row needs with everything
// that may go gone and the main item cut to its ellipsis.
func (r *fitRow) MinSize([]fyne.CanvasObject) fyne.Size {
	var (
		w, h float32
		n    int
	)

	for _, it := range r.items {
		m := it.Obj.MinSize()
		if it.Alt != nil {
			h = max(h, it.Alt.MinSize().Height)
		}

		h = max(h, m.Height)

		if it.Main || it.Prio >= PrioKeep {
			w += m.Width
			n++
		}
	}

	// The ends of the row at its narrowest: what may go has gone.
	form := make([]int, len(r.items))
	for i, it := range r.items {
		if !it.Main && it.Prio < PrioKeep {
			form[i] = 2
		}
	}

	lead, trail := r.insets(form)

	return fyne.NewSize(w+r.gap*float32(max(n-1, 0))+lead+trail, h)
}

// insets is the room kept at the row's two ends for the items shown there
// in the given forms: the first item shown on the left and the last shown
// on the right, which is the one at the right end.
func (r *fitRow) insets(form []int) (lead, trail float32) {
	if !r.edges {
		return 0, 0
	}

	leadDone := false

	for i, it := range r.items {
		if form[i] == 2 {
			continue
		}

		o := r.shown(it, form[i])

		if it.Right {
			trail = edgeInset(o)
		} else if !leadDone {
			lead, leadDone = edgeInset(o), true
		}
	}

	return lead, trail
}

// adaptive lays its objects out side by side while they fit, and stacks
// them when they do not. Side by side, equal gives them equal columns, as
// for cards; otherwise the first takes what the others leave, as a title
// beside its controls.
type adaptive struct {
	relayout *Relayout
	gap      float32
	equal    bool
	// need is the width a column must have when equal; 0 means its
	// minimum.
	need float32
	// stacked is how it was laid out last, which its minimum size
	// follows.
	stacked bool
	// top aligns the objects' tops side by side rather than centring
	// them, as a page's main column and its aside want.
	top bool
	// ruled says the last object is a rule to draw in the gap between the
	// first two: down it side by side, and across it stacked.
	ruled bool
}

// split takes the rule off the objects, when there is one.
func (a *adaptive) split(objs []fyne.CanvasObject) ([]fyne.CanvasObject, fyne.CanvasObject) {
	if !a.ruled || len(objs) == 0 {
		return objs, nil
	}

	return objs[:len(objs)-1], objs[len(objs)-1]
}

// NewAdaptive lays objs out side by side while they fit and stacks them
// when they do not, asking r to lay the page out again when it switches.
// With equal, side by side gives them equal columns of at least need
// (0: their minimum); without, the first takes what the others leave.
func NewAdaptive(r *Relayout, equal bool, gap, need float32, objs ...fyne.CanvasObject) *fyne.Container {
	return container.New(&adaptive{relayout: r, gap: gap, equal: equal, need: need}, objs...)
}

// NewAside lays a page's main column out with an aside to its right,
// their tops level, while main's minimum and the aside's preferred width
// (NewPreferred) fit side by side, and stacks the aside under main when
// they do not. Main takes what the aside leaves.
func NewAside(r *Relayout, gap float32, main, aside fyne.CanvasObject) *fyne.Container {
	return container.New(&adaptive{relayout: r, gap: gap, top: true}, main, aside)
}

// NewRuledAside is NewAside with a hairline in the gap between the two: a
// line down between them side by side, and across between them stacked.
func NewRuledAside(r *Relayout, gap float32, main, aside fyne.CanvasObject) *fyne.Container {
	return container.New(&adaptive{relayout: r, gap: gap, top: true, ruled: true},
		main, aside, NewSurface(ColorNameBorder, "", 0))
}

// needs is the width objs take side by side; the rule is already off them.
func (a *adaptive) needs(objs []fyne.CanvasObject) float32 {
	var w float32

	for _, o := range objs {
		if a.equal && a.need > 0 {
			w += max(a.need, o.MinSize().Width)
		} else {
			w += PreferredWidth(o)
		}
	}

	return w + a.gap*float32(max(len(objs)-1, 0))
}

// Layout implements fyne.Layout.
func (a *adaptive) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	// Not laid out yet, as while the window is being built: nothing to
	// decide.
	if size.Width <= 0 {
		return
	}

	objs, rule := a.split(objs)

	stacked := size.Width < a.needs(objs)
	if stacked != a.stacked {
		a.stacked = stacked
		// The height it needs changed: lay the page out again.
		a.relayout.Request()
	}

	if stacked {
		y := float32(0)

		for i, o := range objs {
			h := o.MinSize().Height
			o.Move(fyne.NewPos(0, y))
			o.Resize(fyne.NewSize(size.Width, h))
			y += h + a.gap

			if i == 0 && rule != nil {
				rule.Move(fyne.NewPos(0, y-a.gap/2))
				rule.Resize(fyne.NewSize(size.Width, 1))
			}
		}

		return
	}

	if a.equal {
		w := (size.Width - a.gap*float32(len(objs)-1)) / float32(len(objs))

		for i, o := range objs {
			o.Move(fyne.NewPos(float32(i)*(w+a.gap), 0))
			o.Resize(fyne.NewSize(w, size.Height))
		}

		return
	}

	x := size.Width

	for i := len(objs) - 1; i > 0; i-- {
		m := objs[i].MinSize()
		w := PreferredWidth(objs[i])
		x -= w
		objs[i].Move(fyne.NewPos(x, a.y(size, m)))
		objs[i].Resize(fyne.NewSize(w, m.Height))

		x -= a.gap
	}

	m := objs[0].MinSize()
	objs[0].Move(fyne.NewPos(0, a.y(size, m)))
	objs[0].Resize(fyne.NewSize(max(x, 0), m.Height))

	if rule != nil {
		rule.Move(fyne.NewPos(max(x, 0)+a.gap/2, 0))
		rule.Resize(fyne.NewSize(1, size.Height))
	}
}

// y is where an object side by side starts: at the top, or centred.
func (a *adaptive) y(size, m fyne.Size) float32 {
	if a.top {
		return 0
	}

	return (size.Height - m.Height) / 2
}

// MinSize implements fyne.Layout. Its width is always the stacked one:
// asking for the side-by-side width would make a scrolling page give it
// that, and it would never stack. Its height follows how it was laid out
// last.
func (a *adaptive) MinSize(objs []fyne.CanvasObject) fyne.Size {
	objs, _ = a.split(objs)

	var out fyne.Size

	for _, o := range objs {
		m := o.MinSize()
		out.Width = max(out.Width, m.Width)

		if a.stacked {
			out.Height += m.Height
		} else {
			out.Height = max(out.Height, m.Height)
		}
	}

	if a.stacked {
		out.Height += a.gap * float32(max(len(objs)-1, 0))
	}

	return out
}

// metaColumn lays out a quiet note, such as who did something and when,
// in a column beside its text while there is room for both, and above it
// when there is not.
type metaColumn struct {
	relayout     *Relayout
	width, below float32
	above        bool
}

// NewMetaColumn puts meta in a column width wide beside text, or above
// text once the whole is narrower than below, asking r to lay the page
// out again when it switches.
func NewMetaColumn(r *Relayout, width, below float32, meta, text fyne.CanvasObject) *fyne.Container {
	return container.New(&metaColumn{relayout: r, width: width, below: below}, meta, text)
}

// Layout implements fyne.Layout.
func (m *metaColumn) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	if size.Width <= 0 {
		return
	}

	above := size.Width < m.below
	if above != m.above {
		m.above = above

		m.relayout.Request()
	}

	meta, text := objs[0], objs[1]

	if above {
		h := meta.MinSize().Height
		meta.Move(fyne.NewPos(0, 0))
		meta.Resize(fyne.NewSize(size.Width, h))
		text.Move(fyne.NewPos(0, h-theme.InnerPadding()))
		text.Resize(fyne.NewSize(size.Width, size.Height-h+theme.InnerPadding()))

		return
	}

	meta.Move(fyne.NewPos(0, 0))
	meta.Resize(fyne.NewSize(m.width, meta.MinSize().Height))
	text.Move(fyne.NewPos(m.width, 0))
	text.Resize(fyne.NewSize(size.Width-m.width, size.Height))
}

// MinSize implements fyne.Layout.
func (m *metaColumn) MinSize(objs []fyne.CanvasObject) fyne.Size {
	meta, text := objs[0].MinSize(), objs[1].MinSize()

	if m.above {
		return fyne.NewSize(max(meta.Width, text.Width), meta.Height+text.Height-theme.InnerPadding())
	}

	return fyne.NewSize(m.width+text.Width, max(meta.Height, text.Height))
}

// preferred holds its one object at the size it is given, but tells
// adaptive the width it would like beside others, which may be more than
// it needs.
type preferred struct {
	width float32
}

// NewPreferred holds o, telling NewAdaptive it would like width beside
// others, though it needs only its minimum.
func NewPreferred(width float32, o fyne.CanvasObject) *fyne.Container {
	return container.New(&preferred{width: width}, o)
}

// Layout implements fyne.Layout.
func (p *preferred) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	for _, o := range objs {
		o.Move(fyne.NewPos(0, 0))
		o.Resize(size)
	}
}

// MinSize implements fyne.Layout.
func (p *preferred) MinSize(objs []fyne.CanvasObject) fyne.Size {
	var out fyne.Size
	for _, o := range objs {
		out = out.Max(o.MinSize())
	}

	return out
}

// PreferredWidth is the width an object would like beside others.
func PreferredWidth(o fyne.CanvasObject) float32 {
	if c, ok := o.(*fyne.Container); ok {
		if p, ok := c.Layout.(*preferred); ok {
			return max(p.width, o.MinSize().Width)
		}
	}

	return o.MinSize().Width
}

// shrinkable holds its one object at the size it is given, and asks for
// no more width than it says, however wide the object would like to be:
// an entry's minimum follows its placeholder.
type shrinkable struct {
	width float32
}

// NewShrinkable holds o at whatever size it is given, asking for no more
// than width, however wide o would like to be.
func NewShrinkable(width float32, o fyne.CanvasObject) *fyne.Container {
	return container.New(&shrinkable{width: width}, o)
}

// Layout implements fyne.Layout.
func (s *shrinkable) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	for _, o := range objs {
		o.Move(fyne.NewPos(0, 0))
		o.Resize(size)
	}
}

// MinSize implements fyne.Layout.
func (s *shrinkable) MinSize(objs []fyne.CanvasObject) fyne.Size {
	var h float32
	for _, o := range objs {
		h = max(h, o.MinSize().Height)
	}

	return fyne.NewSize(s.width, h)
}
