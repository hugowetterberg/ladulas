package desktopui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
)

// gatePage is the gate: the pane while the store has no key in it, or while
// somebody lifts a soft lock (§10). It is deliberately plain — the words
// desktop.GateOf has for the state, one field, one button — because the
// person reading it has just found their agent stopped working and wants to
// know why before anything else.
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

	entry    *widget.Entry
	unlock   *widget.Button
	keychain *widget.Button
	message  *widget.Label
}

func newGatePage(u *UI, gate desktop.Gate, soft bool) *gatePage {
	g := gatePage{shows: gate, soft: soft}

	rows := []fyne.CanvasObject{}

	g.message = widget.NewLabel("")
	g.message.Wrapping = fyne.TextWrapWord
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

		buttons := container.NewHBox(g.unlock)

		// An instance that unlocks at login has a way in that needs
		// nothing typed, and offering it is the whole of what the
		// enrolment bought (decision I).
		if gate.Keychain {
			g.keychain = widget.NewButton("Unlock from the keychain", func() {
				g.submit(u, nil)
			})
			buttons.Add(g.keychain)
		}

		if soft {
			buttons.Add(widget.NewButton("Not now", func() {
				u.navigate(u.route)
			}))
		}

		rows = append(rows, g.entry, buttons, g.message)
	}

	if gate.Warning != "" {
		warning := kit.Wrapped(gate.Warning)
		warning.Importance = widget.DangerImportance
		rows = append(rows, warning)
	}

	page := container.NewVBox(
		kit.Heading(gate.Title),
		kit.Section(gate.Heading, gate.Words, rows...),
	)

	g.obj = container.NewVScroll(kit.Pad(16, 24, kit.PageMargin, kit.PageMargin, page))

	return &g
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
func (g *gatePage) submit(u *UI, passphrase desktop.Passphrase) {
	if g.entry != nil {
		g.entry.SetText("")
	}

	g.busy(true)
	g.message.Hide()

	u.Go(func() {
		_, err := u.host.Unlock(passphrase)
		if err != nil {
			u.do(func() {
				g.busy(false)
				g.fail(sentence(err.Error()))
				u.focus(g.entry)
			})

			return
		}

		u.do(func() {
			// The gate goes when the reading below says the store is
			// open; a soft lock's gate is left as soon as it is lifted.
			u.unlocking = false
		})

		u.pollNow()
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
