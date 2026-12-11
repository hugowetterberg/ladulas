package desktopui

import (
	"image/color"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	fynedesktop "fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// gatePage is the gate: what the window shows while the store has no key in
// it, or while somebody lifts a soft lock (§10). It covers the whole window,
// sidebar included, because nothing behind it works until it is gone. It
// is the machine's face and name over one centred form — the words
// desktop.GateOf has for the state, one field, one button — because the
// person reading it has just found their agent stopped working and wants to
// know why before anything else.
//
// While an unlock is under way the form gives way to a spinner, and comes
// back with the reason if the unlock fails; it never sits there cleared and
// looking as if nothing happened.
//
// It is the one page with a text field, and so the one the poll never
// rebuilds while it says the same thing (decision AF). It is used on the UI
// goroutine.
type gatePage struct {
	// shows is what it was built from, and soft whether it was asked for
	// over a store that does not force it.
	shows desktop.Gate
	soft  bool

	obj fyne.CanvasObject

	face *avatar
	name *widget.Label

	// stage holds the form, or the spinner while an unlock is under way,
	// and fade is what it crossfades through between the two.
	stage    *fyne.Container
	fade     *fader
	form     fyne.CanvasObject
	working  fyne.CanvasObject
	activity *widget.Activity

	entry    *widget.Entry
	unlock   *widget.Button
	keychain *widget.Button
	message  *widget.Label
}

// gateWidth is the width of the gate's column: wide enough for the words
// to read as a paragraph, narrow enough to read as one form.
const gateWidth = 380

// gateFace is the size of the machine's face on the gate.
const gateFace = 128

func newGatePage(u *UI, gate desktop.Gate, soft bool) *gatePage {
	g := gatePage{shows: gate, soft: soft}

	g.face = newAvatar(gateFace)

	g.name = widget.NewLabelWithStyle("", fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	g.name.SizeName = theme.SizeNameHeadingText
	g.name.Truncation = fyne.TextTruncateEllipsis

	g.identify(u.snap.Instance)

	words := centred(gate.Words)
	words.Importance = widget.LowImportance

	rows := []fyne.CanvasObject{words}

	g.message = centred("")
	g.message.Importance = widget.DangerImportance
	g.message.Hide()

	if gate.Passphrase {
		g.entry = widget.NewPasswordEntry()
		g.entry.SetPlaceHolder("Store passphrase")
		g.entry.OnSubmitted = func(string) {
			g.submitTyped(u)
		}

		g.unlock = widget.NewButton("Unlock", func() {
			g.submitTyped(u)
		})
		g.unlock.Importance = widget.HighImportance

		rows = append(rows, kit.Pad(8, 0, 0, 0, g.entry), g.unlock)

		// An instance that unlocks at login has a way in that needs
		// nothing typed, and offering it is the whole of what the
		// enrolment bought (decision I).
		if gate.Keychain {
			g.keychain = widget.NewButton("Unlock from the keychain", func() {
				g.submit(u, nil)
			})
			rows = append(rows, g.keychain)
		}

		if soft {
			notNow := widget.NewButton("Not now", func() {
				u.navigate(u.route)
			})
			notNow.Importance = widget.LowImportance
			rows = append(rows, notNow)
		}

		rows = append(rows, g.message)
	}

	if gate.Warning != "" {
		warning := centred(gate.Warning)
		warning.Importance = widget.DangerImportance
		rows = append(rows, warning)
	}

	g.form = container.NewVBox(rows...)

	g.activity = widget.NewActivity()
	g.working = container.NewVBox(
		kit.Pad(16, 8, 0, 0, container.NewCenter(container.NewGridWrap(fyne.NewSize(40, 40), g.activity))),
		centred("Unlocking…"),
	)

	g.stage = container.NewStack(g.form)
	g.fade = newFader(u.Window)

	column := container.New(fixedWidth(gateWidth), container.NewVBox(
		g.face.obj,
		g.name,
		centred(gate.Heading),
		container.NewStack(g.stage, g.fade.rect),
	))

	page := container.NewVBox(layout.NewSpacer(), container.NewCenter(column), layout.NewSpacer())

	g.obj = container.NewStack(
		kit.NewSurface(theme.ColorNameBackground, "", 0),
		container.NewVScroll(kit.Pad(32, 32, kit.PageMargin, kit.PageMargin,
			container.New(fillHeight{}, page))),
	)

	return &g
}

// identify draws the machine the gate is for: its face and its name.
func (g *gatePage) identify(in bridge.InstanceView) {
	name := in.Name
	if name == "" {
		name = desktop.TrayTitle
	}

	g.face.set(in.Fingerprint)

	if g.name.Text != name {
		g.name.SetText(name)
	}
}

// submitTyped sends what is in the field. An empty field is refused here
// rather than sent, because an empty passphrase is how the keychain is
// asked for, and pressing Unlock on nothing is not asking for that.
func (g *gatePage) submitTyped(u *UI) {
	if g.entry.Text == "" {
		g.fail("Type the store's passphrase first.")

		return
	}

	g.submit(u, desktop.PassphraseOf(g.entry.Text))
}

// submit hands a passphrase to the daemon. The field is cleared at once,
// and the bytes are wiped by the host as soon as they have been sent; a Go
// string cannot be wiped, which is no worse than the webview's input was.
// The form gives way to the spinner for as long as the daemon takes, which
// is the half second scrypt costs and more on a slow machine.
func (g *gatePage) submit(u *UI, passphrase desktop.Passphrase) {
	if g.entry != nil {
		g.entry.SetText("")
	}

	g.busy(true)
	g.message.Hide()
	g.show(g.working)

	u.Go(func() {
		_, err := u.host.Unlock(passphrase)
		if err != nil {
			u.do(func() {
				g.busy(false)
				g.fail(sentence(err.Error()))
				g.show(g.form)
				u.focus(g.entry)
			})

			return
		}

		u.do(func() {
			// The gate goes when the reading below says the store is
			// open; a soft lock's gate is left as soon as it is lifted.
			// Until then the spinner stays.
			u.unlocking = false
		})

		u.pollNow()
	})
}

// show crossfades the stage to obj.
func (g *gatePage) show(obj fyne.CanvasObject) {
	if len(g.stage.Objects) == 1 && g.stage.Objects[0] == obj {
		return
	}

	g.fade.through(func() {
		g.stage.Objects = []fyne.CanvasObject{obj}

		if obj == g.working {
			g.activity.Start()
		} else {
			g.activity.Stop()
		}

		g.stage.Refresh()
	})
}

func (g *gatePage) busy(on bool) {
	for _, b := range []*widget.Button{g.unlock, g.keychain} {
		if b == nil {
			continue
		}

		if on {
			b.Disable()
		} else {
			b.Enable()
		}
	}
}

func (g *gatePage) fail(text string) {
	g.message.SetText(text)
	g.message.Show()
}

// showGate puts a gate over the window, fading to it from whatever was
// there. What the pane showed is let go of underneath, so that a page such
// as Add a machine does not go on running behind a sealed store. Call it on
// the UI goroutine.
func (u *UI) showGate(g *gatePage) {
	first := u.gate == nil
	u.gate = g

	swap := func() {
		u.setPane(layout.NewSpacer())
		u.gateLayer.Objects = []fyne.CanvasObject{g.obj}
		u.gateLayer.Show()
		u.gateLayer.Refresh()
		u.focus(g.entry)
	}

	if first {
		u.cover.through(swap)
	} else {
		swap()
	}
}

// hideGate takes the gate down, fading through to the window under it.
// Call it on the UI goroutine.
func (u *UI) hideGate() {
	g := u.gate
	u.gate = nil

	u.cover.through(func() {
		// A gate put up again while this one faded is the one to keep.
		if u.gate != nil {
			return
		}

		g.activity.Stop()
		u.gateLayer.Hide()
		u.gateLayer.Objects = nil
	})
}

// focus puts the cursor in a field, when the field is in a window. Call it
// on the UI goroutine.
func (u *UI) focus(entry *widget.Entry) {
	if entry == nil {
		return
	}

	u.Window.Canvas().Focus(entry)
}

// startUnlock is the tray's Unlock… and the Settings button: the gate over
// a store whose state allows unlocking, and Settings otherwise, where the
// state is explained. Call it on the UI goroutine.
func (u *UI) startUnlock() {
	if !u.read || !desktop.LockActionsOf(lockOf(u.snap.Instance)).Unlock {
		u.show(desktop.Route{Name: desktop.RouteSettings})

		return
	}

	u.showWindow()
	u.unlocking = true
	u.paint(false)
}

// centred is a paragraph set centred.
func centred(text string) *widget.Label {
	l := widget.NewLabelWithStyle(text, fyne.TextAlignCenter, fyne.TextStyle{})
	l.Wrapping = fyne.TextWrapWord

	return l
}

// fader is a sheet of the window's background colour over something, which
// a change fades through: up to opaque, the change made behind it, and down
// again. Use it on the UI goroutine.
type fader struct {
	rect *canvas.Rectangle
	// animated is false under the test driver, where a change is made at
	// once: a test reads the result, not the frames.
	animated bool
	running  *fyne.Animation
	// pending is the change of a fade that has not reached its middle yet.
	pending func()
}

// fadeHalf is each half of a fade: long enough to read as a transition,
// short enough that nobody waits on it.
const fadeHalf = 140 * time.Millisecond

func newFader(w fyne.Window) *fader {
	rect := canvas.NewRectangle(color.Transparent)
	rect.Hide()

	_, animated := w.Canvas().(fynedesktop.Canvas)

	return &fader{rect: rect, animated: animated}
}

// through makes change behind the sheet. A fade already running is cut
// short: its change is made at once and this one fades in its place.
func (f *fader) through(change func()) {
	if !f.animated {
		change()

		return
	}

	if f.running != nil {
		f.running.Stop()
		f.running = nil
	}

	if f.pending != nil {
		earlier := f.pending
		f.pending = nil

		earlier()
	}

	bg := theme.Color(theme.ColorNameBackground)
	r, gr, b, _ := bg.RGBA()

	at := func(alpha float32) color.Color {
		return color.NRGBA{R: uint8(r >> 8), G: uint8(gr >> 8), B: uint8(b >> 8), A: uint8(alpha * 255)}
	}

	f.rect.FillColor = at(0)
	f.rect.Show()

	f.pending = change

	var anim *fyne.Animation

	anim = fyne.NewAnimation(2*fadeHalf, func(p float32) {
		if f.running != anim {
			// Cut short by a later fade, which made this one's change.
			return
		}

		switch {
		case p < 0.5:
			f.rect.FillColor = at(p * 2)
		default:
			if f.pending != nil {
				f.pending = nil

				change()
			}

			f.rect.FillColor = at((1 - p) * 2)
		}

		if p >= 1 {
			f.rect.Hide()
			f.running = nil
		}

		f.rect.Refresh()
	})
	anim.Curve = fyne.AnimationEaseInOut
	f.running = anim

	anim.Start()
}

// fixedWidth lays its one object out at a fixed width, and at the height it
// asks for at that width.
type fixedWidth float32

func (w fixedWidth) MinSize(objects []fyne.CanvasObject) fyne.Size {
	h := float32(0)
	for _, o := range objects {
		h = max(h, o.MinSize().Height)
	}

	return fyne.NewSize(float32(w), h)
}

func (w fixedWidth) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	for _, o := range objects {
		o.Move(fyne.NewPos(0, 0))
		o.Resize(fyne.NewSize(float32(w), size.Height))
	}
}

// fillHeight gives its objects the whole of the height it is given, so that
// spacers in a VBox inside a scroll can centre something vertically.
type fillHeight struct{}

func (fillHeight) MinSize(objects []fyne.CanvasObject) fyne.Size {
	var s fyne.Size
	for _, o := range objects {
		s = s.Max(o.MinSize())
	}

	return s
}

func (fillHeight) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	for _, o := range objects {
		o.Move(fyne.NewPos(0, 0))
		o.Resize(size)
	}
}
