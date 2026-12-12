package kit

import (
	"fmt"
	"image/color"
	"math"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// LockState is where a Strict lock is.
type LockState int

const (
	// LockOpen is not strict.
	LockOpen LockState = iota
	// LockStrict is strict: the shackle is shut.
	LockStrict
	// LockLifting is strict with a lift asked for and not yet answered:
	// the shackle is half up, and stays there until a person decides.
	LockLifting
)

// The lock's words, unless the owner sets its own.
const (
	LockStrictLabel  = "Strict"
	LockOpenLabel    = "Not strict"
	LockLiftingLabel = "Asked to lift — waiting for a person"
)

// StrictLock is a secret's Strict mark as a lock that closes (the touch and
// feedback kit). Marking strict snaps the shackle shut at once. Clearing it
// does not: lifting a mark is a request a person decides (decision BP), so
// the shackle lifts halfway and the lock says it is waiting, until the
// answer comes back and the owner sets it open or strict again.
//
// It says what it is in words beside the shackle; the shackle is never the
// only sign. Tapping it calls OnTapped and changes nothing by itself: the
// owner knows whether the tap marked or asked. Use it on the UI goroutine.
type StrictLock struct {
	widget.DisableableWidget

	OnTapped func()

	state LockState
	// Labels are the words for each state, LockStrictLabel and the rest
	// when empty.
	Labels map[LockState]string

	// lift is the shackle's height, 0 shut and 1 open.
	lift    float32
	hovered bool
	anim    *fyne.Animation
}

var (
	_ fyne.Tappable     = (*StrictLock)(nil)
	_ desktop.Hoverable = (*StrictLock)(nil)
)

// NewStrictLock makes a lock in a state.
func NewStrictLock(state LockState, tapped func()) *StrictLock {
	l := &StrictLock{state: state, OnTapped: tapped, lift: liftOf(state)}
	l.ExtendBaseWidget(l)

	return l
}

func liftOf(state LockState) float32 {
	switch state {
	case LockStrict:
		return 0
	case LockLifting:
		return 0.5
	case LockOpen:
	}

	return 1
}

// State is where the lock is.
func (l *StrictLock) State() LockState {
	return l.state
}

// SetState moves the shackle to a state.
func (l *StrictLock) SetState(state LockState) {
	if state == l.state {
		return
	}

	l.state = state

	stop(l.anim)

	from, to := l.lift, liftOf(state)
	l.anim = animate(EnterTime, Spring, func(p float32) {
		l.lift = from + (to-from)*p
		l.Refresh()
	})

	l.Refresh()
}

// Label is what the lock says now.
func (l *StrictLock) Label() string {
	if text := l.Labels[l.state]; text != "" {
		return text
	}

	switch l.state {
	case LockStrict:
		return LockStrictLabel
	case LockLifting:
		return LockLiftingLabel
	case LockOpen:
	}

	return LockOpenLabel
}

// Tapped implements fyne.Tappable.
func (l *StrictLock) Tapped(*fyne.PointEvent) {
	if l.Disabled() || l.OnTapped == nil {
		return
	}

	l.OnTapped()
}

// MouseIn implements desktop.Hoverable.
func (l *StrictLock) MouseIn(*desktop.MouseEvent) {
	l.hovered = true
	l.Refresh()
}

// MouseMoved implements desktop.Hoverable.
func (l *StrictLock) MouseMoved(*desktop.MouseEvent) {}

// MouseOut implements desktop.Hoverable.
func (l *StrictLock) MouseOut() {
	l.hovered = false
	l.Refresh()
}

// Cursor implements desktop.Cursorable.
func (l *StrictLock) Cursor() desktop.Cursor {
	return desktop.PointerCursor
}

// lockIcon is the lock with its shackle lifted by lift, in a colour: the
// design's path, the shackle moved right and up and turned about its left
// foot as it opens. The lift is drawn in tenths, so the image cache holds
// eleven of them at most per colour.
func lockIcon(lift float32, c color.Color) fyne.Resource {
	step := int(math.Round(float64(lift) * 10))
	f := float32(step) / 10

	r, g, b, _ := c.RGBA()
	hex := fmt.Sprintf("#%02x%02x%02x", r>>8, g>>8, b>>8)

	svg := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 18">`+
		`<path d="M4.5 8V5.5a3.5 3.5 0 0 1 7 0V8" fill="none" stroke="%s" stroke-width="1.8" `+
		`stroke-linecap="round" transform="translate(%.2f %.2f) rotate(%.2f 4.5 8)"/>`+
		`<rect x="2" y="8" width="12" height="9" rx="2" fill="%s"/></svg>`,
		hex, 4*f, -2*f, 18*f, hex)

	return fyne.NewStaticResource(fmt.Sprintf("kit-lock-%s-%d.svg", hex[1:], step), []byte(svg))
}

// CreateRenderer implements fyne.Widget.
func (l *StrictLock) CreateRenderer() fyne.WidgetRenderer {
	r := &lockRenderer{
		l:     l,
		bg:    canvas.NewRectangle(color.Transparent),
		icon:  canvas.NewImageFromResource(nil),
		label: canvas.NewText("", color.Black),
	}
	r.icon.FillMode = canvas.ImageFillContain
	r.label.TextStyle = fyne.TextStyle{Bold: true}
	r.Refresh()

	return r
}

type lockRenderer struct {
	l *StrictLock

	bg    *canvas.Rectangle
	icon  *canvas.Image
	label *canvas.Text
}

const (
	lockPadX             = 10
	lockIconW, lockIconH = 16, 18
	lockGap              = 8
)

func (r *lockRenderer) MinSize() fyne.Size {
	text := fyne.MeasureText(r.l.Label(), theme.TextSize(), r.label.TextStyle)

	return fyne.NewSize(2*lockPadX+lockIconW+lockGap+text.Width, max(lockIconH, text.Height)+12)
}

func (r *lockRenderer) Layout(size fyne.Size) {
	r.bg.Resize(size)
	r.bg.CornerRadius = 8

	r.icon.Move(fyne.NewPos(lockPadX, (size.Height-lockIconH)/2))
	r.icon.Resize(fyne.NewSize(lockIconW, lockIconH))

	text := r.label.MinSize()
	r.label.Move(fyne.NewPos(lockPadX+lockIconW+lockGap, (size.Height-text.Height)/2))
	r.label.Resize(text)
}

func (r *lockRenderer) Refresh() {
	l := r.l

	bg, fg := theme.Color(ColorNameSidebar), theme.Color(theme.ColorNamePlaceHolder)
	if l.state != LockOpen {
		bg, fg = theme.Color(ColorNameBadge), theme.Color(ColorNameBadgeText)
	}

	if l.hovered && !l.Disabled() {
		bg = Mix(bg, theme.Color(theme.ColorNameForeground), 0.05)
	}

	if l.Disabled() {
		fg = theme.Color(theme.ColorNameDisabled)
	}

	r.bg.FillColor = bg
	r.label.Text = l.Label()
	r.label.Color = fg
	r.label.TextSize = theme.TextSize()
	r.icon.Resource = lockIcon(l.lift, fg)

	r.Layout(l.Size())

	for _, o := range r.Objects() {
		o.Refresh()
	}
}

func (r *lockRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.bg, r.icon, r.label}
}

func (r *lockRenderer) Destroy() {
	stop(r.l.anim)
}
