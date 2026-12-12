package kit

import (
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
)

// CopyLabel and CopiedLabel are what a copy button says before and after.
const (
	CopyLabel   = "Copy"
	CopiedLabel = "Copied"
)

// CopyButton says it copied where it was clicked (the touch and feedback
// kit): its icon becomes a green tick and its label "Copied" for
// CopiedTime, then both come back. No toast: a toast at the foot of the
// window is a second place to look for the answer to a click made here.
// Use it on the UI goroutine.
type CopyButton struct {
	Button

	// Do runs a function on the UI goroutine, for the moment the label
	// comes back: fyne.Do unless a test replaces it.
	Do func(func())

	label  string
	copied bool
	timer  *time.Timer
}

// NewCopyButton makes a copy button labelled label (CopyLabel when empty)
// that calls copy when pressed.
func NewCopyButton(label string, copy func()) *CopyButton {
	if label == "" {
		label = CopyLabel
	}

	c := &CopyButton{label: label, Do: fyne.Do}
	c.Style = ButtonQuiet
	c.Text = label
	c.Height = 28
	c.chipScale = 1
	c.OnTapped = func() {
		copy()
		c.flash()
	}
	c.ExtendBaseWidget(c)
	c.setIcon()

	return c
}

// Copied says the button is saying "Copied".
func (c *CopyButton) Copied() bool {
	return c.copied
}

func (c *CopyButton) flash() {
	if c.timer != nil {
		c.timer.Stop()
	}

	c.copied = true
	c.Text = CopiedLabel
	c.setIcon()
	c.Refresh()

	c.timer = time.AfterFunc(CopiedTime, func() {
		c.Do(func() {
			c.copied = false
			c.Text = c.label
			c.setIcon()
			c.Refresh()
		})
	})
}

func (c *CopyButton) setIcon() {
	if c.copied {
		c.Icon = LineIcon(IconCheck, theme.Color(theme.ColorNameSuccess), 2.4)

		return
	}

	c.Icon = ThemedIcon(IconCopy, theme.ColorNamePlaceHolder)
}

// CreateRenderer implements fyne.Widget: the button's, with the label in
// the success colour while it says "Copied".
func (c *CopyButton) CreateRenderer() fyne.WidgetRenderer {
	return &copyRenderer{buttonRenderer: c.Button.CreateRenderer().(*buttonRenderer), c: c} //nolint:forcetypeassert // ours
}

type copyRenderer struct {
	*buttonRenderer

	c *CopyButton
}

func (r *copyRenderer) Refresh() {
	r.c.setIcon()
	r.buttonRenderer.Refresh()

	if r.c.copied {
		r.label.Color = theme.Color(theme.ColorNameSuccess)
		r.label.Refresh()
	}
}
