package desktop_test

import (
	"testing"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

func offer(maxSeconds int64, session string) desktop.AnswerModel {
	return desktop.AnswerModel{Grant: &bridge.GrantOffer{
		Session:     session,
		Machine:     "guppy",
		MaxSeconds:  maxSeconds,
		Suggestions: []int64{900, 3600},
	}}
}

func TestGrantModelReaches(t *testing.T) {
	model := desktop.NewGrantModel(offer(8*3600, "this kitty window"))

	want := []desktop.Reach{
		{Scope: desktop.ScopeSession, Label: "this kitty window"},
		{Scope: desktop.ScopeMachine, Label: "any session on guppy"},
	}

	if len(model.Reaches) != 2 || model.Reaches[0] != want[0] || model.Reaches[1] != want[1] {
		t.Errorf("reaches: %+v", model.Reaches)
	}

	// With no session to name there is only the machine.
	if bare := desktop.NewGrantModel(offer(3600, "")); len(bare.Reaches) != 1 {
		t.Errorf("reaches without a session: %+v", bare.Reaches)
	}

	if desktop.NewGrantModel(desktop.AnswerModel{}) != nil {
		t.Error("a card with no offer has a picker")
	}

	if model.Enabled() {
		t.Error("the picker is enabled before a reach is chosen")
	}

	if model.Promise() != "" {
		t.Errorf("a promise before a reach is chosen: %q", model.Promise())
	}

	if _, err := model.Answer(); err == nil {
		t.Error("an answer with no reach chosen was built")
	}

	if err := model.Choose("galaxy"); err == nil {
		t.Error("an unknown reach was chosen")
	}

	if err := model.Choose(desktop.ScopeMachine); err != nil {
		t.Fatalf("choose the machine: %v", err)
	}

	if model.Promise() != "Approve everything like this from any session on guppy for:" {
		t.Errorf("promise: %q", model.Promise())
	}
}

func TestGrantModelBoundsAndLabels(t *testing.T) {
	model := desktop.NewGrantModel(offer(2*3600+30*60, "this kitty window"))

	if err := model.Choose(desktop.ScopeSession); err != nil {
		t.Fatalf("choose the session: %v", err)
	}

	// It opens at an hour.
	if hours, minutes := model.Length(); hours != 1 || minutes != 0 {
		t.Errorf("the opening length is %d h %d min", hours, minutes)
	}

	if model.Label() != "Approve for 1 hour" {
		t.Errorf("label: %q", model.Label())
	}

	model.SetLength(1, 30)

	if model.Label() != "Approve for 1 hour 30 minutes" || !model.Enabled() {
		t.Errorf("label %q, enabled %v", model.Label(), model.Enabled())
	}

	answer, err := model.Answer()
	if err != nil {
		t.Fatalf("build the answer: %v", err)
	}

	if answer != (bridge.AnswerBody{
		Decision: "approve", GrantSeconds: 5400, GrantScope: desktop.ScopeSession,
	}) {
		t.Errorf("answer: %+v", answer)
	}

	// Neither field can make the length longer than the offer.
	model.SetLength(9, 59)

	if hours, minutes := model.Length(); hours != 2 || minutes != 30 {
		t.Errorf("past the bound: %d h %d min", hours, minutes)
	}

	if model.MaxHours() != 2 || model.MaxMinutes() != 30 {
		t.Errorf("bounds at the top: %d h, %d min", model.MaxHours(), model.MaxMinutes())
	}

	model.SetLength(1, 99)

	if _, minutes := model.Length(); minutes != 59 || model.MaxMinutes() != 59 {
		t.Errorf("a minute field past 59: %d", minutes)
	}

	// Under a minute is no promise at all.
	model.SetLength(0, 0)

	if model.Enabled() {
		t.Error("a promise of no time is enabled")
	}

	if _, err := model.Answer(); err == nil {
		t.Error("an answer of no time was built")
	}

	model.SetLength(0, 1)

	if !model.Enabled() || model.Label() != "Approve for 1 minute" {
		t.Errorf("a minute: enabled %v, %q", model.Enabled(), model.Label())
	}

	// A suggestion is a length like any other.
	model.SetSeconds(model.Suggestions[0])

	if model.Seconds() != 900 {
		t.Errorf("the suggestion set %d seconds", model.Seconds())
	}
}

func TestGrantModelOpensAtTheMostWhenThatIsUnderAnHour(t *testing.T) {
	model := desktop.NewGrantModel(offer(20*60, ""))

	if model.Seconds() != 20*60 {
		t.Errorf("opening length %d, want the offer's 1200", model.Seconds())
	}

	if desktop.NewGrantModel(offer(30, "")) != nil {
		t.Error("an offer under a minute has a picker")
	}
}

func TestGrantModelGrantOnly(t *testing.T) {
	answer := offer(3600, "this kitty window")
	answer.GrantOnly = true
	answer.Grant.Trust = &bridge.GrantTrust{Note: "a note", Detail: "the detail"}

	model := desktop.NewGrantModel(answer)

	if !model.Prominent {
		t.Error("a grant-only request's reaches are not the approval")
	}

	if model.Trust == nil || model.Trust.Note != "a note" {
		t.Errorf("the trust note: %+v", model.Trust)
	}

	if desktop.NewGrantModel(offer(3600, "")).Prominent {
		t.Error("an ordinary card's reaches are drawn as the approval")
	}
}
