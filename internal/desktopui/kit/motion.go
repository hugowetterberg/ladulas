package kit

import (
	"image/color"
	"time"

	"fyne.io/fyne/v2"
)

// Motion: the timings the touch and feedback kit moves to.
//
// Small, quick, physical: a control sinks when pressed, springs back when
// released, and says what it did in its own place. Nothing bounces for its
// own sake, and nothing slows down a decision — the arming on an answer is
// the one wait anywhere, and it is a safety rule (decision BT), not motion.
// The times are the design's, the same on every control, so that the window
// moves as one thing.
const (
	// PressTime is a control going down under the pointer: fast enough
	// to read as the click itself.
	PressTime = 70 * time.Millisecond
	// ReleaseTime is it coming back up, with a little overshoot.
	ReleaseTime = 160 * time.Millisecond
	// HoverTime is a tint arriving under the pointer.
	HoverTime = 120 * time.Millisecond
	// EnterTime is something arriving or leaving: a toast, a line.
	EnterTime = 220 * time.Millisecond
	// PopTime is a box being ticked: it pops and settles.
	PopTime = 220 * time.Millisecond
	// TickTime is the tick drawing itself in, after TickDelay.
	TickTime  = 180 * time.Millisecond
	TickDelay = 40 * time.Millisecond
	// NudgeTime is a button shaking its head at a key that came too soon.
	NudgeTime = 300 * time.Millisecond
	// CopiedTime is how long a copy button says "Copied".
	CopiedTime = 1400 * time.Millisecond
)

// The distances, in pixels.
const (
	// SinkDepth is how far a pressed control goes down.
	SinkDepth = 1
	// NudgeDepth is the widest a nudge swings.
	NudgeDepth = 4
	// ChevronLean is how far a row's chevron leans towards where the row
	// goes.
	ChevronLean = 3
	// ToastRise is how far a toast rises as it fades in.
	ToastRise = 14
)

// Reduced says motion is turned down: Fyne's own setting, which a person
// sets with FYNE_DISABLE_ANIMATIONS or the disable_animations key in Fyne's
// settings file, and which Fyne's own widgets already honour. With it, the
// kit changes colours and moves nothing: no sink, no spring, no nudge, no
// rise. What a motion says is still said — a nudge's line still appears,
// a tick is still there — it just arrives without travelling.
//
// The desktop's own "reduce motion" preference, where one exists, is not
// read: Fyne does not expose it, and reading GNOME's or KDE's key here would
// be a second source of truth beside the one Fyne's widgets follow.
func Reduced() bool {
	a := fyne.CurrentApp()

	return a != nil && !a.Settings().ShowAnimations()
}

// Spring is the release curve, CSS's cubic-bezier(.34, 1.56, .64, 1): it
// passes its target by about a tenth and settles back.
var Spring = CubicBezier(0.34, 1.56, 0.64, 1)

// EaseOut is the press curve.
var EaseOut fyne.AnimationCurve = fyne.AnimationEaseOut

// CubicBezier is a CSS timing function as an animation curve.
func CubicBezier(x1, y1, x2, y2 float32) fyne.AnimationCurve {
	bez := func(t, a, b float32) float32 {
		u := 1 - t

		return 3*u*u*t*a + 3*u*t*t*b + t*t*t
	}

	return func(x float32) float32 {
		if x <= 0 {
			return 0
		}

		if x >= 1 {
			return 1
		}

		// x is monotonic in t for any x1, x2 in [0, 1], so halving the
		// interval finds t; sixteen halvings are well under a pixel.
		lo, hi := float32(0), float32(1)

		for range 16 {
			mid := (lo + hi) / 2
			if bez(mid, x1, x2) < x {
				lo = mid
			} else {
				hi = mid
			}
		}

		return bez((lo+hi)/2, y1, y2)
	}
}

// nudgeOffset is a nudge's horizontal offset at p, the design's keyframes:
// left 4, right 4, left 3, right 2, home.
func nudgeOffset(p float32) float32 {
	frames := [...]float32{0, -NudgeDepth, NudgeDepth, -3, 2, 0}

	if p <= 0 || p >= 1 {
		return 0
	}

	at := p * float32(len(frames)-1)
	i := int(at)
	f := at - float32(i)

	return frames[i] + (frames[i+1]-frames[i])*f
}

// Mix is a and b blended, with w of b: Mix(a, b, 0) is a.
func Mix(a, b color.Color, w float32) color.NRGBA {
	ar, ag, ab, aa := a.RGBA()
	br, bg, bb, ba := b.RGBA()

	mix := func(x, y uint32) uint8 {
		return uint8((float32(x>>8)*(1-w) + float32(y>>8)*w) + 0.5)
	}

	return color.NRGBA{R: mix(ar, br), G: mix(ag, bg), B: mix(ab, bb), A: mix(aa, ba)}
}

// WithAlpha is c at an opacity from 0 to 1, over whatever it had.
func WithAlpha(c color.Color, alpha float32) color.NRGBA {
	n := color.NRGBAModel.Convert(c).(color.NRGBA) //nolint:forcetypeassert // the model's own type

	n.A = uint8(float32(n.A)*min(max(alpha, 0), 1) + 0.5)

	return n
}

// animate runs an animation unless motion is reduced, in which case it
// jumps to the end: the same final frame, without the travel.
func animate(d time.Duration, curve fyne.AnimationCurve, tick func(float32)) *fyne.Animation {
	if Reduced() {
		tick(1)

		return nil
	}

	anim := fyne.NewAnimation(d, tick)
	if curve != nil {
		anim.Curve = curve
	}

	anim.Start()

	return anim
}

// stop stops an animation animate may not have started.
func stop(anim *fyne.Animation) {
	if anim != nil {
		anim.Stop()
	}
}
