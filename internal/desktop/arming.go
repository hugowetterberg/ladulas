package desktop

import (
	"time"

	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// Enter arming (decision BT): the default answer arms before a key can give
// it.
//
// A keypress meant for a terminal lands on a popup that appeared a moment
// before it, and Enter on a popup is "approve". That is not hypothetical:
// requests were approved by accident that way, by an Enter typed into a
// shell landing on a card that had just taken the focus. So the default
// button starts pale and fills from the left, and Enter answers only once it
// has filled, and only a press that began after that — a key already held,
// or auto-repeating, when the card appeared never counts. Clicks are held
// back for a much shorter time, since a click has to be aimed. Refusing is
// never delayed: nothing a stray key can do to a refusal is worse than a
// stray approval.
//
// The times are a trade. Long enough that a keystroke already on its way
// when the card appears cannot be it — a touch typist's next key is under
// 200 ms away, and a person who has just finished a line in a shell presses
// Enter within a few hundred — and short enough that somebody who has read
// the card is never kept waiting by it: reading the four lead facts takes
// longer than 900 ms, so the fill is over before anybody is ready to answer.
// A card with a warning on it waits longer, because that card is the one
// whose words have to be read, and the fill is the only place that says so
// without a sentence.
const (
	// ArmTime is how long the default answer takes to arm on an ordinary
	// card.
	ArmTime = 900 * time.Millisecond
	// ArmTimeWarned is how long it takes on a card with a warning or a
	// danger on it.
	ArmTimeWarned = 1600 * time.Millisecond
	// RearmTime is how long it takes to arm again when the window gets the
	// focus back from another application: the case the whole of this
	// exists for, a keypress meant for the window that just lost it.
	RearmTime = 400 * time.Millisecond
	// ClickGuard is how long after the card appears a click is ignored. A
	// click lands where the pointer is, and the pointer was somewhere else
	// a moment ago; a third of a second is the double-click that started
	// on whatever was under the card.
	ClickGuard = 300 * time.Millisecond
)

// The words arming says.
const (
	// EarlyEnter is said beside the default button when Enter came before
	// it filled.
	EarlyEnter = "Enter works once the button fills"
	// EarlyEnterWarned is said instead on a card with a warning, whose
	// fill is the slower one.
	EarlyEnterWarned = "With a warning, Enter waits longer"
	// PairByClick is said beside Pair, which Enter never presses.
	PairByClick = "Pairing takes a click, never Enter"
)

// Arm is one card's arming: when it was shown, and when its default answer
// is or will be armed. It keeps no clock of its own; every question takes the
// time it is asked at, so that a test and a screenshot can stand still
// mid-fill.
type Arm struct {
	shown time.Time
	// from and span are the sweep in progress: it started at from and is
	// armed span later.
	from time.Time
	span time.Duration
}

// NewArm starts arming a card shown at now, over span.
func NewArm(span time.Duration, now time.Time) *Arm {
	return &Arm{shown: now, from: now, span: span}
}

// Span is the length of the sweep in progress, for drawing it.
func (a *Arm) Span() time.Duration {
	return a.span
}

// ArmedAt is when the default answer is armed.
func (a *Arm) ArmedAt() time.Time {
	return a.from.Add(a.span)
}

// Armed says a key pressed now may give the default answer.
func (a *Arm) Armed(now time.Time) bool {
	return !now.Before(a.ArmedAt())
}

// Progress is how far the sweep has got, from 0 to 1.
func (a *Arm) Progress(now time.Time) float64 {
	if a.span <= 0 {
		return 1
	}

	p := float64(now.Sub(a.from)) / float64(a.span)

	return min(max(p, 0), 1)
}

// Clickable says a click now may answer.
func (a *Arm) Clickable(now time.Time) bool {
	return now.Sub(a.shown) >= ClickGuard
}

// Rearm is the window getting the focus back at now. The sweep starts again
// over RearmTime, unless the one in progress has longer than that still to
// go, which it keeps: coming back must never arm sooner than staying would
// have.
func (a *Arm) Rearm(now time.Time) {
	if a.ArmedAt().Sub(now) >= RearmTime {
		return
	}

	a.from, a.span = now, RearmTime
}

// ArmTimeOf is how long a card's default answer takes to arm: the longer
// time when the core put a warning or a danger on it.
func ArmTimeOf(view bridge.RequestView) time.Duration {
	if view.Danger || len(view.Warnings) > 0 {
		return ArmTimeWarned
	}

	return ArmTime
}

// EarlyEnterOf is what is said when Enter came too soon on a card.
func EarlyEnterOf(span time.Duration) string {
	if span >= ArmTimeWarned {
		return EarlyEnterWarned
	}

	return EarlyEnter
}

// AnsweredLine is what the card says in its footer once the instance took
// the answer, for the moment before the window goes: what was decided, in
// the words of the button that decided it.
func AnsweredLine(card Card, body bridge.AnswerBody) string {
	pairing := card.Pairing != nil

	if body.Decision != ApproveOnce.Decision {
		if pairing {
			return "Not paired"
		}

		return "Denied"
	}

	switch {
	case body.GrantSeconds > 0:
		return "Approved for " + bridge.HumanDuration(time.Duration(body.GrantSeconds)*time.Second)
	case pairing && card.Pairing.Remote.Name != "":
		return "Paired with " + card.Pairing.Remote.Name
	case pairing:
		return "Paired"
	default:
		return "Approved once"
	}
}
