package kit

import (
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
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

	// The toast on screen, its message and Undo button, and the timer
	// that hides it; used on the UI goroutine.
	pop   *widget.PopUp
	label *widget.Label
	undo  *widget.Button
	timer *time.Timer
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
func (t *Toaster) Show(msg string, undo func()) {
	t.do(func() {
		t.Hide()

		t.label = widget.NewLabel(msg)
		row := container.NewHBox(t.label)

		if undo != nil {
			b := widget.NewButton("Undo", func() {
				t.Hide()
				undo()
			})
			b.Importance = widget.LowImportance
			row.Add(b)
			t.undo = b
		}

		pop := widget.NewPopUp(Pad(0, 0, 6, 2, row), t.win.Canvas())
		// The toast is dark in either appearance, as the design has it:
		// the override draws the pop-up and what is in it in the dark
		// variant. The container it returns is not needed; wrapping the
		// pop-up is what applies it.
		_ = container.NewThemeOverride(pop, Theme{Appearance: AppearanceDark})

		size, area := pop.MinSize(), t.win.Canvas().Size()
		pop.ShowAtPosition(fyne.NewPos((area.Width-size.Width)/2, area.Height-size.Height-24))

		t.pop = pop
		t.timer = time.AfterFunc(t.timeout, func() {
			t.do(func() {
				if t.pop == pop {
					t.Hide()
				}
			})
		})
	})
}

// Hide takes the toast down, if one is up. Call it on the UI goroutine.
func (t *Toaster) Hide() {
	if t.timer != nil {
		t.timer.Stop()
	}

	if t.pop != nil {
		t.pop.Hide()
	}

	t.pop, t.label, t.undo, t.timer = nil, nil, nil, nil
}

// Message is the toast's message, empty while none is up. Call it on the
// UI goroutine.
func (t *Toaster) Message() string {
	if t.label == nil {
		return ""
	}

	return t.label.Text
}

// UndoButton is the toast's Undo button, nil when it has none or none is
// up. Call it on the UI goroutine.
func (t *Toaster) UndoButton() *widget.Button {
	return t.undo
}
