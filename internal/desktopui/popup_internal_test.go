package desktopui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	fynedesktop "fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/pkg/approval"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	"github.com/hugowetterberg/ladulas/pkg/gitctx"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/sshsig"
)

// decided is what a request's Decide came back with.
type decided struct {
	answer *approval.Answer
	err    error
}

// decision is what was decided, or nothing when nobody answered.
func (d decided) decision() ladulasv1.Decision {
	if d.answer == nil {
		return ladulasv1.Decision_DECISION_UNSPECIFIED
	}

	return d.answer.Decision
}

// present puts a request in front of the window the way the engine does,
// and hands back what it was decided as.
func present(t *testing.T, h *fakeHost, req *approval.Request) <-chan decided {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan decided, 1)
	done := make(chan struct{})

	go func() {
		defer close(done)

		answer, err := h.session.Decide(ctx, req)
		out <- decided{answer: answer, err: err}
	}()

	t.Cleanup(func() {
		cancel()
		<-done
	})

	return out
}

// await waits for a request's decision.
func await(t *testing.T, ch <-chan decided) decided {
	t.Helper()

	select {
	case d := <-ch:
		return d
	case <-time.After(10 * time.Second):
		t.Fatal("the request was never decided")

		return decided{}
	}
}

// drawn waits until the popup on screen is the request's, with its card
// drawn, and returns it.
func drawn(t *testing.T, u *UI, onUI func(func()), id string) *popup {
	t.Helper()

	var p *popup

	eventually(t, "the popup for "+id+" is drawn", func() bool {
		p = read(onUI, func() *popup {
			if u.popup == nil || u.popup.id != id || u.popup.view == nil {
				return nil
			}

			return u.popup
		})

		return p != nil
	})

	return p
}

// focusedKey presses a key at whatever has the popup's focus, which is where
// the window sends it: the key going down, then the key typed, as GLFW's
// driver does for a press.
func focusedKey(onUI func(func()), p *popup, key fyne.KeyName) {
	onUI(func() {
		focused := p.win.Canvas().Focused()
		if focused == nil {
			p.win.Canvas().OnTypedKey()(&fyne.KeyEvent{Name: key})

			return
		}

		if keyable, ok := focused.(fynedesktop.Keyable); ok {
			keyable.KeyDown(&fyne.KeyEvent{Name: key})
		}

		focused.TypedKey(&fyne.KeyEvent{Name: key})
	})
}

// repeatedKey is a key held down: the driver sends no key-down for an
// auto-repeat, only the typed key again.
func repeatedKey(onUI func(func()), p *popup, key fyne.KeyName) {
	onUI(func() {
		if focused := p.win.Canvas().Focused(); focused != nil {
			focused.TypedKey(&fyne.KeyEvent{Name: key})
		}
	})
}

// testClock is a clock that moves only when a test moves it, for the
// arming (decision BT).
type testClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.at
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.at = c.at.Add(d)
}

// standStill gives the window a clock that moves only when the test moves
// it. Call it before the card is drawn: a card arms from when it is.
func standStill(onUI func(func()), u *UI) *testClock {
	c := &testClock{at: time.Unix(1_800_000_000, 0)}

	onUI(func() {
		u.clock = c.now
	})

	return c
}

// undecided checks that nothing decided a request for a moment.
func undecided(t *testing.T, ch <-chan decided, what string) {
	t.Helper()

	select {
	case d := <-ch:
		t.Fatalf("%s decided %+v", what, d.answer)
	case <-time.After(150 * time.Millisecond):
	}
}

func sshAuthRequest(id string, grantOnly bool) *approval.Request {
	msg := &ladulasv1.ApprovalRequest{
		RequestId: id,
		Kind:      ladulasv1.RequestKind_REQUEST_KIND_SSH_AUTH,
		GrantOnly: grantOnly,
		Key:       &ladulasv1.KeyRef{Label: "work", Fingerprint: "SHA256:workkey"},
		Requester: &ladulasv1.RequesterInfo{Name: "guppy", Local: true},
		Operation: &ladulasv1.ApprovalRequest_SshAuth{
			SshAuth: &ladulasv1.SshAuthRequest{Username: "git"},
		},
	}

	return &approval.Request{
		Msg:          msg,
		Prompt:       approval.RenderPrompt(msg),
		GrantMaxTTL:  90 * time.Minute,
		GrantTTLs:    []time.Duration{15 * time.Minute, time.Hour},
		GrantSubject: "this kitty window",
		GrantMachine: "guppy",
	}
}

// gitRequest is a commit from a paired machine whose diff was cut short.
func gitRequest(t *testing.T, id string) *approval.Request {
	t.Helper()

	object := "tree e95bc8444bcd06692c882451e807e45dfe27b5ba\n" +
		"parent 937fa9137d03e1ca64111b86264e78dc907127e7\n" +
		"author A U Thor <author@example.test> 1786209283 +0200\n" +
		"committer A U Thor <author@example.test> 1786209283 +0200\n" +
		"\n" +
		"tighten the socket permissions\n\nso that only the owner reaches it\n"

	digest, err := sshsig.Hash(sshsig.HashSHA512, []byte(object))
	if err != nil {
		t.Fatalf("hash: %v", err)
	}

	msg := &ladulasv1.ApprovalRequest{
		RequestId: id,
		Kind:      ladulasv1.RequestKind_REQUEST_KIND_GIT_SIGN,
		Key:       &ladulasv1.KeyRef{Label: "work", Fingerprint: "SHA256:workkey"},
		Requester: &ladulasv1.RequesterInfo{
			InstanceId: "SHA256:headless", Name: "headless", Headless: true,
		},
		Operation: &ladulasv1.ApprovalRequest_Sshsig{
			Sshsig: &ladulasv1.SshsigRequest{
				Namespace:     "git",
				HashAlgorithm: sshsig.HashSHA512,
				MessageDigest: digest,
				GitContext: &ladulasv1.GitContext{
					RepositoryPath: "/srv/build/ladulas",
					Branch:         "main",
					Object:         []byte(object),
					Diff: &ladulasv1.GitDiff{
						FilesChanged:   2,
						Insertions:     3,
						Truncated:      true,
						TruncationNote: "1 more file is not shown",
						Files: []*ladulasv1.GitDiffFile{{
							NewPath: "agent/server.go", Status: "modified",
							Insertions: 3, Truncated: true,
							Hunks: []*ladulasv1.GitDiffHunk{{
								Header: "@@ -1,1 +1,2 @@",
								Lines: []*ladulasv1.GitDiffLine{
									{Kind: ladulasv1.GitDiffLineKind_GIT_DIFF_LINE_KIND_CONTEXT, Text: "package agent"},
									{Kind: ladulasv1.GitDiffLineKind_GIT_DIFF_LINE_KIND_ADDED, Text: "// owner only"},
								},
							}},
						}},
					},
				},
			},
		},
	}

	if problem := gitctx.VerifyRequest(msg); problem != "" {
		t.Fatalf("the fixture does not verify: %s", problem)
	}

	return &approval.Request{Msg: msg, Prompt: approval.RenderPrompt(msg)}
}

// TestPopupQueueAndClose: a second request waits behind the first; closing
// the first denies it with desktop.ClosedWithoutAnswer and opens the next.
// Each popup is titled for the window-manager rule, asked to stay on top,
// and centred.
func TestPopupQueueAndClose(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	first := present(t, h, pairingRequest("pair-1"))
	drawn(t, u, onUI, "pair-1")

	second := present(t, h, sshAuthRequest("auth-2", false))

	eventually(t, "the second request is queued", func() bool {
		return len(h.queue.Waiting()) == 2
	})

	windows := h.popups()
	if len(windows) != 1 {
		t.Fatalf("%d popups are open for two requests", len(windows))
	}

	if !windows[0].alwaysOnTop() {
		t.Error("the popup did not ask to stay on top")
	}

	if title := windows[0].Title(); title != "Ladulås — Pairing request" {
		t.Errorf("the popup is titled %q", title)
	}

	if size := windows[0].Canvas().Size(); size.Width < popupWidth-1 {
		t.Errorf("the popup is %v", size)
	}

	onUI(windows[0].userClose)

	d := await(t, first)
	if d.answer == nil || d.answer.Decision != ladulasv1.Decision_DECISION_DENY ||
		d.answer.Reason != desktop.ClosedWithoutAnswer {
		t.Fatalf("closing the popup decided %+v, %v", d.answer, d.err)
	}

	drawn(t, u, onUI, "auth-2")

	if windows = h.popups(); len(windows) != 2 {
		t.Fatalf("the next request did not get a popup: %d", len(windows))
	}

	tap(t, u, onUI, read(onUI, func() *widget.Button {
		return button(windows[1].Content(), "Deny")
	}))

	if d := await(t, second); d.decision() != ladulasv1.Decision_DECISION_DENY ||
		d.answer.Reason == desktop.ClosedWithoutAnswer {
		t.Errorf("Deny decided %+v", d.answer)
	}

	eventually(t, "the queue is empty", func() bool {
		return len(h.queue.Waiting()) == 0 && read(onUI, func() bool { return u.popup == nil })
	})
}

// TestEscapeDenies: Escape at the focused button refuses, the way closing
// does, and so does Escape with nothing focused.
func TestEscapeDenies(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	first := present(t, h, sshAuthRequest("esc-1", false))
	p := drawn(t, u, onUI, "esc-1")

	if focused := read(onUI, p.win.Canvas().Focused); focused != p.view.approve {
		t.Fatalf("the focus is on %T, not Approve", focused)
	}

	focusedKey(onUI, p, fyne.KeyEscape)

	if d := await(t, first); d.decision() != ladulasv1.Decision_DECISION_DENY ||
		d.answer.Reason != desktop.ClosedWithoutAnswer {
		t.Errorf("Escape decided %+v", d.answer)
	}

	second := present(t, h, sshAuthRequest("esc-2", false))
	p = drawn(t, u, onUI, "esc-2")

	onUI(func() {
		p.win.Canvas().Unfocus()
	})

	focusedKey(onUI, p, fyne.KeyEscape)

	if d := await(t, second); d.decision() != ladulasv1.Decision_DECISION_DENY {
		t.Errorf("Escape on the window decided %+v", d.answer)
	}
}

// TestEnterAnswersTheFocusedButton is decision AN's Enter as the popup had
// it, armed as decision BT has it: Enter presses the button with the focus,
// which is Approve, once Approve has filled.
func TestEnterAnswersTheFocusedButton(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})
	clock := standStill(onUI, u)

	first := present(t, h, sshAuthRequest("enter-1", false))
	p := drawn(t, u, onUI, "enter-1")

	clock.advance(p.view.model.Arm)
	focusedKey(onUI, p, fyne.KeyReturn)

	if d := await(t, first); d.decision() != ladulasv1.Decision_DECISION_APPROVE {
		t.Errorf("Enter decided %+v", d.answer)
	}
}

// TestEarlyEnterNudges: an Enter before Approve has filled answers nothing;
// the button shakes, the footer says why, and the fill goes on to arm.
func TestEarlyEnterNudges(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})
	clock := standStill(onUI, u)

	first := present(t, h, sshAuthRequest("early-1", false))
	p := drawn(t, u, onUI, "early-1")

	span := p.view.model.Arm

	clock.advance(span - time.Millisecond)
	focusedKey(onUI, p, fyne.KeyReturn)
	undecided(t, first, "an Enter before arming")

	hint := read(onUI, func() string {
		if !p.view.hint.Visible() {
			return ""
		}

		return p.view.hint.Text
	})
	if hint != desktop.EarlyEnterOf(span) {
		t.Errorf("after an early Enter the footer says %q", hint)
	}

	// The sweep did not start again: a millisecond later it is armed.
	clock.advance(time.Millisecond)
	focusedKey(onUI, p, fyne.KeyReturn)

	if d := await(t, first); d.decision() != ladulasv1.Decision_DECISION_APPROVE {
		t.Errorf("an armed Enter decided %+v", d.answer)
	}
}

// TestHeldEnterNeverAnswers: a key held down from before the card appeared
// arrives as repeats with no key going down, and however long it is held it
// answers nothing; Space is the same.
func TestHeldEnterNeverAnswers(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})
	clock := standStill(onUI, u)

	first := present(t, h, sshAuthRequest("held-1", false))
	p := drawn(t, u, onUI, "held-1")

	for range 3 {
		repeatedKey(onUI, p, fyne.KeyReturn)
		repeatedKey(onUI, p, fyne.KeySpace)
		clock.advance(p.view.model.Arm)
	}

	undecided(t, first, "a held Enter")

	// Let go and pressed again, it is a press.
	focusedKey(onUI, p, fyne.KeySpace)

	if d := await(t, first); d.decision() != ladulasv1.Decision_DECISION_APPROVE {
		t.Errorf("a fresh press decided %+v", d.answer)
	}
}

// TestClickGuard: a click on Approve in the first moment the card is up
// answers nothing; a click after it does, armed or not.
func TestClickGuard(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})
	clock := standStill(onUI, u)

	first := present(t, h, sshAuthRequest("click-1", false))
	p := drawn(t, u, onUI, "click-1")

	approve := read(onUI, func() *widget.Button { return &p.view.approve.Button.Button })

	clock.advance(desktop.ClickGuard - time.Millisecond)
	tap(t, u, onUI, approve)
	undecided(t, first, "a click inside the guard")

	clock.advance(time.Millisecond)

	if read(onUI, func() bool { return p.view.arm.Armed(u.now()) }) {
		t.Fatal("the fixture is armed by the end of the click guard")
	}

	tap(t, u, onUI, approve)

	if d := await(t, first); d.decision() != ladulasv1.Decision_DECISION_APPROVE {
		t.Errorf("a click after the guard decided %+v", d.answer)
	}
}

// TestRefocusRearms: the application coming back from another one arms the
// answer again, so a key meant for the window it came from answers nothing.
func TestRefocusRearms(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})
	clock := standStill(onUI, u)

	first := present(t, h, sshAuthRequest("refocus-1", false))
	p := drawn(t, u, onUI, "refocus-1")

	clock.advance(time.Minute)
	onUI(u.refocused)

	focusedKey(onUI, p, fyne.KeyReturn)
	undecided(t, first, "an Enter on coming back")

	clock.advance(desktop.RearmTime)
	focusedKey(onUI, p, fyne.KeyReturn)

	if d := await(t, first); d.decision() != ladulasv1.Decision_DECISION_APPROVE {
		t.Errorf("Enter after re-arming decided %+v", d.answer)
	}
}

// TestWarnedCardArmsLonger: a card with a warning on it takes the longer
// time to arm.
func TestWarnedCardArmsLonger(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})
	clock := standStill(onUI, u)

	req := sshAuthRequest("warned-1", false)
	req.Prompt.Warnings = append(req.Prompt.Warnings, "the destination is unknown")

	first := present(t, h, req)
	p := drawn(t, u, onUI, "warned-1")

	if p.view.model.Arm != desktop.ArmTimeWarned {
		t.Fatalf("a warned card arms in %v", p.view.model.Arm)
	}

	clock.advance(desktop.ArmTime)
	focusedKey(onUI, p, fyne.KeyReturn)
	undecided(t, first, "an Enter at the ordinary arming time")

	clock.advance(desktop.ArmTimeWarned - desktop.ArmTime)
	focusedKey(onUI, p, fyne.KeyReturn)

	if d := await(t, first); d.decision() != ladulasv1.Decision_DECISION_APPROVE {
		t.Errorf("Enter after the longer arming decided %+v", d.answer)
	}
}

// TestPairingNeedsTheTick: Pair is off until the fingerprints are said to
// match, and Enter never pairs, however long it waits.
func TestPairingNeedsTheTick(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})
	clock := standStill(onUI, u)

	first := present(t, h, pairingRequest("pair-tick"))
	p := drawn(t, u, onUI, "pair-tick")

	if focused := read(onUI, p.win.Canvas().Focused); focused != p.view.confirm {
		t.Errorf("the focus is on %T, not the tick", focused)
	}

	pair := read(onUI, func() *widget.Button { return &p.view.approve.Button.Button })
	if !read(onUI, pair.Disabled) {
		t.Fatal("Pair is on before the fingerprints were compared")
	}

	clock.advance(time.Minute)

	// A stray Enter or Space on the tick answers nothing.
	focusedKey(onUI, p, fyne.KeyReturn)
	undecided(t, first, "Enter on the tick")

	onUI(func() { test.Tap(p.view.confirm) })

	if read(onUI, pair.Disabled) {
		t.Fatal("ticking the tick did not turn Pair on")
	}

	onUI(func() {
		p.win.Canvas().Focus(p.view.approve)
	})

	focusedKey(onUI, p, fyne.KeyReturn)
	undecided(t, first, "Enter on Pair")

	if hint := read(onUI, func() string { return p.view.hint.Text }); hint != desktop.PairByClick {
		t.Errorf("the pairing's footer says %q", hint)
	}

	tap(t, u, onUI, pair)

	if d := await(t, first); d.decision() != ladulasv1.Decision_DECISION_APPROVE {
		t.Errorf("clicking Pair decided %+v", d.answer)
	}
}

// TestAnsweredPopupSaysSo: an answered popup says what was decided before it
// goes, and goes.
func TestAnsweredPopupSaysSo(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})
	clock := standStill(onUI, u)

	first := present(t, h, sshAuthRequest("done-1", false))
	p := drawn(t, u, onUI, "done-1")

	clock.advance(time.Minute)
	focusedKey(onUI, p, fyne.KeyReturn)
	await(t, first)

	eventually(t, "the footer says it was approved", func() bool {
		return read(onUI, func() bool {
			return p.view.done.Visible() && strings.Contains(texts(p.view.done), "Approved once")
		})
	})

	eventually(t, "the popup goes", func() bool {
		return read(onUI, func() bool { return p.closed })
	})
}

// TestPairingLabels: a pairing is answered with what it does.
func TestPairingLabels(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	present(t, h, pairingRequest("pair-labels"))
	p := drawn(t, u, onUI, "pair-labels")

	content := read(onUI, p.win.Content)

	for _, label := range []string{"Pair", "Don’t pair"} {
		if read(onUI, func() *widget.Button { return button(content, label) }) == nil {
			t.Errorf("a pairing has no %q", label)
		}
	}

	if read(onUI, func() *widget.Button { return button(content, "Approve once") }) != nil {
		t.Error("a pairing offers Approve once")
	}

	// Both fingerprints are on the card.
	page := read(onUI, func() string { return texts(content) })
	for _, fingerprint := range []string{"SHA256:thepeer", "SHA256:ourselves"} {
		if !strings.Contains(page, fingerprint) {
			t.Errorf("the card does not show %s:\n%s", fingerprint, page)
		}
	}
}

// TestGrantOnly: a grant-only request has no Approve; its reach buttons are
// the approval, drawn as one, Deny is drawn as a refusal and has the focus;
// and a reach approves for the length chosen (decision AO).
func TestGrantOnly(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})
	clock := standStill(onUI, u)

	first := present(t, h, sshAuthRequest("grant-1", true))
	p := drawn(t, u, onUI, "grant-1")

	content := read(onUI, p.win.Content)

	if read(onUI, func() *widget.Button { return button(content, "Approve once") }) != nil {
		t.Fatal("a grant-only request offers Approve once")
	}

	if p.view.approve != nil {
		t.Fatal("a grant-only request has an Approve button")
	}

	if focused := read(onUI, p.win.Canvas().Focused); focused != p.view.deny {
		t.Errorf("the focus is on %T, not Deny", focused)
	}

	// Deny was once drawn in the accent on a grant-only request, which
	// made the refusal look like the approval.
	if p.view.deny.Style != kit.ButtonDanger {
		t.Error("Deny is not drawn as a refusal")
	}

	reach := read(onUI, func() *widget.Button { return button(content, "This kitty window") })
	if reach == nil {
		t.Fatal("the session's reach button is missing")
	}

	if b := read(onUI, func() *answerButton { return p.view.grant.options[0] }); b.Style != kit.ButtonPrimary ||
		b.Detail != "Approve for 1 hour" {
		t.Errorf("a grant-only reach is drawn %v saying %q", b.Style, b.Detail)
	}

	// The suggestions are a toggle; the second is an hour.
	onUI(func() { p.view.grant.lengths.SetSelected(0) })
	onUI(func() { p.view.grant.lengthChosen(0) })

	clock.advance(time.Minute)
	tap(t, u, onUI, reach)

	d := await(t, first)
	if d.decision() != ladulasv1.Decision_DECISION_APPROVE || d.answer.GrantTTL != 15*time.Minute {
		t.Errorf("the reach approved %+v", d.answer)
	}
}

// TestGrantPicker: the toggle offers the suggestions inside the offer and
// a clock for the rest, which offers only what the offer allows, and a reach
// is off outside a minute to the longest.
func TestGrantPicker(t *testing.T) {
	_ = test.NewTempApp(t)

	var sent []bridge.AnswerBody

	g := newGrantPicker(desktop.AnswerModel{Grant: &bridge.GrantOffer{
		Machine: "guppy", MaxSeconds: 5400, Suggestions: []int64{900, 3600, 7200},
	}}, func(body bridge.AnswerBody) {
		sent = append(sent, body)
	}, nil)

	if !slices.Equal(g.lengths.Options, []string{"15 min", "1 hour", otherLength}) {
		t.Errorf("the lengths are %q", g.lengths.Options)
	}

	if g.lengths.Selected != 1 || g.clock.Visible() {
		t.Errorf("the toggle starts on %d, clock shown %v", g.lengths.Selected, g.clock.Visible())
	}

	if !slices.Equal(g.hours.Options, []string{"0 h", "1 h"}) {
		t.Errorf("the hours are %q", g.hours.Options)
	}

	// An hour chosen leaves room for thirty minutes more.
	if len(g.minutes.Options) != 31 {
		t.Errorf("with an hour, %d minutes are offered", len(g.minutes.Options))
	}

	machine := g.option(desktop.ScopeMachine)
	if machine == nil || machine.Disabled() {
		t.Fatal("the machine's reach is missing or off")
	}

	g.lengthChosen(2)

	if !g.clock.Visible() {
		t.Fatal("Other did not open the clock")
	}

	g.hours.SetSelectedIndex(0)

	if len(g.minutes.Options) != 60 {
		t.Errorf("with no hours, %d minutes are offered", len(g.minutes.Options))
	}

	g.minutes.SetSelectedIndex(0)

	if !machine.Disabled() {
		t.Error("a length of nothing can be promised")
	}

	g.minutes.SetSelectedIndex(20)
	test.Tap(machine)

	if len(sent) != 1 || sent[0].GrantSeconds != 1200 || sent[0].GrantScope != desktop.ScopeMachine {
		t.Errorf("the picker sent %+v", sent)
	}

	if newGrantPicker(desktop.AnswerModel{}, nil, nil) != nil {
		t.Error("a card with no offer has a picker")
	}
}

// cardFixtures are one request of every kind, as the bridge renders them.
func cardFixtures() []bridge.RequestView {
	key := &bridge.KeyView{Label: "work", Fingerprint: "SHA256:workkey", Algorithm: "ssh-ed25519"}
	local := &bridge.RequesterView{Name: "guppy", Local: true, App: "kitty", Program: "/usr/bin/ssh"}
	remote := &bridge.RequesterView{Name: "headless", App: "vim", Program: "/usr/bin/git"}

	return []bridge.RequestView{
		{
			ID: "git", Kind: "git-sign", Title: "Sign a commit", Subject: "tighten the socket",
			Key: key, Requester: remote,
			Git: &bridge.GitView{
				Verified: true, Body: "so that only the owner reaches it",
				Repository: "/srv/build/ladulas", Branch: "main",
				Author: &bridge.IdentityView{Name: "A U Thor", Email: "a@example.test"},
				Diff: &bridge.DiffView{FilesChanged: 1, Files: []bridge.DiffFileView{
					{NewPath: "a.go", Hunks: []bridge.DiffHunkView{{Header: "@@"}}},
				}},
			},
		},
		{
			ID: "auth", Kind: "ssh-auth", Title: "Log in to github.com", Subject: "git@github.com",
			Key: key, Requester: local,
			SSHAuth: &bridge.SSHAuthView{Destination: "github.com", HostKey: "SHA256:host", Known: true, Bound: true},
		},
		{
			ID: "sig", Kind: "sshsig", Title: "Sign a file", Key: key, Requester: local,
			Sshsig: &bridge.SshsigView{Namespace: "file", Digest: "SHA256:digest"},
		},
		{
			ID: "opaque", Kind: "opaque-sign", Title: "Sign something", Key: key, Requester: local,
			Opaque: &bridge.OpaqueView{Reason: "unrecognised", Digest: "SHA256:digest"},
		},
		{
			ID: "pair", Kind: "pairing", Title: "Pairing request", Subject: "builder",
			Requester: remote,
			Pairing: &bridge.PairingView{
				Name: "builder", Fingerprint: "SHA256:thepeer",
				LocalName: "workstation", LocalFingerprint: "SHA256:ourselves",
			},
		},
		{
			ID: "keys", Kind: "key-list", Title: "List the keys", Requester: local,
			Details: []bridge.DetailView{{Label: "Keys", Value: "3"}},
		},
	}
}

// TestEveryCardDrawsItsLead: whatever the kind, the four lead facts are on
// the card and the (i) starts shut.
func TestEveryCardDrawsItsLead(t *testing.T) {
	a := test.NewTempApp(t)
	u := New(t.Context(), a, quiet())

	for _, view := range cardFixtures() {
		card := desktop.CardOf(view)
		v := newCardView(u, card, cardOptions{})

		page := texts(v.obj)

		for _, want := range []string{card.Lead.What, card.Lead.On, card.Lead.By(), card.Lead.Key} {
			if !strings.Contains(page, want) {
				t.Errorf("%s: the card does not show %q:\n%s", view.Kind, want, page)
			}
		}

		if v.info == nil {
			t.Errorf("%s: the card has no (i)", view.Kind)

			continue
		}

		if v.info.open || v.info.body.Visible() || v.info.built {
			t.Errorf("%s: the (i) does not start shut", view.Kind)
		}

		v.info.toggle()

		if !v.info.body.Visible() || !strings.Contains(texts(v.obj), "Identifier") {
			t.Errorf("%s: the (i) did not open on what is behind it", view.Kind)
		}
	}
}

// TestDiffFetchesTheRest: every file starts shut; opening one draws its
// rows, and "Fetch the rest" and "Fetch the whole diff" ask the machine
// that asked through API().Diff.
func TestDiffFetchesTheRest(t *testing.T) {
	var (
		mu      sync.Mutex
		fetched []string
	)

	u, h, onUI := newUI(t, bridge.Options{
		FetchDiff: func(_ context.Context, _ *approval.Request, path string) (*ladulasv1.GitDiff, error) {
			mu.Lock()
			fetched = append(fetched, path)
			mu.Unlock()

			file := &ladulasv1.GitDiffFile{NewPath: "agent/server.go", Insertions: 40}
			if path == "" {
				return &ladulasv1.GitDiff{FilesChanged: 2, Files: []*ladulasv1.GitDiffFile{
					file, {NewPath: "agent/socket.go"},
				}}, nil
			}

			return &ladulasv1.GitDiff{FilesChanged: 1, Files: []*ladulasv1.GitDiffFile{file}}, nil
		},
	})

	present(t, h, gitRequest(t, "git-1"))
	p := drawn(t, u, onUI, "git-1")

	diff := p.view.card.diff
	if diff == nil || len(diff.files) != 1 {
		t.Fatal("the commit's diff is not on the card")
	}

	file := diff.files[0]

	if read(onUI, func() bool { return file.fold.open || file.fold.built }) {
		t.Fatal("a file starts open")
	}

	onUI(file.fold.toggle)

	if read(onUI, func() int { return file.shown }) != 3 {
		t.Errorf("the file shows %d rows", file.shown)
	}

	tap(t, u, onUI, file.rest)

	mu.Lock()
	got := slices.Clone(fetched)
	mu.Unlock()

	if !slices.Equal(got, []string{"agent/server.go"}) {
		t.Fatalf("the fetches were %q", got)
	}

	if text := read(onUI, func() string { return file.stat.Text }); text != "+40 −0" {
		t.Errorf("the fetched file's stat is %q", text)
	}

	tap(t, u, onUI, diff.whole)

	mu.Lock()
	got = slices.Clone(fetched)
	mu.Unlock()

	if !slices.Equal(got, []string{"agent/server.go", ""}) {
		t.Fatalf("the fetches were %q", got)
	}

	if n := read(onUI, func() int { return len(diff.files) }); n != 2 {
		t.Errorf("the whole diff has %d files", n)
	}
}

// TestLargeFileIsPaged: a 5,000-line file opens on its first chunk, and
// "Show more" adds the next. The timings are logged, as the plan asked.
func TestLargeFileIsPaged(t *testing.T) {
	a := test.NewTempApp(t)
	u := New(t.Context(), a, quiet())

	lines := make([]bridge.DiffLineView, 5000)
	for i := range lines {
		lines[i] = bridge.DiffLineView{Kind: "added", Text: fmt.Sprintf(
			"\tfunc example%d(ctx context.Context, x int) error { return fmt.Errorf(\"x %%d\", x) }", i)}
	}

	v := newDiffView(u, "big", bridge.DiffView{FilesChanged: 1, Files: []bridge.DiffFileView{{
		NewPath: "big.go", Insertions: 5000,
		Hunks: []bridge.DiffHunkView{{Header: "@@ -0,0 +1,5000 @@", Lines: lines}},
	}}}, false)

	w := a.NewWindow("diff")
	w.SetContent(v.obj)
	w.Resize(fyne.NewSize(popupWidth, popupHeight))

	file := v.files[0]

	start := time.Now()

	file.fold.toggle()
	w.Content().Refresh()
	_ = w.Canvas().Capture()

	t.Logf("5,000 lines opened on %d rows in %v", file.shown, time.Since(start))

	if file.shown != diffChunk || len(file.grids.Objects) != 1 {
		t.Fatalf("the file opened on %d rows in %d grids", file.shown, len(file.grids.Objects))
	}

	if !file.more.Visible() {
		t.Error("there is no Show more")
	}

	start = time.Now()

	test.Tap(file.more)
	_ = w.Canvas().Capture()

	t.Logf("Show more drew %d rows in %v", file.shown, time.Since(start))

	if file.shown != 2*diffChunk || len(file.grids.Objects) != 2 {
		t.Errorf("Show more left %d rows in %d grids", file.shown, len(file.grids.Objects))
	}

	test.Tap(file.copy)

	if got := a.Clipboard().Content(); strings.Count(got, "\n") != 5001 {
		t.Errorf("Copy put %d lines on the clipboard", strings.Count(got, "\n"))
	}
}

// TestAnsweredElsewhere: an answer that lost the race closes the popup
// quietly with a toast, and on the request page says the request is gone.
func TestAnsweredElsewhere(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})
	clock := standStill(onUI, u)

	first := present(t, h, sshAuthRequest("race-1", false))
	p := drawn(t, u, onUI, "race-1")

	onUI(func() {
		p.answered(desktop.ApproveOnce, bridge.ErrNoSuchRequest)
	})
	u.Wait()

	if !read(onUI, func() bool { return p.closed }) {
		t.Error("the popup stayed up")
	}

	if msg := read(onUI, u.toaster.Message); msg != answeredElsewhere {
		t.Errorf("the toast says %q", msg)
	}

	// Closed denied it on the way out, as it does every popup.
	if d := await(t, first); d.decision() != ladulasv1.Decision_DECISION_DENY {
		t.Errorf("the request was decided %+v", d.answer)
	}

	// The request page, drawn while the request waited and answered after
	// it was settled.
	second := present(t, h, sshAuthRequest("race-2", false))
	drawn(t, u, onUI, "race-2")

	poll(u)

	onUI(func() {
		u.navigate(desktop.Route{Name: desktop.RouteRequest, ID: "race-2"})
	})
	u.Wait()

	req := read(onUI, func() *requestPage { return u.req })
	if req == nil || req.view == nil {
		t.Fatal("the request page did not draw the card")
	}

	h.session.Deny("race-2", "answered at the phone")
	await(t, second)

	clock.advance(time.Minute)

	tap(t, u, onUI, &req.view.approve.Button.Button)

	if page := read(onUI, func() string { return texts(u.page) }); !strings.Contains(page, notWaiting) {
		t.Errorf("the request page does not say it is gone:\n%s", page)
	}
}

// TestRequestPageNotWaiting: a request that is not waiting opens on the
// page that says so.
func TestRequestPageNotWaiting(t *testing.T) {
	u, _, onUI := newUI(t, bridge.Options{})

	poll(u)

	onUI(func() {
		u.navigate(desktop.Route{Name: desktop.RouteRequest, ID: "long-gone"})
	})
	u.Wait()

	if page := read(onUI, func() string { return texts(u.page) }); !strings.Contains(page, notWaiting) {
		t.Errorf("the page for a settled request says:\n%s", page)
	}
}

// TestActivity: the list opens a decision, which is the card plus what was
// decided and what the log recorded, and the poll never repaints it.
func TestActivity(t *testing.T) {
	entry := &ladulasv1.AuditEntry{
		EntryId:   "audit-1",
		Event:     ladulasv1.AuditEvent_AUDIT_EVENT_DECISION,
		RequestId: "past-1",
		Request:   sshAuthRequest("past-1", false).Msg,
		Response: &ladulasv1.ApprovalResponse{
			Decision: ladulasv1.Decision_DECISION_APPROVE,
			Source:   ladulasv1.DecisionSource_DECISION_SOURCE_USER,
			Reason:   "approved at the phone",
			Approver: &ladulasv1.ApproverInfo{Name: "iPhone"},
		},
		PromptShown: "Log in as git\n",
	}

	u, _, onUI := newUI(t, bridge.Options{
		History: func(int) ([]*ladulasv1.AuditEntry, error) {
			return []*ladulasv1.AuditEntry{entry}, nil
		},
	})

	poll(u)

	onUI(func() {
		u.navigate(desktop.Route{Name: desktop.RouteActivity})
	})

	list := read(onUI, func() string { return texts(u.page) })
	if !strings.Contains(list, "Recent decisions · 1") || !strings.Contains(list, "SSH login as git") {
		t.Errorf("the activity list says:\n%s", list)
	}

	onUI(func() {
		u.navigate(desktop.Route{Name: desktop.RouteActivity, ID: "audit-1"})
	})
	u.Wait()

	detail := read(onUI, func() fyne.CanvasObject { return u.page })
	page := read(onUI, func() string { return texts(detail) })

	for _, want := range []string{"Decision", "Answered at iPhone", "approved at the phone",
		"What the log recorded", "Log in as git"} {
		if !strings.Contains(page, want) {
			t.Errorf("the decision does not show %q:\n%s", want, page)
		}
	}

	poll(u)

	if read(onUI, func() fyne.CanvasObject { return u.page }) != detail {
		t.Error("the poll repainted a decision")
	}
}

// TestWindowTitles pins the titles window-manager rules match on: the
// application window is exactly "Ladulås" whatever the instance is called,
// and a popup is "Ladulås — ‹what is asked›". A window that cannot be asked
// to stay on top still opens.
func TestWindowTitles(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{Name: "workstation"})

	poll(u)

	if title := read(onUI, u.Window.Title); title != "Ladulås" {
		t.Errorf("the application window is titled %q", title)
	}

	onUI(func() {
		u.newWindow = u.App.NewWindow
	})

	present(t, h, sshAuthRequest("title-1", false))
	p := drawn(t, u, onUI, "title-1")

	if title := read(onUI, p.win.Title); !strings.HasPrefix(title, "Ladulås — ") ||
		title == "Ladulås — " {
		t.Errorf("the popup is titled %q", title)
	}
}

// TestPopupFitsItsCard: a popup is as tall as its card and footer, so a
// short card leaves no blank half window, and stays that tall: a fold
// opened later scrolls under the footer.
func TestPopupFitsItsCard(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	present(t, h, sshAuthRequest("short", false))
	p := drawn(t, u, onUI, "short")

	fits := func() bool {
		return read(onUI, func() bool {
			return p.view.bodyMin.Size().Height >= p.view.bodyMin.MinSize().Height-0.5
		})
	}

	height := func() float32 {
		return read(onUI, func() float32 { return p.win.Canvas().Size().Height })
	}

	eventually(t, "the SSH card is drawn whole", fits)

	// Whole with room to spare: what fit asks for covers every gap, and
	// fitSlack is left over rather than spent on a gap it forgot.
	if spare := read(onUI, func() float32 {
		return p.view.bodyMin.Size().Height - p.view.bodyMin.MinSize().Height
	}); spare < fitSlack-1 {
		t.Fatalf("the SSH card's body has %v to spare, want at least %v", spare, fitSlack-1)
	}

	short := height()
	if short >= popupHeight-1 || short < popupMinHeight {
		t.Fatalf("an SSH login's popup is %v tall, want between %d and %d", short, popupMinHeight, popupHeight)
	}

	onUI(func() { p.view.card.info.setOpen(true) })

	// The window is not grown for the opened fold: a compositor may keep a
	// window at the size it mapped it, and grown that way on guppy the
	// footer fell off the bottom (2026-12-12). The card scrolls instead,
	// under a footer that stays where it was.
	eventually(t, "the opened fold scrolls", func() bool {
		onUI(func() { _ = p.view.bodyMin.MinSize() })

		return read(onUI, func() bool {
			return p.view.bodyMin.MinSize().Height > p.view.bodyMin.Size().Height
		})
	})

	time.Sleep(50 * time.Millisecond)

	if h := height(); h != short {
		t.Fatalf("the popup went from %v to %v tall for an opened fold, want it to stay", short, h)
	}

	footBottom := read(onUI, func() float32 {
		return p.view.foot.Position().Y + p.view.foot.Size().Height
	})
	if footBottom > read(onUI, func() float32 { return p.view.answer.Size().Height })+0.5 {
		t.Fatalf("the footer ends at %v, below the answer", footBottom)
	}
}

// A popup is put on screen only once its card is drawn and the window fitted
// to it. On guppy (2026-12-12) one shown at its least height and grown when
// the card arrived stayed at that height, the compositor keeping the size it
// had mapped the window at.
func TestPopupShownOnceFitted(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	present(t, h, sshAuthRequest("fitted", false))

	type seen struct{ shown, drawn bool }

	eventually(t, "the popup is drawn", func() bool {
		s := read(onUI, func() seen {
			if u.popup == nil {
				return seen{}
			}

			return seen{shown: u.popup.shown, drawn: u.popup.view != nil}
		})

		if s.shown && !s.drawn {
			t.Fatal("the popup was shown before its card was drawn")
		}

		return s.drawn
	})

	p := drawn(t, u, onUI, "fitted")

	if !read(onUI, func() bool { return p.shown }) {
		t.Fatal("the drawn popup was never shown")
	}
}
