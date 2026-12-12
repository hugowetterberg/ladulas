package kit

import (
	"image/color"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// DefaultToastTimeout is how long a toast stays up.
const DefaultToastTimeout = 8 * time.Second

// Toaster shows short messages at the foot of one window, one at a time,
// each with an Undo button when it has something to undo. Each window
// has its own; psync kept the toast's state on its one window, and here
// it is a value so that nothing is shared between windows.
type Toaster struct {
	win     fyne.Window
	do      func(func())
	timeout time.Duration

	// The toast on screen, what it is drawn with, its message and Undo
	// button, and the timer that takes it down; used on the UI goroutine.
	pop     *widget.PopUp
	content *fyne.Container
	bg      *canvas.Rectangle
	text    *canvas.Text
	msg     string
	undo    *Button
	timer   *time.Timer
}

// ToasterOption configures a Toaster.
type ToasterOption func(t *Toaster)

// WithToastTimeout sets how long a toast stays up, DefaultToastTimeout
// unless set.
func WithToastTimeout(d time.Duration) ToasterOption {
	return func(t *Toaster) {
		t.timeout = d
	}
}

// WithToastDo sets how the toaster runs a function on the UI goroutine,
// fyne.Do unless set. A test that serialises its own interaction with
// the window passes its serialiser.
func WithToastDo(do func(func())) ToasterOption {
	return func(t *Toaster) {
		t.do = do
	}
}

// NewToaster makes the toaster for a window.
func NewToaster(w fyne.Window, opts ...ToasterOption) *Toaster {
	t := Toaster{win: w, do: fyne.Do, timeout: DefaultToastTimeout}

	for _, o := range opts {
		o(&t)
	}

	return &t
}

// Show shows msg, replacing a toast already up, with an Undo button when
// undo is set. It goes by itself after the timeout, or when Undo is
// pressed. Call it from any goroutine.
//
// A toast rises ToastRise pixels as it fades in, over EnterTime, and goes
// the same way (the touch and feedback kit). One is up at a time: a new
// message with the same buttons takes the place of the one up, in place
// and without rising again, so that a burst of them reads as one toast
// changing its mind rather than a stack.
func (t *Toaster) Show(msg string, undo func()) {
	t.do(func() {
		if t.pop != nil && t.undo == nil && undo == nil {
			t.msg = msg
			t.text.Text = msg
			t.content.Refresh()
			t.pop.Resize(t.pop.MinSize())
			t.place(t.pop, 0)
			t.arm(t.pop)

			return
		}

		t.Hide()

		t.msg = msg
		t.bg = canvas.NewRectangle(toastColor())
		t.bg.CornerRadius = 10
		t.text = canvas.NewText(msg, color.White)
		t.text.TextSize = theme.TextSize() + 1

		row := container.NewHBox(container.NewCenter(t.text))

		if undo != nil {
			b := NewButton("Undo", ButtonGhost, func() {
				t.Hide()
				undo()
			})
			b.Height = 28
			row.Add(b)
			t.undo = b
		}

		t.content = container.NewStack(t.bg, Pad(8, 8, 16, 10, row))

		pop := widget.NewPopUp(t.content, t.win.Canvas())
		// The pop-up's own panel and shadow are taken away, so that the
		// toast's panel is the one drawn and can fade; the toast is dark
		// in either appearance, as the design has it.
		_ = container.NewThemeOverride(pop, toastTheme{Theme{Appearance: AppearanceDark}})

		pop.Resize(pop.MinSize())
		t.place(pop, ToastRise)
		pop.Show()

		t.pop = pop
		t.fade(pop, 0, 1)
		t.arm(pop)
	})
}

// place puts the toast at the foot of the window, centred, below where it
// rests by drop.
func (t *Toaster) place(pop *widget.PopUp, drop float32) {
	size, area := pop.MinSize(), t.win.Canvas().Size()
	pop.Move(fyne.NewPos((area.Width-size.Width)/2, area.Height-size.Height-24+drop))
}

// arm starts the timer that takes the toast down, again if it was running.
func (t *Toaster) arm(pop *widget.PopUp) {
	if t.timer != nil {
		t.timer.Stop()
	}

	t.timer = time.AfterFunc(t.timeout, func() {
		t.do(func() {
			if t.pop == pop {
				t.leave()
			}
		})
	})
}

// fade moves the toast between hidden and shown: from and to are its
// opacity, and its drop below rest follows it.
func (t *Toaster) fade(pop *widget.PopUp, from, to float32) *fyne.Animation {
	bg, text := t.bg, t.text
	undo := t.undo

	if undo != nil {
		undo.Hidden = to < 1
	}

	return animate(EnterTime, toastCurve, func(p float32) {
		alpha := from + (to-from)*p

		bg.FillColor = WithAlpha(toastColor(), alpha)
		text.Color = WithAlpha(color.White, alpha)
		bg.Refresh()
		text.Refresh()

		t.place(pop, ToastRise*(1-alpha))

		if p >= 1 {
			if to == 0 {
				pop.Hide()
			} else if undo != nil {
				undo.Show()
			}
		}
	})
}

// toastCurve is the design's cubic-bezier(.2, .9, .3, 1.2): quick out, a
// touch past, settled.
var toastCurve = CubicBezier(0.2, 0.9, 0.3, 1.2)

// leave takes the toast down the way it came. Call it on the UI goroutine.
func (t *Toaster) leave() {
	pop := t.pop
	if pop == nil {
		return
	}

	t.fade(pop, 1, 0)

	if t.timer != nil {
		t.timer.Stop()
	}

	t.pop, t.undo, t.timer, t.msg = nil, nil, nil, ""
}

// Hide takes the toast down at once, if one is up. Call it on the UI
// goroutine.
func (t *Toaster) Hide() {
	if t.timer != nil {
		t.timer.Stop()
	}

	if t.pop != nil {
		t.pop.Hide()
	}

	t.pop, t.undo, t.timer, t.msg = nil, nil, nil, ""
}

// Message is the toast's message, empty while none is up. Call it on the
// UI goroutine.
func (t *Toaster) Message() string {
	return t.msg
}

// UndoButton is the toast's Undo button, nil when it has none or none is
// up. Call it on the UI goroutine.
func (t *Toaster) UndoButton() *widget.Button {
	if t.undo == nil {
		return nil
	}

	return &t.undo.Button
}

// toastColor is the toast's panel, which is the dark appearance's whatever
// the window is in.
func toastColor() color.Color {
	return Theme{Appearance: AppearanceDark}.Color(ColorNameToast, theme.VariantDark)
}

// toastTheme draws the pop-up a toast is in without a panel or a shadow of
// its own.
type toastTheme struct {
	Theme
}

// Color implements fyne.Theme.
func (t toastTheme) Color(n fyne.ThemeColorName, v fyne.ThemeVariant) color.Color {
	switch n {
	case theme.ColorNameOverlayBackground, theme.ColorNameShadow:
		return color.Transparent
	}

	return t.Theme.Color(n, v)
}
