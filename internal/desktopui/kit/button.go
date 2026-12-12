package kit

import (
	"image/color"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// ButtonStyle is what a Button is for, and so how it looks.
type ButtonStyle int

const (
	// ButtonSecondary is an ordinary action: a grey fill.
	ButtonSecondary ButtonStyle = iota
	// ButtonPrimary is the one thing a screen is for: the accent fill.
	ButtonPrimary
	// ButtonDanger refuses or removes: white, outlined and lettered red.
	// It is never filled red, so that it is never mistaken for the
	// primary action by its weight.
	ButtonDanger
	// ButtonGhost is a link that is a button: accent letters, no fill.
	ButtonGhost
	// ButtonQuiet is a small tool beside something, such as Copy: muted
	// letters, no fill until the pointer is over it.
	ButtonQuiet
	// ButtonOption is one of a row of choices: outlined, a label and a
	// smaller line under it.
	ButtonOption
	// ButtonPlain is words that are a button where they stand — a fold's
	// head, a way back: foreground letters, no fill until the pointer is
	// over it. It is ButtonQuiet in the text's own colour.
	ButtonPlain
)

// unfilled says a style draws no fill at rest, and so keeps its label
// TextInset from its edge, the way a label does: on a card's edge its words
// line up with the text above and below without help.
func (s ButtonStyle) unfilled() bool {
	return s == ButtonQuiet || s == ButtonPlain
}

// ControlHeight is a button's height unless it says otherwise, and
// SmallHeight a Small one's.
const (
	ControlHeight = 36
	SmallHeight   = 32
)

// Button is a button that answers back (the touch and feedback kit): it
// sinks a pixel with the Pressed colour when pressed and springs back when
// released, it can carry the key that presses it in a chip, and it can arm
// — start pale and fill from the left, for the answer Enter gives only once
// the fill is complete (decision BT).
//
// It is a widget.Button with its own renderer, so OnTapped, SetText,
// Disable and the rest are Fyne's, and a test taps it as one. Of the
// look-setting fields it keeps Icon, IconPlacement and Alignment (a leading
// button lays its icon and label out from its left edge, as a row of
// choices does); Importance is replaced by Style. Fyne's own
// renderer is not used: its tap is a flash of colour across the button,
// which reads as something happening to the button rather than the button
// doing something, and it cannot move. Fyne has no transforms, so the sink
// is the renderer laying its objects out a pixel lower.
//
// Use it on the UI goroutine.
type Button struct {
	widget.Button

	// Style is what the button is for.
	Style ButtonStyle
	// Key is the key that presses it, drawn in a chip at its end: "Esc",
	// "↵". Empty for none.
	Key string
	// IconName is one of the kit's line icons (IconPlus and the rest),
	// drawn in the label's colour — white on a primary, grey when
	// disabled — and again whenever the theme changes. It is used in place
	// of Icon, which is drawn as it is given.
	IconName string
	// Detail is a smaller line under the label, for ButtonOption and a
	// primary button standing in for one.
	Detail string
	// Height is the button's height, ControlHeight when zero (SmallHeight
	// for a Small or an unfilled one). A button with a Detail is as tall as
	// its two lines need.
	Height float32
	// Small is a row's action — Edit and Delete on a rule, Extend and
	// Revoke on a grant — sized to sit in a row of text without pushing
	// its columns about: the body's letters, less room either side, and
	// SmallHeight tall. It presses as any other.
	Small bool
	// Selected draws an option as the one chosen.
	Selected bool

	hovered bool
	pressed bool
	focused bool

	// sink is how far down the button is drawn, in SinkDepth; shift is a
	// nudge's sideways offset; chipScale is the key chip's pop.
	sink      float32
	shift     float32
	chipScale float32

	pressAnim *fyne.Animation
	nudgeAnim *fyne.Animation
	chipAnim  *fyne.Animation

	// arm is the fill's progress from 0 to 1, nil when the button does not
	// arm; armed is the moment it reached 1, said to onArmed once.
	arm      func() float32
	onArmed  func()
	armAnim  *fyne.Animation
	wasArmed bool
}

var (
	_ fyne.Tappable     = (*Button)(nil)
	_ desktop.Mouseable = (*Button)(nil)
	_ desktop.Hoverable = (*Button)(nil)
)

// NewButton makes a button of a style.
func NewButton(label string, style ButtonStyle, tapped func()) *Button {
	b := &Button{Style: style}
	b.Text = label
	b.OnTapped = tapped
	b.chipScale = 1
	b.ExtendBaseWidget(b)

	return b
}

// Base is the widget.Button inside, for code that finds buttons by
// walking a window — a test's — and knows Fyne's button and nothing more.
// A type that embeds a Button has it too.
func (b *Button) Base() *widget.Button {
	return &b.Button
}

// keepsInset is KeepsTextInset's question, asked of anything that embeds a
// Button.
func (b *Button) keepsInset() bool {
	return b.Style.unfilled()
}

// MouseIn implements desktop.Hoverable.
func (b *Button) MouseIn(ev *desktop.MouseEvent) {
	b.hovered = true
	b.Button.MouseIn(ev)
}

// MouseOut implements desktop.Hoverable. A button left while it was held
// comes back up: the press is not going to be a tap.
func (b *Button) MouseOut() {
	b.hovered = false

	if b.pressed {
		b.release()
	}

	b.Button.MouseOut()
}

// MouseDown implements desktop.Mouseable: the button goes down.
func (b *Button) MouseDown(*desktop.MouseEvent) {
	if b.Disabled() {
		return
	}

	b.pressed = true
	b.moveSink(1, PressTime, EaseOut)
}

// MouseUp implements desktop.Mouseable: the button springs back up.
func (b *Button) MouseUp(*desktop.MouseEvent) {
	b.release()
}

// FocusGained implements fyne.Focusable.
func (b *Button) FocusGained() {
	b.focused = true
	b.Button.FocusGained()
}

// FocusLost implements fyne.Focusable.
func (b *Button) FocusLost() {
	b.focused = false
	b.Button.FocusLost()
}

func (b *Button) release() {
	b.pressed = false
	b.moveSink(0, ReleaseTime, Spring)
}

// moveSink moves the button to a depth, as a press or a release.
func (b *Button) moveSink(to float32, d time.Duration, curve fyne.AnimationCurve) {
	stop(b.pressAnim)

	if Reduced() {
		// The colour says it was pressed; nothing moves.
		b.sink = 0
		b.Refresh()

		return
	}

	from := b.sink
	b.pressAnim = animate(d, curve, func(p float32) {
		b.sink = from + (to-from)*p
		b.Refresh()
	})
}

// Nudge shakes the button, a few pixels each way: the answer to a key that
// came before the button could take it. With motion reduced it does nothing
// and the line beside it is what says so.
func (b *Button) Nudge() {
	stop(b.nudgeAnim)

	if Reduced() {
		return
	}

	b.nudgeAnim = animate(NudgeTime, nil, func(p float32) {
		b.shift = nudgeOffset(p)
		b.Refresh()
	})
}

// SetArm makes the button arm: it is drawn pale with a fill coming in from
// the left as progress goes from 0 to 1, and in full once it reaches 1, when
// onArmed is called. progress is read every frame, so whatever owns the
// clock decides where the fill is; nil stops arming and draws the button
// whole.
func (b *Button) SetArm(progress func() float32, onArmed func()) {
	b.arm, b.onArmed = progress, onArmed
	b.wasArmed = progress == nil || progress() >= 1

	b.Refresh()
}

// Arm draws the fill for the next d, the time the sweep has left to go: at
// the start, and again whenever the arming starts over.
func (b *Button) Arm(d time.Duration) {
	if b.armAnim != nil {
		b.armAnim.Stop()
	}

	if b.arm == nil {
		return
	}

	// A sweep starting over is unarmed again, and arming says so anew
	// when it fills.
	if b.arm() < 1 {
		b.wasArmed = false
	}

	// The animation is the clock here, so it runs with motion reduced
	// too: there it changes the colour once, at the end, instead of
	// sweeping.
	b.armAnim = fyne.NewAnimation(d, func(float32) {
		b.armTick()
	})
	b.armAnim.Start()
}

// ArmProgress is how far the fill has got, 1 when the button does not arm.
func (b *Button) ArmProgress() float32 {
	if b.arm == nil {
		return 1
	}

	return min(max(b.arm(), 0), 1)
}

func (b *Button) armTick() {
	armed := b.ArmProgress() >= 1

	if armed && !b.wasArmed {
		b.wasArmed = true

		// The key chip pops as the button arms: the moment the key works.
		stop(b.chipAnim)

		b.chipAnim = animate(240*time.Millisecond, nil, func(p float32) {
			switch {
			case p < 0.6:
				b.chipScale = 0.8 + 0.35*Spring(p/0.6)
			default:
				b.chipScale = 1.15 - 0.15*EaseOut((p-0.6)/0.4)
			}

			if p >= 1 {
				b.chipScale = 1
			}

			b.Refresh()
		})

		if b.onArmed != nil {
			b.onArmed()
		}
	}

	b.Refresh()
}

// CreateRenderer implements fyne.Widget.
func (b *Button) CreateRenderer() fyne.WidgetRenderer {
	r := &buttonRenderer{
		b:      b,
		ring:   canvas.NewRectangle(color.Transparent),
		bg:     canvas.NewRectangle(color.Transparent),
		fill:   canvas.NewRectangle(color.Transparent),
		veil:   canvas.NewRectangle(color.Transparent),
		icon:   canvas.NewImageFromResource(nil),
		label:  canvas.NewText("", color.Black),
		detail: canvas.NewText("", color.Black),
		chip:   canvas.NewRectangle(color.Transparent),
		key:    canvas.NewText("", color.Black),
	}

	r.icon.FillMode = canvas.ImageFillContain
	r.label.TextStyle = fyne.TextStyle{Bold: true}
	r.key.TextStyle = fyne.TextStyle{Bold: true}
	r.key.Alignment = fyne.TextAlignCenter

	r.Refresh()

	return r
}

type buttonRenderer struct {
	b *Button

	ring, bg, fill, veil *canvas.Rectangle
	icon                 *canvas.Image
	label, detail        *canvas.Text
	chip                 *canvas.Rectangle
	key                  *canvas.Text
}

// The insides of a button.
const (
	buttonPadLeft  = 16
	buttonPadRight = 16
	buttonPadChip  = 14
	buttonGap      = 10
	buttonIcon     = 16
	chipHeight     = 20
	chipPad        = 5
	optionPadX     = 12
	optionPadY     = 10
	iconGap        = 8
	smallPad       = 8
)

// pads is the room either side of the content: TextInset on an unfilled
// button, and less on the right where a key chip ends it.
func (r *buttonRenderer) pads() (left, right float32) {
	left, right = buttonPadLeft, buttonPadRight

	switch {
	case r.b.Style.unfilled():
		left, right = TextInset(), TextInset()
	case r.b.Small:
		left, right = smallPad, smallPad
	}

	if r.chipWidth() > 0 {
		right = min(right, buttonPadChip)
	}

	return left, right
}

func (r *buttonRenderer) hasIcon() bool {
	return r.b.Icon != nil || r.b.IconName != ""
}

// contentWidth is the icon, the label and the chip side by side, with the
// gaps between those that are there.
func (r *buttonRenderer) contentWidth(label float32) float32 {
	var w float32

	parts := 0

	if r.hasIcon() {
		w += buttonIcon
		parts++
	}

	if r.b.Text != "" {
		if parts > 0 {
			w += iconGap
		}

		w += label
		parts++
	}

	if chip := r.chipWidth(); chip > 0 {
		if parts > 0 {
			w += buttonGap
		}

		w += chip
	}

	return w
}

func (r *buttonRenderer) textSize() float32 {
	if r.b.Small || r.b.Style == ButtonOption || r.b.Style.unfilled() {
		return theme.TextSize()
	}

	return theme.TextSize() + 1
}

func (r *buttonRenderer) chipWidth() float32 {
	if r.b.Key == "" {
		return 0
	}

	w := fyne.MeasureText(r.b.Key, theme.CaptionTextSize(), r.key.TextStyle).Width + 2*chipPad

	return max(w, chipHeight)
}

func (r *buttonRenderer) hasDetail() bool {
	return r.b.Detail != ""
}

func (r *buttonRenderer) MinSize() fyne.Size {
	label := fyne.MeasureText(r.b.Text, r.textSize(), r.label.TextStyle)

	if r.hasDetail() {
		detail := fyne.MeasureText(r.b.Detail, theme.CaptionTextSize()+1, fyne.TextStyle{})

		return fyne.NewSize(max(label.Width, detail.Width)+2*optionPadX,
			label.Height+2+detail.Height+2*optionPadY)
	}

	h := r.b.Height

	switch {
	case h > 0:
	case r.b.Small, r.b.Style.unfilled():
		h = SmallHeight
	default:
		h = ControlHeight
	}

	// An icon alone is a square.
	if r.b.Text == "" && r.b.Key == "" && r.hasIcon() {
		return fyne.NewSize(h, h)
	}

	left, right := r.pads()
	w := left + r.contentWidth(label.Width) + right

	return fyne.NewSize(w, h)
}

func (r *buttonRenderer) Layout(size fyne.Size) {
	b := r.b
	off := fyne.NewPos(b.shift, b.sink*SinkDepth)
	radius := theme.Size(theme.SizeNameButtonRadius)

	r.bg.Move(off)
	r.bg.Resize(size)
	r.veil.Move(off)
	r.veil.Resize(size)

	// The ring sits two pixels outside the button, as a focus outline
	// does in the design, and moves with it.
	r.ring.Move(off.SubtractXY(3, 3))
	r.ring.Resize(size.AddWidthHeight(6, 6))
	r.ring.CornerRadius = radius + 3

	// The fill is rounded on the left, and on the right too once it gets
	// there.
	p := b.ArmProgress()
	if Reduced() && p < 1 {
		p = 0
	}

	r.fill.Move(off)
	r.fill.Resize(fyne.NewSize(size.Width*p, size.Height))
	r.fill.TopLeftCornerRadius, r.fill.BottomLeftCornerRadius = radius, radius
	r.fill.TopRightCornerRadius, r.fill.BottomRightCornerRadius = 0, 0

	if p >= 1 {
		r.fill.TopRightCornerRadius, r.fill.BottomRightCornerRadius = radius, radius
	}

	if r.hasDetail() {
		lh := r.label.MinSize().Height
		dh := r.detail.MinSize().Height
		top := (size.Height - lh - 2 - dh) / 2

		r.label.Move(off.AddXY(optionPadX, top))
		r.label.Resize(fyne.NewSize(size.Width-2*optionPadX, lh))
		r.detail.Move(off.AddXY(optionPadX, top+lh+2))
		r.detail.Resize(fyne.NewSize(size.Width-2*optionPadX, dh))

		return
	}

	chip := r.chipWidth()
	left, right := r.pads()
	label := r.label.MinSize()
	content := r.contentWidth(label.Width)

	var x float32

	switch {
	case b.Text == "" && b.Key == "":
		// An icon alone is centred, whatever the alignment.
		x = (size.Width - content) / 2
	case b.Alignment == widget.ButtonAlignLeading:
		x = left
	case b.Alignment == widget.ButtonAlignTrailing:
		x = max(left, size.Width-right-content)
	default:
		// Centred when the button is wider than it needs to be, as a
		// button in a grid is.
		x = max(left, (size.Width-content-(left-right))/2)
	}

	trailing := b.IconPlacement == widget.ButtonIconTrailingText && b.Text != ""
	placeIcon := func() {
		r.icon.Move(off.AddXY(x, (size.Height-buttonIcon)/2))
		r.icon.Resize(fyne.NewSquareSize(buttonIcon))
		x += buttonIcon + iconGap
	}

	if r.hasIcon() && !trailing {
		placeIcon()
	}

	r.label.Move(off.AddXY(x, (size.Height-label.Height)/2))
	r.label.Resize(label)
	x += label.Width

	if r.hasIcon() && trailing {
		x += iconGap
		placeIcon()
		x -= iconGap
	}

	x += buttonGap

	if chip > 0 {
		s := r.b.chipScale
		if s == 0 {
			// A Button made without NewButton, as one embedding it is.
			s = 1
		}

		cw, ch := chip*s, chipHeight*s
		cx := x + (chip-cw)/2
		cy := (size.Height - ch) / 2

		r.chip.Move(off.AddXY(cx, cy))
		r.chip.Resize(fyne.NewSize(cw, ch))
		r.chip.CornerRadius = 5 * s

		r.key.TextSize = theme.CaptionTextSize() * s
		kh := r.key.MinSize().Height
		r.key.Move(off.AddXY(cx, cy+(ch-kh)/2))
		r.key.Resize(fyne.NewSize(cw, kh))
	}
}

// buttonLook is what a button is drawn in.
type buttonLook struct {
	bg, border, fill, text, detail, chip, key color.Color
}

func (r *buttonRenderer) look() buttonLook {
	b := r.b
	th := b.Theme()
	v := fyne.CurrentApp().Settings().ThemeVariant()
	c := func(n fyne.ThemeColorName) color.Color {
		return th.Color(n, v)
	}

	background := c(theme.ColorNameBackground)
	accent := c(theme.ColorNamePrimary)
	fg := c(theme.ColorNameForeground)
	muted := c(theme.ColorNamePlaceHolder)
	white := color.NRGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}
	danger := Mix(c(theme.ColorNameError), fg, 0.2)

	l := buttonLook{bg: color.Transparent, border: color.Transparent, fill: color.Transparent, text: fg, detail: muted}

	switch b.Style {
	case ButtonPrimary:
		l.bg, l.text = accent, white
		l.detail = WithAlpha(white, 0.8)
		l.chip, l.key = white, accent

		if b.arm != nil && b.ArmProgress() < 1 {
			// Pale until armed, with the accent coming in over it.
			l.bg, l.fill = Mix(accent, background, 0.5), accent
			l.chip, l.key = WithAlpha(white, 0.22), WithAlpha(white, 0.7)
		}

		if b.Disabled() {
			l.bg = Mix(accent, background, 0.72)
			l.fill = color.Transparent
			l.text = WithAlpha(white, 0.7)
		}
	case ButtonDanger:
		// The page's background, the label in the danger colour and a
		// border tinted with it, rather than a slab of red that outshouts
		// the primary beside it.
		l.bg, l.text = background, danger
		l.border = Mix(c(theme.ColorNameError), background, 0.65)
		l.chip, l.key = Mix(c(theme.ColorNameError), background, 0.9), danger

		if b.pressed {
			l.bg = Mix(c(theme.ColorNameError), background, 0.9)
		}
	case ButtonGhost:
		l.text = accent

		if b.pressed || b.hovered {
			l.bg = c(ColorNameTint)
		}
	case ButtonQuiet, ButtonPlain:
		if b.Style == ButtonQuiet {
			l.text = muted
		}

		if b.hovered || b.pressed {
			l.bg, l.text = c(ColorNameSidebar), fg
		}
	case ButtonOption:
		l.bg, l.border = background, c(ColorNameBorder)

		if b.Selected {
			l.bg, l.border = c(ColorNameTint), accent
		}

		if b.pressed {
			l.bg = c(ColorNameTint)
		}
	case ButtonSecondary:
		l.bg = c(theme.ColorNameButton)
		l.chip, l.key = background, muted
	}

	if b.Disabled() && b.Style != ButtonPrimary {
		l.text, l.detail = c(theme.ColorNameDisabled), c(theme.ColorNameDisabled)

		if b.Style == ButtonDanger {
			l.border = c(ColorNameBorder)
		}
	}

	return l
}

func (r *buttonRenderer) Refresh() {
	b := r.b
	l := r.look()
	radius := theme.Size(theme.SizeNameButtonRadius)

	r.bg.FillColor = l.bg
	r.bg.StrokeColor = l.border
	r.bg.StrokeWidth = 0
	r.bg.CornerRadius = radius

	if l.border != color.Transparent {
		r.bg.StrokeWidth = 1
	}

	r.fill.FillColor = l.fill

	// The veil is the hover and the press, over whatever the fill is: a
	// little lighter under the pointer, the theme's Pressed colour held
	// down. A quiet or ghost button and an option change their own colours
	// instead, having no fill to lay it over.
	r.veil.FillColor = color.Transparent
	r.veil.CornerRadius = radius

	switch b.Style {
	case ButtonPrimary, ButtonSecondary, ButtonDanger:
		switch {
		case b.Disabled():
		case b.pressed:
			r.veil.FillColor = theme.Color(theme.ColorNamePressed)
		case b.hovered:
			r.veil.FillColor = theme.Color(theme.ColorNameHover)
		}
	case ButtonOption:
		if b.hovered && !b.pressed && !b.Selected && !b.Disabled() {
			r.veil.FillColor = theme.Color(theme.ColorNameHover)
		}
	case ButtonGhost, ButtonQuiet, ButtonPlain:
	}

	// A focus outline, except on a button that arms: its fill and its key
	// chip already say Enter is aimed at it.
	r.ring.FillColor = color.Transparent
	r.ring.StrokeColor = color.Transparent
	r.ring.StrokeWidth = 0

	if b.focused && b.arm == nil && !b.Disabled() {
		r.ring.StrokeColor = theme.Color(theme.ColorNamePrimary)
		r.ring.StrokeWidth = 2
	}

	r.label.Text = b.Text
	r.label.Color = l.text
	r.label.TextSize = r.textSize()

	r.detail.Text = b.Detail
	r.detail.Color = l.detail
	r.detail.TextSize = theme.CaptionTextSize() + 1

	r.icon.Resource = b.Icon
	if b.IconName != "" {
		r.icon.Resource = LineIcon(b.IconName, l.text, 2)
	}

	r.icon.Hidden = !r.hasIcon()

	r.chip.FillColor = l.chip
	r.chip.Hidden = b.Key == ""
	r.key.Text = b.Key
	r.key.Color = l.key
	r.key.Hidden = b.Key == ""

	r.Layout(b.Size())

	for _, o := range r.Objects() {
		o.Refresh()
	}
}

func (r *buttonRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.ring, r.bg, r.fill, r.veil, r.icon, r.label, r.detail, r.chip, r.key}
}

func (r *buttonRenderer) Destroy() {
	stop(r.b.pressAnim)
	stop(r.b.nudgeAnim)
	stop(r.b.chipAnim)

	if r.b.armAnim != nil {
		r.b.armAnim.Stop()
	}
}
