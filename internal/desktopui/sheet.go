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
// which is also what disarms a press-twice button on it. What it does as a
// whole is in its footer (kit.Footer), as on every page that has one
// (docs/architecture.md §12, "Where a page keeps its buttons").

// The size a sheet asks for. A dialog sizes itself to its content's minimum,
// which for a scrolling sheet is nothing, so the sheet says: the viewer's
// width, a little narrower than the pane, and as tall as what it holds
// (fit.go), at least sheetMinHeight and at most sheetHeight, past which the
// body scrolls under the footer. A picker keeps the whole height, since its
// list scrolls on its own and has no height of its own to fit.
const (
	sheetWidth     = 600
	sheetHeight    = 620
	sheetMinHeight = 200
)

// sheet is one open sheet. It is used on the UI goroutine.
type sheet struct {
	u     *UI
	title string
	dlg   *dialog.CustomDialog

	// body is what scrolls, for the tests to look through.
	body *fyne.Container
	// foot holds the footer pinned under body (kit.Footer), and footer is
	// the one it holds: Close until the sheet sets its own.
	foot    *fyne.Container
	footer  *kit.Footer
	content *fyne.Container
	// picker is a sheet that is answered by choosing a row: its way out
	// is Cancel, as it is beside a primary, since leaving chooses nothing.
	picker bool
	// send is a key sheet's hand-over card, for the same reason.
	send *sendKeyCard
	// rule is a rule sheet's writer, whose Save is in the footer rather
	// than in body.
	rule *ruleSheet
	// primary is the footer's primary button on a sheet that has one, such
	// as a new secret's Save.
	primary *kit.Button

	// bodyMin is the scrolling body, watched for its height.
	bodyMin *fyne.Container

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

	s := &sheet{u: u, title: title, foot: container.NewStack()}

	s.body = container.NewVBox(build(s)...)

	if s.footer == nil {
		s.setFooter()
	}

	s.bodyMin = newWatched(kit.Pad(4, 8, sheetSide, sheetSide+sheetScrollbar, s.body), func() {
		// Seen while the canvas lays out; the sheet is resized after.
		u.Go(func() {
			u.do(s.fit)
		})
	})
	s.content = container.NewBorder(nil, s.foot, nil, nil, container.NewVScroll(s.bodyMin))

	// Without the dialog's own buttons, which it centres under the
	// content: the sheet's are in its footer, where every page keeps
	// them.
	s.dlg = dialog.NewCustomWithoutButtons(title, s.content, u.Window)
	s.dlg.SetOnClosed(s.closing)
	s.fit()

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

// fit makes the sheet as tall as its body and footer, within the sheet's
// limits. Call it on the UI goroutine.
func (s *sheet) fit() {
	if s.closed || s.dlg == nil {
		return
	}

	h := float32(sheetHeight)

	if !s.picker {
		// What the dialog adds around its content: its title and padding.
		chrome := s.dlg.MinSize().Height - s.content.MinSize().Height
		natural := chrome + s.bodyMin.MinSize().Height + s.foot.MinSize().Height
		h = fitHeight(natural, sheetMinHeight, sheetHeight)
	}

	s.dlg.Resize(fyne.NewSize(sheetWidth, h))
}

// The room at a sheet's sides: its body is inset this far, with room for
// the scroll bar on the right, and its footer's buttons line up with it.
const (
	sheetSide      = 4
	sheetScrollbar = 8
)

// setFooter pins the sheet's actions under its body (kit.Footer). The way
// out is always there: Close, or Cancel when the sheet has a primary action
// for it to be the alternative to, with Escape on it either way, since
// Escape is what closes a sheet. It can be called while the sheet is built
// or after it is up, and returns the footer, whose status line is where the
// sheet says how its last press went.
func (s *sheet) setFooter(items ...kit.FooterItem) *kit.Footer {
	leave := "Close"
	if s.picker {
		leave = "Cancel"
	}

	for _, it := range items {
		if it.IsPrimary() {
			leave = "Cancel"
		}
	}

	out := kit.NewButton(leave, kit.ButtonSecondary, s.close)

	all := append([]kit.FooterItem{kit.SecondaryAction(out, "Esc")}, items...)

	s.footer = kit.NewFooter(all...)
	s.footer.SetSides(sheetSide, sheetSide+sheetScrollbar)

	s.foot.Objects = []fyne.CanvasObject{s.footer.Object()}

	// Once the sheet is up, what holds the footer lays out again for it.
	if s.content != nil {
		s.content.Refresh()
		s.fit()
	}

	return s.footer
}

// actions is setFooter with said, a label the sheet made before its footer,
// as the footer's status line. said may be nil.
func (s *sheet) actions(said *widget.Label, items ...kit.FooterItem) *kit.Footer {
	f := s.setFooter(items...)

	if said != nil {
		f.UseStatus(said)
	}

	return f
}

// all is the sheet's body and its footer, for the tests to look through.
func (s *sheet) all() fyne.CanvasObject {
	return container.NewVBox(s.body, s.foot)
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

// reread draws the page on screen again after a sheet changed something it
// shows: the viewer's `state.refresh()`. A live page is built again by the
// event if it lays out what moved, the peer page included when its own
// machine changes; this is the peer page after a rename or a change of key
// access, which has just made it stale whatever the next event compares.
//
// The write's event may have arrived already or may be on its way, so the
// page is drawn now from what the stream has said, and again when the peers
// topic next says anything (decision CE). Call it off the UI goroutine.
func (u *UI) reread() {
	u.do(func() {
		if u.route.Name != desktop.RoutePeer {
			return
		}

		u.redraw[desktop.TopicPeers] = true

		if u.gate == nil && u.ready() {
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

// addButton is a list page's header action: what makes a new entry, filled
// and with a +, at the right of the title bar. Every list page that can add
// to itself has exactly this one, worded "Add …"; a list page keeps no
// footer, since nothing on it is pending.
func addButton(label string, tapped func()) *kit.Button {
	b := kit.NewButton(label, kit.ButtonPrimary, tapped)
	b.IconName = kit.IconPlus

	return b
}

// rowAddButton adds a row to a list inside a card — a variable, an
// endpoint, a profile, a machine — unfilled, with a +, at the foot of the
// list it grows (kit.ButtonPlain, whose words line up with the rows'). It is
// not a page's header action (addButton): the list it adds to is one part
// of the page, not what the page is.
func rowAddButton(label string, tapped func()) *kit.Button {
	b := kit.NewButton(label, kit.ButtonPlain, tapped)
	b.IconName = kit.IconPlus

	return b
}

// rowButton is what acts on a row — Edit and Delete on a rule, Extend and
// Revoke on a grant, Forget on a Vault path — at the size that sits in a
// row of text (kit.Button.Small) without pushing its columns about.
func rowButton(label string, style kit.ButtonStyle, tapped func()) *kit.Button {
	b := kit.NewButton(label, style, tapped)
	b.Small = true

	return b
}

// iconButton is an icon in a title bar or on a row: the cog on a key or a
// machine, the × on a row that can go. It is a quiet tool (kit.ButtonQuiet):
// muted until the pointer is over it.
func iconButton(name string, tapped func()) *kit.Button {
	b := rowButton("", kit.ButtonQuiet, tapped)
	b.IconName = name

	return b
}

// infoButton is the (i).
func infoButton(tapped func()) *kit.Button {
	b := rowButton("", kit.ButtonQuiet, tapped)
	b.Icon = theme.InfoIcon()

	return b
}

// note is a quiet paragraph.
func note(text string) *widget.Label {
	l := kit.Wrapped(text)
	l.Importance = widget.LowImportance

	return l
}

// newSaid is the line that says how the last press went: under a card's
// buttons, or as a footer's status line (kit.Footer.UseStatus). It starts
// hidden.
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

// buttons is a row of buttons at the foot of a card, inset by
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
	copyButton := u.copyButton(func() {
		u.App.Clipboard().SetContent(text)
	})

	return container.NewBorder(nil, nil, nil,
		kit.InsetTrailing(container.NewVBox(copyButton, layout.NewSpacer())),
		fingerprintLine(text))
}

// copyButton is Copy (kit.CopyButton): it says "Copied" where it was
// clicked rather than in a toast, and goes back to Copy on the UI's own
// goroutine, as the toaster does.
func (u *UI) copyButton(copy func()) *kit.CopyButton {
	b := kit.NewCopyButton("", copy)
	b.Do = u.runOnUI

	return b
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
	button  *kit.Button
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
	c.button = kit.NewButton(t.Button, kit.ButtonSecondary, press)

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
	button *kit.Button
	said   *widget.Label

	// check refuses a press before it counts, with the reason, or says
	// nothing to let it through: a passphrase not typed yet is not a first
	// press.
	check func() string
	act   func()
}

func newPressButton(press desktop.PressTwice, act func()) *pressButton {
	p := pressButton{press: press, act: act, said: newSaid()}

	p.button = kit.NewButton(press.Label(), kit.ButtonDanger, p.tapped)

	return &p
}

// obj is the button, for a card. It is drawn as the destructive button it
// is wherever it goes, which in a footer is that footer's to say too.
func (p *pressButton) obj() fyne.CanvasObject {
	return p.button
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
