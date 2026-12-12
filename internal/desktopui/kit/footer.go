package kit

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// The footer is where a page, an editor or a sheet keeps what it does as a
// whole: pinned under the part that scrolls, behind a hairline, so that Save
// is in the same place however long the form is and however far down
// somebody has read. It is the approval popups' footer at the size of a
// page (the design's Popup boards):
//
//   - the primary action is rightmost and filled;
//   - the secondary ones — Cancel, Close, Back — are to its left;
//   - a destructive one is at the far left, apart from the rest and
//     outlined in the danger colour, so that it is never where the eye
//     goes for the primary;
//   - what the last press said, a failure most often, sits between the
//     two, where it is in view whatever is scrolled;
//   - a key that also presses a button is shown on it as a chip, and only
//     a key the window really answers to.
//
// What a footer is for is in docs/architecture.md §12, under "The footer".

// FooterPadding is the room above and below a footer's buttons. It is the
// same on every page and sheet.
const FooterPadding = 12

// footerGap is the room between two of a footer's buttons.
const footerGap = 8

// footerRole is where an action goes in a footer.
type footerRole int

const (
	roleDanger footerRole = iota
	roleSecondary
	rolePrimary
)

// FooterItem is one of a footer's actions. The footer gives its button the
// style its place calls for, whatever it was made with.
type FooterItem struct {
	button *Button
	key    string
	role   footerRole
}

// DangerAction is a footer's destructive action — Delete, Remove, Refuse,
// Revoke — drawn outlined at the far left (ButtonDanger). A footer has at
// most one.
func DangerAction(b *Button) FooterItem {
	return FooterItem{button: b, role: roleDanger}
}

// SecondaryAction is a way out of a page or a sheet, such as Cancel or
// Close, drawn to the primary's left (ButtonSecondary). key names the key
// that also presses it, such as "Esc", drawn on it in a chip (Button.Key),
// or is empty.
func SecondaryAction(b *Button, key string) FooterItem {
	return FooterItem{button: b, key: key, role: roleSecondary}
}

// PrimaryAction is what a page or a sheet is for — Save, Generate, Accept
// — drawn filled at the far right (ButtonPrimary). key is as for
// SecondaryAction.
func PrimaryAction(b *Button, key string) FooterItem {
	return FooterItem{button: b, key: key, role: rolePrimary}
}

// Footer is the strip of actions pinned under a scrolling page or sheet.
// Use it on the UI goroutine.
type Footer struct {
	obj    *fyne.Container
	pad    *fyne.Container
	box    *fyne.Container
	status *widget.Label
	// host is what WithFooter pinned it in, laid out again when the footer
	// comes and goes.
	host *fyne.Container
}

// NewFooter lays out a footer's actions in the order the convention gives
// them, whatever order they are passed in; the secondary actions keep
// theirs, left to right. It is inset by PageMargin at the sides, which lines
// its buttons up with a page's cards; a sheet sets its own with SetSides.
func NewFooter(items ...FooterItem) *Footer {
	f := &Footer{status: widget.NewLabel("")}
	f.status.Wrapping = fyne.TextWrapWord
	f.status.Hide()

	var (
		left             fyne.CanvasObject
		secondary, right []fyne.CanvasObject
	)

	for _, it := range items {
		it.button.Key = it.key

		switch it.role {
		case roleDanger:
			it.button.Style = ButtonDanger
			left = it.button
		case roleSecondary:
			it.button.Style = ButtonSecondary
			secondary = append(secondary, it.button)
		case rolePrimary:
			it.button.Style = ButtonPrimary
			right = append(right, it.button)
		}

		it.button.Refresh()
	}

	actions := container.New(&hRow{gap: footerGap}, append(secondary, right...)...)

	var lead fyne.CanvasObject
	if left != nil {
		// The status keeps its distance from the destructive button, so
		// that a sentence is never read as the button's label.
		lead = Pad(0, 0, 0, 2*footerGap, container.NewCenter(left))
	}

	// The status takes the room between, from its leading edge, and keeps
	// its distance from the actions as it does from the danger button.
	row := container.NewBorder(nil, nil, lead, container.NewCenter(actions),
		Pad(0, 0, 0, 2*footerGap, f.statusBox()))

	f.pad = container.New(paddedLayout(FooterPadding, FooterPadding, PageMargin, PageMargin), row)
	// Opaque, so that nothing scrolled under its edge shows through.
	f.obj = container.NewStack(NewSurface(theme.ColorNameBackground, "", 0),
		container.New(TightVBox{}, Divider(), f.pad))

	return f
}

// statusBox holds the status at the leading edge of the room it is given.
func (f *Footer) statusBox() fyne.CanvasObject {
	f.box = container.New(&leadingFill{}, f.status)

	return f.box
}

// UseStatus makes l the footer's status line in place of its own: a page
// that says how a press went with a label it made before the footer.
func (f *Footer) UseStatus(l *widget.Label) {
	l.Wrapping = fyne.TextWrapWord
	f.status = l
	f.box.Objects = []fyne.CanvasObject{l}
	f.box.Refresh()
}

// Object is the footer to place under a scroll.
func (f *Footer) Object() fyne.CanvasObject {
	return f.obj
}

// Status is the line in the footer that says how the last press went. It
// is hidden while it says nothing; see Say.
func (f *Footer) Status() *widget.Label {
	return f.status
}

// Say puts a sentence in the footer, or takes it away for an empty one.
func (f *Footer) Say(text string) {
	f.status.SetText(text)
	ShowIf(f.status, text != "")
}

// SetSides changes the room at the footer's sides, to line its buttons up
// with what is above them.
func (f *Footer) SetSides(left, right float32) {
	f.pad.Layout = paddedLayout(FooterPadding, FooterPadding, left, right)
	f.pad.Refresh()
}

// WithFooter pins a footer under content, which is what scrolls.
func WithFooter(content fyne.CanvasObject, f *Footer) fyne.CanvasObject {
	f.host = container.NewBorder(nil, f.obj, nil, nil, content)

	return f.host
}

// SetShown shows the footer or takes it away, giving its room back to what
// scrolls: a page whose only footer is a pending change has none while
// nothing is pending.
func (f *Footer) SetShown(on bool) {
	if on == f.obj.Visible() {
		return
	}

	ShowIf(f.obj, on)

	if f.host != nil {
		f.host.Refresh()
	}
}

func paddedLayout(top, bottom, left, right float32) fyne.Layout {
	return &padded{top: top, bottom: bottom, left: left, right: right}
}

// padded is layout.NewCustomPaddedLayout, which keeps its room in fields a
// footer cannot change once made.
type padded struct {
	top, bottom, left, right float32
}

// Layout implements fyne.Layout.
func (p *padded) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	for _, o := range objs {
		o.Move(fyne.NewPos(p.left, p.top))
		o.Resize(fyne.NewSize(size.Width-p.left-p.right, size.Height-p.top-p.bottom))
	}
}

// MinSize implements fyne.Layout.
func (p *padded) MinSize(objs []fyne.CanvasObject) fyne.Size {
	var out fyne.Size
	for _, o := range objs {
		out = out.Max(o.MinSize())
	}

	return out.AddWidthHeight(p.left+p.right, p.top+p.bottom)
}

// leadingFill gives its object the whole width and its own height, centred
// on the row: a wrapped sentence that takes what room there is.
type leadingFill struct{}

// Layout implements fyne.Layout.
func (*leadingFill) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	for _, o := range objs {
		h := o.MinSize().Height
		o.Move(fyne.NewPos(0, (size.Height-h)/2))
		o.Resize(fyne.NewSize(size.Width, h))
	}
}

// MinSize implements fyne.Layout.
func (*leadingFill) MinSize(objs []fyne.CanvasObject) fyne.Size {
	var out fyne.Size
	for _, o := range objs {
		if o.Visible() {
			out = out.Max(fyne.NewSize(0, o.MinSize().Height))
		}
	}

	return out
}

// hRow lays objects out left to right at their own sizes, a gap apart,
// centred on the row.
type hRow struct {
	gap float32
}

// Layout implements fyne.Layout.
func (r *hRow) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	x := float32(0)

	for _, o := range objs {
		if !o.Visible() {
			continue
		}

		m := o.MinSize()
		o.Move(fyne.NewPos(x, (size.Height-m.Height)/2))
		o.Resize(m)
		x += m.Width + r.gap
	}
}

// MinSize implements fyne.Layout.
func (r *hRow) MinSize(objs []fyne.CanvasObject) fyne.Size {
	var out fyne.Size

	n := 0

	for _, o := range objs {
		if !o.Visible() {
			continue
		}

		m := o.MinSize()
		out.Width += m.Width
		out.Height = max(out.Height, m.Height)
		n++
	}

	if n > 1 {
		out.Width += r.gap * float32(n-1)
	}

	return out
}

// IsPrimary says whether the item is a footer's primary action.
func (it FooterItem) IsPrimary() bool {
	return it.role == rolePrimary
}
