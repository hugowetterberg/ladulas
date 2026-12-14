package desktop

import (
	"errors"
	"fmt"
	"time"

	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// The grant picker: "approve for a while", asked as the two questions it is
// (decision V) — who the promise is made to, and then how long it runs.

// The reaches a promise can have, in the bridge's words for them.
const (
	ScopeSession = "session"
	ScopeMachine = "machine"
)

// The bounds on a length. A minute is the shortest promise worth making; the
// longest is the offer's.
const (
	minGrantSeconds = 60
	defaultSeconds  = 3600
)

// The answers that are not timed, as bodies for frontend.API.Answer.
var (
	ApproveOnce = bridge.AnswerBody{Decision: "approve"}
	Deny        = bridge.AnswerBody{Decision: "deny"}
)

// Reach is one button of the picker: a scope, worded as the promise it would
// make.
type Reach struct {
	Scope string
	Label string
}

// GrantModel is the picker's state for one card.
//
// The bridge enforces every bound here as well, and refuses a length past
// the offer's; the model exists so that the window never draws a control
// that would be refused.
type GrantModel struct {
	// Reaches are the buttons, the narrower first.
	Reaches []Reach
	// MaxSeconds is as long as the instance will promise anything for.
	MaxSeconds int64
	// Suggestions are the lengths a policy considers worth one tap. Nothing
	// says a promise has to be one of them.
	Suggestions []int64
	// Prominent says the reach buttons are the approval and are coloured
	// like one, on a grant-only request (decision AO). On an ordinary card
	// they are the quieter alternative to "Approve once".
	Prominent bool
	// Trust is decision X's note, when the promise would lean on something
	// the requester only asserted. It is read before a promise is made, so
	// the window draws it in the body above the footer, not beside the
	// length.
	Trust *TrustNote
	// Places are where the promise could be kept, when the request reached
	// this machine by more than one road (decision BY); empty when there is
	// nothing to choose.
	Places []bridge.GrantPlaceView

	place   int
	reach   int
	hours   int64
	minutes int64
}

// NewGrantModel builds the picker for an offer, with no reach chosen and the
// length at an hour, or at the most the offer allows when that is less. It
// answers nil when there is nothing to offer.
func NewGrantModel(answer AnswerModel) *GrantModel {
	offer := answer.Grant
	if offer == nil || offer.MaxSeconds < minGrantSeconds {
		return nil
	}

	model := &GrantModel{
		MaxSeconds:  offer.MaxSeconds,
		Suggestions: offer.Suggestions,
		Prominent:   answer.GrantOnly,
		reach:       -1,
	}

	if offer.Trust != nil {
		model.Trust = trustOf(offer.Trust)
	}

	if len(offer.Places) > 1 {
		model.Places = offer.Places
		model.place = bridge.DefaultPlace(offer.Places)
	}

	// The wider reach is worded as the session being dropped, not as a
	// place being opened up: "anywhere on guppy" was read as a promise about
	// the machine, where the scope keeps the repository, the destination
	// and the user name and only stops asking which window it came from.
	if offer.Session != "" {
		model.Reaches = append(model.Reaches,
			Reach{Scope: ScopeSession, Label: offer.Session})
	}

	model.Reaches = append(model.Reaches,
		Reach{Scope: ScopeMachine, Label: "any session on " + offer.Machine})

	model.SetSeconds(min(defaultSeconds, offer.MaxSeconds))

	return model
}

// ChoosePlace picks where the promise is kept, by its index in Places.
func (g *GrantModel) ChoosePlace(i int) {
	if i >= 0 && i < len(g.Places) {
		g.place = i
	}
}

// Place is the index of the place chosen, meaningful only when Places has
// more than one.
func (g *GrantModel) Place() int {
	return g.place
}

// Choose picks a reach by its scope. Choosing is what opens the length.
func (g *GrantModel) Choose(scope string) error {
	for i, reach := range g.Reaches {
		if reach.Scope == scope {
			g.reach = i

			return nil
		}
	}

	return fmt.Errorf("choose a reach: this offer has no %q", scope)
}

// Chosen is the reach picked, and false while none is.
func (g *GrantModel) Chosen() (Reach, bool) {
	if g.reach < 0 {
		return Reach{}, false
	}

	return g.Reaches[g.reach], true
}

// Promise is the sentence over the length, once a reach is chosen.
func (g *GrantModel) Promise() string {
	reach, ok := g.Chosen()
	if !ok {
		return ""
	}

	return "Approve everything like this from " + reach.Label + " for:"
}

// SetLength sets the hours and minutes, each held inside what the offer
// allows: a minute field cannot pass 59, and neither field can make the
// length longer than MaxSeconds.
func (g *GrantModel) SetLength(hours, minutes int64) {
	g.hours = min(max(hours, 0), g.MaxHours())
	g.minutes = min(max(minutes, 0), g.MaxMinutes())
}

// SetSeconds sets the length from a number of seconds, as a suggestion is
// given.
func (g *GrantModel) SetSeconds(seconds int64) {
	g.hours = 0
	g.minutes = 0

	g.SetLength(seconds/3600, (seconds%3600)/60)
}

// Length is the hours and minutes as they stand.
func (g *GrantModel) Length() (hours, minutes int64) {
	return g.hours, g.minutes
}

// MaxHours is the most the hour field may hold.
func (g *GrantModel) MaxHours() int64 {
	return g.MaxSeconds / 3600
}

// MaxMinutes is the most the minute field may hold with the hours as they
// stand.
func (g *GrantModel) MaxMinutes() int64 {
	if g.hours >= g.MaxHours() {
		return (g.MaxSeconds % 3600) / 60
	}

	return 59
}

// Seconds is the length chosen.
func (g *GrantModel) Seconds() int64 {
	return g.hours*3600 + g.minutes*60
}

// Label is the confirming button: "Approve for 1 hour 30 minutes", in the
// words the core's log line uses, so that the button, the promise and the
// record of it read alike.
func (g *GrantModel) Label() string {
	return "Approve for " + bridge.HumanDuration(time.Duration(g.Seconds())*time.Second)
}

// Enabled says the confirming button may be pressed: a reach is chosen and
// the length is between a minute and the offer's longest.
func (g *GrantModel) Enabled() bool {
	_, chosen := g.Chosen()
	seconds := g.Seconds()

	return chosen && seconds >= minGrantSeconds && seconds <= g.MaxSeconds
}

// Answer is the body the confirming button sends.
func (g *GrantModel) Answer() (bridge.AnswerBody, error) {
	reach, chosen := g.Chosen()
	if !chosen {
		return bridge.AnswerBody{}, errors.New("approve for a while: no reach is chosen")
	}

	if !g.Enabled() {
		return bridge.AnswerBody{}, fmt.Errorf(
			"approve for a while: %d seconds is outside one minute to %d",
			g.Seconds(), g.MaxSeconds)
	}

	body := bridge.AnswerBody{
		Decision:     "approve",
		GrantSeconds: g.Seconds(),
		GrantScope:   reach.Scope,
	}

	if len(g.Places) > 1 {
		body.GrantPlace = g.Places[g.place].ID
	}

	return body, nil
}
