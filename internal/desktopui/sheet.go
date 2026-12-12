package desktopui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
)

// Sheets (decision AF): what an icon in a page's title bar opens, and where
// every form in the window lives.
//
// A sheet is a modal dialog over the main window, outside the pane. That is
// the whole of why it exists: the poll repaints a live page whenever what it
// draws changes, and a text field drawn into the page would be emptied under
// somebody halfway through typing into it. A sheet holds its own fields,
// nothing the poll does reaches it, and it is thrown away when it closes —
// which is also what disarms a press-twice button on it.

// The size a sheet asks for. A dialog sizes itself to its content's minimum,
// which for a scrolling sheet is nothing; this is the viewer's sheet, a
// little narrower than the pane.
const (
	sheetWidth  = 600
	sheetHeight = 620
)

// sheet is one open sheet. It is used on the UI goroutine.
type sheet struct {
	u     *UI
	title string
	dlg   *dialog.CustomDialog

	// body is what is in it, for the tests to look through.
	body *fyne.Container
	// send is a key sheet's hand-over card, for the same reason.
	send *sendKeyCard
	// rule is a rule sheet's writer, whose Save is in the dialog's own
	// button row rather than in body.
	rule *ruleSheet
	// primary is the footer's primary button on a sheet that sets its own
	// footer, such as a new secret's Save: in the dialog's button row
	// rather than in body.
	primary *widget.Button

	closed  bool
	onClose []func()
}

// openSheet puts a sheet up over the window, closing any other first: there
// is one at a time, as there is in the viewer. build is handed the sheet
// before it is shown, so that what is in it can close it.
func (u *UI) openSheet(title string, build func(s *sheet) []fyne.CanvasObject) *sheet {
	if u.sheet != nil {
		u.sheet.close()
	}

	s := &sheet{u: u, title: title}

	s.body = container.NewVBox(build(s)...)

	content := container.NewVScroll(kit.Pad(4, 8, 4, 12, s.body))

	s.dlg = dialog.NewCustom(title, "Close", content, u.Window)
	s.dlg.SetOnClosed(s.closing)
	s.dlg.Resize(fyne.NewSize(sheetWidth, sheetHeight))

	u.sheet = s

	// Escape closes it, as it closed the viewer's. A focused field takes
	// the key first, so this answers only with the focus elsewhere — which
	// is where it is between pressing one button and the next.
	u.Window.Canvas().SetOnTypedKey(func(ev *fyne.KeyEvent) {
		if ev.Name == fyne.KeyEscape {
			s.close()
		}
	})

	s.dlg.Show()

	return s
}

// close takes the sheet down. Closing twice is closing once.
func (s *sheet) close() {
	if s.closed {
		return
	}

	s.dlg.Hide()
}

// closing is the dialog going, however it went: Close, Escape, an action
// that finished, another sheet opening.
func (s *sheet) closing() {
	if s.closed {
		return
	}

	s.closed = true

	for _, fn := range s.onClose {
		fn()
	}

	if s.u.sheet == s {
		s.u.sheet = nil
		s.u.Window.Canvas().SetOnTypedKey(nil)
	}
}

// whenClosed runs fn when the sheet goes: clearing a passphrase field.
func (s *sheet) whenClosed(fn func()) {
	s.onClose = append(s.onClose, fn)
}

// reread reads the instance again after something changed it, and draws the
// page on screen again whatever its stamp says: the viewer's
// `state.refresh()`. A live page would have been repainted by the reading if
// it drew what moved; this is for the peer page, which the poll never
// repaints, and which a rename or a change of key access has just made
// stale. Call it off the UI goroutine.
func (u *UI) reread() {
	u.pollNow()

	u.do(func() {
		if u.route.Name == desktop.RoutePeer && u.gate == nil && u.read {
			u.paint(true)
		}
	})
}

// titleBar is a page's heading with the icons that open its sheets at the
// right (decision AF).
func titleBar(title string, actions ...fyne.CanvasObject) fyne.CanvasObject {
	heading := kit.Heading(title)

	if len(actions) == 0 {
		return heading
	}

	return container.NewBorder(nil, nil, nil,
		container.NewCenter(container.NewHBox(actions...)), heading)
}

// iconButton is an icon in a title bar or on a row: the + that makes a key,
// the cog on a key or a machine, the (i) on a parked key.
func iconButton(name string, tapped func()) *widget.Button {
	b := widget.NewButtonWithIcon("", kit.ThemedIcon(name, theme.ColorNameForeground), tapped)
	b.Importance = widget.LowImportance

	return b
}

// infoButton is the (i).
func infoButton(tapped func()) *widget.Button {
	b := widget.NewButtonWithIcon("", theme.InfoIcon(), tapped)
	b.Importance = widget.LowImportance

	return b
}

// note is a quiet paragraph.
func note(text string) *widget.Label {
	l := kit.Wrapped(text)
	l.Importance = widget.LowImportance

	return l
}

// newSaid is the line under a sheet's buttons that says how the last press
// went. It starts hidden.
func newSaid() *widget.Label {
	l := kit.Wrapped("")
	l.Hide()

	return l
}

// setSaid says something on it, or hides it for nothing.
func setSaid(l *widget.Label, text string) {
	l.SetText(text)
	kit.ShowIf(l, text != "")
}

// field is a labelled entry. The label is a real one rather than a
// placeholder: a placeholder is gone the moment somebody types, which is the
// moment they want to check what the box was for. The box is inset by
// kit.TextInset on both sides, so that its edge lines up with the text of
// its label and of the card or sheet round it.
func field(label string, entry fyne.CanvasObject) fyne.CanvasObject {
	return container.New(kit.TightVBox{}, caption(label), kit.InsetSides(entry))
}

// caption is a field's label.
func caption(text string) *widget.Label {
	l := kit.Muted(text)
	l.SizeName = theme.SizeNameCaptionText

	return l
}

// textField is a field for a line of text.
func textField(label, placeholder, text string) (*widget.Entry, fyne.CanvasObject) {
	entry := widget.NewEntry()
	entry.SetPlaceHolder(placeholder)
	entry.SetText(text)

	return entry, field(label, entry)
}

// buttons is a row of buttons at the foot of a card or in a sheet, inset by
// kit.TextInset to line up with the text above it — unless its first button
// is an unfilled one, which keeps that inset inside itself. A row of buttons
// directly on a page, beside the cards rather than in one, is a plain
// container.NewHBox, lined up with the cards' edges.
func buttons(objs ...fyne.CanvasObject) fyne.CanvasObject {
	row := container.NewHBox(objs...)

	if len(objs) == 0 || kit.KeepsTextInset(objs[0]) {
		return row
	}

	return kit.Pad(0, 0, kit.TextInset(), 0, row)
}

// pills are a row's pills.
func pills(words []string) []fyne.CanvasObject {
	objs := make([]fyne.CanvasObject, 0, len(words))

	for _, word := range words {
		objs = append(objs, kit.NewPill(word))
	}

	return objs
}

// heading is a section heading inside a sheet.
func heading(text string) fyne.CanvasObject {
	return kit.Pad(8, 0, 0, 0, kit.Subheading(text))
}

// panel is a framed group of rows inside a sheet.
func panel(rows ...fyne.CanvasObject) fyne.CanvasObject {
	return kit.Card(nil, rows...)
}

// fingerprintLine is a fingerprint as a selectable monospaced line that
// breaks anywhere, since it has no words to break at.
func fingerprintLine(text string) *widget.Label {
	return selectableText(text, true)
}

// copyable is machine text with a Copy button beside it: a public key on its
// way into an authorized_keys file. The text is selectable either way, which
// is what the button is a shortcut for.
func (u *UI) copyable(text string) fyne.CanvasObject {
	var copyButton *widget.Button

	copyButton = widget.NewButtonWithIcon("Copy",
		kit.ThemedIcon(kit.IconCopy, theme.ColorNameForeground), func() {
			u.App.Clipboard().SetContent(text)
			copyButton.SetText("Copied")
		})

	return container.NewBorder(nil, nil, nil,
		kit.InsetTrailing(container.NewVBox(copyButton, layout.NewSpacer())),
		fingerprintLine(text))
}

// toggleCard is a switch on a sheet or a page (desktop.Toggle): what it is
// now, what that means, and a button that changes it. It redraws from the
// daemon's answer rather than waiting for the poll, which cannot reach into
// a sheet. Use it on the UI goroutine.
type toggleCard struct {
	obj     fyne.CanvasObject
	title   *widget.Label
	note    *widget.Label
	more    *widget.Label
	warning *widget.Label
	button  *widget.Button
	said    *widget.Label
}

func newToggleCard(t desktop.Toggle, press func()) *toggleCard {
	c := toggleCard{
		title:   kit.Bold(t.Title),
		note:    note(t.Note),
		more:    note(t.More),
		warning: kit.Wrapped(""),
		said:    newSaid(),
	}

	c.title.Wrapping = fyne.TextWrapWord
	c.warning.Importance = widget.DangerImportance
	c.button = widget.NewButton(t.Button, press)

	c.set(t)

	c.obj = panel(container.NewVBox(c.title, c.note, c.more, c.warning, buttons(c.button), c.said))

	return &c
}

// set draws a new state and gives the button back.
func (c *toggleCard) set(t desktop.Toggle) {
	c.title.SetText(t.Title)
	c.note.SetText(t.Note)
	c.more.SetText(t.More)
	kit.ShowIf(c.more, t.More != "")
	c.warning.SetText(t.Warning)
	kit.ShowIf(c.warning, t.Warning != "")
	c.button.SetText(t.Button)
	c.button.Enable()
	setSaid(c.said, "")
}

// busy turns the button off while its call is on its way.
func (c *toggleCard) busy() {
	c.button.Disable()
	setSaid(c.said, "")
}

// fail says why the call did not take, and gives the button back.
func (c *toggleCard) fail(err error) {
	c.button.Enable()
	setSaid(c.said, sentence(err.Error()))
}

// pressButton lays out desktop.PressTwice: a button that turns into the
// sentence it would carry out on the first press and acts on the second, with
// what the second press does said under it. Use it on the UI goroutine.
type pressButton struct {
	press  desktop.PressTwice
	button *widget.Button
	said   *widget.Label

	// check refuses a press before it counts, with the reason, or says
	// nothing to let it through: a passphrase not typed yet is not a first
	// press.
	check func() string
	act   func()
}

func newPressButton(press desktop.PressTwice, act func()) *pressButton {
	p := pressButton{press: press, act: act, said: newSaid()}

	p.button = widget.NewButton(press.Label(), p.tapped)
	p.button.Importance = widget.DangerImportance

	return &p
}

func (p *pressButton) tapped() {
	if p.check != nil {
		if refusal := p.check(); refusal != "" {
			setSaid(p.said, refusal)

			return
		}
	}

	acts := p.press.Press()

	p.button.SetText(p.press.Label())
	setSaid(p.said, p.press.Said())

	if !acts {
		return
	}

	p.button.Disable()
	p.act()
}

// disarm is leaving: the next press is a first press again.
func (p *pressButton) disarm() {
	p.press.Disarm()
	p.button.SetText(p.press.Label())
	setSaid(p.said, "")
}

// fail is the call the second press made not taking: the button goes back to
// idle, so that trying again is asked twice again, and says why.
func (p *pressButton) fail(err error) {
	p.press.Disarm()
	p.button.SetText(p.press.Label())
	p.button.Enable()
	setSaid(p.said, sentence(err.Error()))
}
