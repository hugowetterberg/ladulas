package desktop_test

import (
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

func TestArmFillsThenArms(t *testing.T) {
	shown := time.Unix(1_800_000_000, 0)
	arm := desktop.NewArm(desktop.ArmTime, shown)

	if arm.Armed(shown) || arm.Progress(shown) != 0 {
		t.Error("a card is armed the moment it is shown")
	}

	if arm.Clickable(shown.Add(desktop.ClickGuard - time.Millisecond)) {
		t.Error("a click inside the guard counts")
	}

	if !arm.Clickable(shown.Add(desktop.ClickGuard)) {
		t.Error("a click after the guard does not count")
	}

	half := shown.Add(desktop.ArmTime / 2)
	if p := arm.Progress(half); p < 0.49 || p > 0.51 || arm.Armed(half) {
		t.Errorf("halfway: progress %v, armed %v", p, arm.Armed(half))
	}

	if !arm.Armed(shown.Add(desktop.ArmTime)) || arm.Progress(shown.Add(time.Hour)) != 1 {
		t.Error("the card does not arm once it has filled")
	}
}

func TestArmRearmsOnFocusButNeverSooner(t *testing.T) {
	shown := time.Unix(1_800_000_000, 0)
	arm := desktop.NewArm(desktop.ArmTimeWarned, shown)

	// Early in a long sweep, coming back keeps the sweep: it has longer
	// than a re-arm still to go.
	arm.Rearm(shown.Add(100 * time.Millisecond))

	if got := arm.ArmedAt(); !got.Equal(shown.Add(desktop.ArmTimeWarned)) {
		t.Errorf("an early return moved the arming to %v", got.Sub(shown))
	}

	// Once armed, coming back arms again over RearmTime.
	back := shown.Add(5 * time.Second)
	arm.Rearm(back)

	if arm.Armed(back) || arm.Armed(back.Add(desktop.RearmTime-time.Millisecond)) {
		t.Error("the card stayed armed across losing the focus")
	}

	if !arm.Armed(back.Add(desktop.RearmTime)) {
		t.Error("the card did not arm again")
	}

	// The click guard is the showing's alone: coming back is a click a
	// person aimed.
	if !arm.Clickable(back) {
		t.Error("coming back held the clicks back")
	}
}

func TestArmTimeOf(t *testing.T) {
	view := cardFixtures()["ssh-auth"]

	if got := desktop.CardOf(view).Answer.Arm; got != desktop.ArmTime {
		t.Errorf("an ordinary card arms in %v", got)
	}

	view.Warnings = []string{"the destination is unknown"}

	if got := desktop.CardOf(view).Answer.Arm; got != desktop.ArmTimeWarned {
		t.Errorf("a card with a warning arms in %v", got)
	}

	if desktop.EarlyEnterOf(desktop.ArmTimeWarned) != desktop.EarlyEnterWarned ||
		desktop.EarlyEnterOf(desktop.ArmTime) != desktop.EarlyEnter {
		t.Error("the early-Enter line does not follow the card")
	}
}

func TestPairingIsAgreedToByAClick(t *testing.T) {
	answer := desktop.CardOf(cardFixtures()["pairing"]).Answer

	if answer.EnterAnswers {
		t.Error("Enter may pair")
	}

	if answer.Confirm != "buildbox shows the same two fingerprints" {
		t.Errorf("the pairing's tick says %q", answer.Confirm)
	}

	if answer.Focus != desktop.FocusConfirm || answer.Hint != desktop.PairByClick {
		t.Errorf("a pairing's footer: %+v", answer)
	}

	if ordinary := desktop.CardOf(cardFixtures()["ssh-auth"]).Answer; !ordinary.EnterAnswers ||
		ordinary.Confirm != "" {
		t.Errorf("an ordinary card: %+v", ordinary)
	}
}

func TestAnsweredLine(t *testing.T) {
	card := desktop.CardOf(cardFixtures()["ssh-auth"])

	for body, want := range map[bridge.AnswerBody]string{
		desktop.ApproveOnce: "Approved once",
		desktop.Deny:        "Denied",
		{Decision: "approve", GrantSeconds: 900, GrantScope: desktop.ScopeSession}: "Approved for 15 minutes",
	} {
		if got := desktop.AnsweredLine(card, body); got != want {
			t.Errorf("%+v says %q, want %q", body, got, want)
		}
	}

	pairing := desktop.CardOf(cardFixtures()["pairing"])

	if got := desktop.AnsweredLine(pairing, desktop.ApproveOnce); got != "Paired with buildbox" {
		t.Errorf("a pairing agreed to says %q", got)
	}

	if got := desktop.AnsweredLine(pairing, desktop.Deny); got != "Not paired" {
		t.Errorf("a pairing refused says %q", got)
	}
}
