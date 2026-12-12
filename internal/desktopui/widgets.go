package desktopui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	fynedesktop "fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
)

// answerButton is a button on a card's footer, with the keyboard a browser
// gave the viewer's buttons and the arming decision BT put on the answer.
//
// Enter presses the focused button, as it does a focused <button>: that is
// what Enter did in the Wails popup, where the focus was on Approve — or on
// Deny on a grant-only request — and decision AN keeps it. Fyne's button
// answers only Space. Escape refuses from wherever the focus is: a focused
// widget takes every key before the window sees it, so a popup whose
// Escape lived on the canvas alone would stop answering it the moment
// Approve had the focus, which is always.
//
// Enter and Space are taken on the key going down (desktop.Keyable), never
// on TypedKey: TypedKey is called again for every auto-repeat, so a key held
// down from before the card appeared would arrive as a stream of presses,
// and the first one after arming would answer. A key-down is a key that was
// up a moment ago. What a key-down does on a button that approves is the
// answer view's to decide (keyed); on any other button it is the press.
type answerButton struct {
	kit.Button

	// escape is what Escape does here, or nil where it does nothing — the
	// main window's pane, which is not a prompt.
	escape func()
	// keyed is what Enter or Space going down does, nil for the press.
	keyed func()
}

var _ fynedesktop.Keyable = (*answerButton)(nil)

func newAnswerButton(label string, style kit.ButtonStyle, tapped, escape func()) *answerButton {
	b := &answerButton{escape: escape}
	b.Text = label
	b.Style = style
	b.OnTapped = tapped
	b.Height = 38
	b.ExtendBaseWidget(b)

	return b
}

// isPress says a key is one that presses a button.
func isPress(name fyne.KeyName) bool {
	switch name {
	case fyne.KeyReturn, fyne.KeyEnter, fyne.KeySpace:
		return true
	}

	return false
}

// KeyDown implements desktop.Keyable: Enter and Space press the button.
func (b *answerButton) KeyDown(ev *fyne.KeyEvent) {
	if !isPress(ev.Name) || b.Disabled() {
		return
	}

	if b.keyed != nil {
		b.keyed()

		return
	}

	if b.OnTapped != nil {
		b.OnTapped()
	}
}

// KeyUp implements desktop.Keyable.
func (b *answerButton) KeyUp(*fyne.KeyEvent) {}

// TypedKey implements fyne.Focusable. Enter and Space are KeyDown's; here
// they are the repeats, and do nothing.
func (b *answerButton) TypedKey(ev *fyne.KeyEvent) {
	switch {
	case isPress(ev.Name):
		return
	case ev.Name == fyne.KeyEscape:
		if b.escape != nil {
			b.escape()

			return
		}
	}

	b.Button.TypedKey(ev)
}

// escSelect is a select on a card's footer, for the same reason: with the
// focus in it, Escape would otherwise never reach the window.
type escSelect struct {
	widget.Select

	escape func()
}

func newEscSelect(changed func(string), escape func()) *escSelect {
	s := &escSelect{escape: escape}
	s.OnChanged = changed
	s.ExtendBaseWidget(s)

	return s
}

// TypedKey implements fyne.Focusable.
func (s *escSelect) TypedKey(ev *fyne.KeyEvent) {
	if ev.Name == fyne.KeyEscape && s.escape != nil {
		s.escape()

		return
	}

	s.Select.TypedKey(ev)
}

// fold is a row that opens on what is under it: a file of a diff, the (i)
// behind a card, the fuller account behind a trust note. What it opens on
// is built the first time it is opened and kept, so a card with thirty
// files costs thirty rows until somebody reads one. It starts shut. Use it
// on the UI goroutine.
type fold struct {
	obj  *fyne.Container
	head *widget.Button
	body *fyne.Container

	// icon is the head's fixed icon, or nil for a chevron that turns.
	icon  fyne.Resource
	build func() fyne.CanvasObject
	built bool
	open  bool
}

// newFold builds a shut fold. right is drawn at the end of the head's row.
func newFold(title string, icon fyne.Resource, build func() fyne.CanvasObject,
	right ...fyne.CanvasObject,
) *fold {
	f := &fold{icon: icon, build: build}

	f.head = widget.NewButtonWithIcon(title, nil, f.toggle)
	f.head.Alignment = widget.ButtonAlignLeading
	f.head.Importance = widget.LowImportance

	f.body = container.NewVBox()
	f.body.Hide()

	f.setIcon()

	head := fyne.CanvasObject(f.head)
	if len(right) > 0 {
		head = container.NewBorder(nil, nil, nil, container.NewHBox(right...), f.head)
	}

	f.obj = container.New(kit.TightVBox{}, head, f.body)

	return f
}

// toggle opens a shut fold and shuts an open one.
func (f *fold) toggle() {
	f.setOpen(!f.open)
}

func (f *fold) setOpen(open bool) {
	f.open = open

	if open && !f.built {
		f.built = true
		f.body.Add(kit.Pad(0, 4, 12, 0, f.build()))
	}

	kit.ShowIf(f.body, open)
	f.setIcon()
}

// rebuild throws away what the fold opened on, so that the next opening —
// or this one, when it is open — builds it again.
func (f *fold) rebuild() {
	f.body.RemoveAll()
	f.built = false

	if f.open {
		f.setOpen(true)
	}
}

func (f *fold) setIcon() {
	switch {
	case f.icon != nil:
		f.head.SetIcon(f.icon)
	case f.open:
		f.head.SetIcon(theme.MenuDropDownIcon())
	default:
		f.head.SetIcon(theme.MenuExpandIcon())
	}
}
