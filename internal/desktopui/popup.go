package desktopui

import (
	"errors"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	fynedesktop "fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// Popups (decision AA): one window per request, one on screen at a time
// with the rest queued by desktop.Queue, and the answer pinned to the foot
// of the card so that refusing never means reading to the end first.

// A popup's size. The width is fixed; the height is what the card and its
// footer take (fit.go), at least popupMinHeight and at most popupHeight,
// past which the card scrolls under the footer.
const (
	popupWidth     = 720
	popupHeight    = 744
	popupMinHeight = 240
)

// answeredElsewhere is what is said when an answer lost the race to another
// approver, or to the request's own timeout.
const answeredElsewhere = "That request was answered elsewhere."

// alwaysOnTop is the part of a desktop window that keeps it above the
// others. Fyne's GLFW driver has it (desktop.Window, since 2.8), as GLFW's
// floating hint: _NET_WM_STATE_ABOVE on X11. Wayland's xdg-shell has no
// such request, so there it does nothing and focus and the notification
// are what is left. The test driver's windows do not have it, which is why
// it is asked for through this rather than the whole desktop.Window.
type alwaysOnTop interface {
	RequestAlwaysOnTop()
}

// popupTitle names a popup after its request.
func popupTitle(title string) string {
	return desktop.TrayTitle + " — " + title
}

// popup is the window one request is answered in. Use it on the UI
// goroutine.
type popup struct {
	u   *UI
	id  string
	win fyne.Window

	view *answerView
	// closed says the window is gone and the queue has been told, which
	// happens once whatever closed it.
	closed bool
	// content is what the window shows, under its tip layer.
	content *fyne.Container
	// hideFirst says the window is a real one, on GLFW, and is hidden
	// before it is destroyed (see closeWindow). The test driver's windows
	// close at once.
	hideFirst bool
	// lingering says the answer was taken and the window is saying so
	// before it goes; the request leaving the queue meanwhile does not cut
	// it short.
	lingering bool
	// placed says the window has been centred at the size of its card,
	// which happens once: growing it later leaves it where it is.
	placed bool
	// wanted is the height fit last asked for and fitScale the canvas scale
	// it asked at; the window being laid out shorter than that, or at
	// another scale, sends it back to fit (checkFit).
	wanted   float32
	fitScale float32
	// refitQueued says a correction is on its way; corrections counts them
	// since wanted or the scale last changed.
	refitQueued bool
	corrections int
}

// maxFitCorrections is how many times a popup asks again for the height it
// wanted at one scale. A window manager that will not give it, or a person
// who dragged the window shorter, wins after that.
const maxFitCorrections = 3

// answeredLinger is how long a popup says what was decided before it goes:
// long enough to read "Approved once" with the eye already moving away, and
// short enough that the next request is not kept waiting behind it.
const answeredLinger = 900 * time.Millisecond

// keyReleaseGrace is how long a closed popup stays hidden before its window
// is destroyed. It only has to outlast the
// compositor's keyboard leave for the hidden surface, which is one round
// trip; a second is generous and nobody sees it.
const keyReleaseGrace = time.Second

// OpenPopup implements desktop.Popups: a window for the request, loaded off
// the UI goroutine and drawn on it.
//
// The queue calls it with its lock held, so it hands the work over and
// returns.
func (u *UI) OpenPopup(req *bridge.PendingRequest) {
	title := "A request is waiting"
	if req.Request != nil {
		title = req.Request.Prompt.Title
	}

	u.do(func() {
		u.openPopup(req.ID, title)
	})
}

// openPopup puts the window up. Call it on the UI goroutine.
func (u *UI) openPopup(id, title string) {
	// The queue puts one up at a time; one still here was closed by the
	// queue's own accounting and not ours, and goes the same way.
	if u.popup != nil {
		u.popup.dismiss()
	}

	w := u.newWindow(popupTitle(title))
	w.Resize(fyne.NewSize(popupWidth, popupMinHeight))
	// Best effort: a Wayland compositor places windows itself.
	w.CenterOnScreen()

	if top, ok := w.(alwaysOnTop); ok {
		top.RequestAlwaysOnTop()
	}

	p := &popup{u: u, id: id, win: w}

	// Closing the window is a refusal, and so is Escape (decision AA):
	// anything else would mean a stray click could approve.
	w.SetCloseIntercept(p.dismiss)
	w.Canvas().SetOnTypedKey(func(ev *fyne.KeyEvent) {
		if ev.Name == fyne.KeyEscape {
			p.dismiss()
		}
	})

	_, p.hideFirst = w.Canvas().(fynedesktop.Canvas)

	p.content = container.NewStack(kit.Pad(24, 24, kit.PageMargin, kit.PageMargin, kit.Muted("Reading the request…")))
	w.SetContent(kit.WithTips(w, newLaidOut(p.content, p.checkFit)))

	u.popup = p

	w.Show()
	w.RequestFocus()

	// The popup is the notice. It used to be doubled by a system
	// notification whenever the main window was not in front, which is
	// nearly always while a popup is up, so every request arrived twice.

	u.Go(p.load)
}

// ClosePopup implements desktop.Popups: the request left, answered
// somewhere else or abandoned. The window closes, and closing it is what
// tells the queue. A popup that is already gone told it already.
func (u *UI) ClosePopup(id string) {
	u.do(func() {
		if u.popup != nil && u.popup.id == id && !u.popup.lingering {
			u.popup.dismiss()
		}
	})
}

// load reads the request off the UI goroutine and draws it on it.
func (p *popup) load() {
	view, err := p.u.host.API().Request(p.id)

	p.u.do(func() {
		p.draw(view, err)
	})
}

// draw is the card and its footer, or why there is none.
func (p *popup) draw(view bridge.RequestView, err error) {
	if p.closed {
		return
	}

	switch {
	case errors.Is(err, bridge.ErrNoSuchRequest):
		// Settled before it could be drawn: there is nothing to ask.
		p.dismiss()

		return
	case err != nil:
		closeButton := kit.NewButton("Close", kit.ButtonSecondary, p.dismiss)

		p.setContent(kit.Pad(24, 24, kit.PageMargin, kit.PageMargin, container.NewVBox(
			kit.Wrapped(sentence("the request could not be read: "+err.Error())+
				" Closing this window denies it."),
			container.NewHBox(closeButton))))

		return
	}

	p.view = newAnswerView(p.u, desktop.CardOf(view), p.dismiss, p.answered)
	p.view.canvas = p.win.Canvas()
	p.view.onFit = func() {
		// Seen while the canvas lays out; the window is resized after.
		p.u.Go(func() {
			p.u.do(p.fit)
		})
	}

	p.setContent(p.view.obj)
	p.fit()
	p.win.Canvas().Focus(p.view.focus)
}

// answered is the instance taking the answer, or refusing it because it
// was settled elsewhere. Either way the popup has served its purpose: one
// that was answered says what it decided for a moment first.
func (p *popup) answered(body bridge.AnswerBody, err error) {
	if err == nil {
		p.lingering = true
		p.view.showAnswered(body)

		p.u.Go(func() {
			select {
			case <-time.After(answeredLinger):
			case <-p.u.ctx.Done():
			}

			p.u.do(p.dismiss)
		})

		return
	}

	p.dismiss()

	if !errors.Is(err, bridge.ErrNoSuchRequest) {
		return
	}

	// The toast hands itself to the UI goroutine, so it is said from
	// off it.
	p.u.Go(func() {
		p.u.toast(answeredElsewhere)

		if !p.u.shown.Load() {
			p.u.Notify("Ladulås", answeredElsewhere)
		}
	})
}

// dismiss takes the popup down, however it is going: the window's close
// button, Escape, an answer, or the request leaving. The queue is told off
// the UI goroutine, and its Closed denies with desktop.ClosedWithoutAnswer
// — which lands on nothing for a request that was answered — and opens the
// next one.
func (p *popup) dismiss() {
	if p.closed {
		return
	}

	p.closed = true
	kit.DropTips(p.win)
	p.closeWindow()

	if p.u.popup == p {
		p.u.popup = nil
	}

	p.u.Go(func() {
		p.u.host.Queue().Closed(p.id)
	})
}

// setContent shows obj in the popup's window. Call it on the UI goroutine.
func (p *popup) setContent(obj fyne.CanvasObject) {
	p.content.Objects = []fyne.CanvasObject{obj}
	p.content.Refresh()

	if p.view == nil {
		p.fit()
	}
}

// fit makes the window as tall as what it shows, within the popup's
// limits, and centres it the first time it has a card. Call it on the UI
// goroutine.
func (p *popup) fit() {
	if p.closed {
		return
	}

	natural := p.content.MinSize().Height
	if p.view != nil {
		natural = p.view.natural()
	}

	// A padded window keeps the theme's padding round its content.
	if p.win.Padded() {
		natural += 2 * theme.Padding()
	}

	h := fitHeight(natural, popupMinHeight, popupHeight)

	if sc := p.win.Canvas().Scale(); h != p.wanted || sc != p.fitScale {
		p.wanted, p.fitScale, p.corrections = h, sc, 0
	}

	if cur := p.win.Canvas().Size(); cur.Height < h-0.5 || cur.Height > h+0.5 {
		p.win.Resize(fyne.NewSize(popupWidth, h))
	}

	if p.view != nil && !p.placed {
		p.placed = true
		p.win.CenterOnScreen()
	}
}

// checkFit sends the popup back to fit when the window it was laid out in
// is shorter than fit asked for, or at another scale. Called by the layout,
// on the UI goroutine.
//
// The height is asked for in Fyne units, which the driver turns into
// pixels at the scale it knows then. On guppy the popups came up sized for
// one scale and were then drawn at another (2026-12-12): the window is
// created before it is on a monitor, the scale is detected again once it
// is, and a resize already queued at the old scale leaves the canvas
// shorter than the card. Nothing about the card changed, so the watch on
// its minimum size (fit.go) never fired. The layout is what sees it.
func (p *popup) checkFit() {
	if p.closed || p.wanted == 0 || p.refitQueued || p.corrections >= maxFitCorrections {
		return
	}

	c := p.win.Canvas()
	if c.Scale() == p.fitScale && c.Size().Height >= p.wanted-0.5 {
		return
	}

	p.refitQueued = true
	p.corrections++

	p.u.Go(func() {
		p.u.do(func() {
			p.refitQueued = false
			p.fit()
		})
	})
}

// closeWindow takes the popup's window down: hidden now, destroyed a moment
// later.
//
// GLFW's Wayland backend (3.4, as vendored by Fyne 2.8) arms its key-repeat
// timer on a key press and disarms it on the release or on keyboard leave.
// Destroying the focused window clears its keyboard focus without
// disarming the timer, and the release that follows is dropped because no
// window has the focus. So answering with Escape or Enter and destroying
// the window on that key-down left the timer armed, and when it fired it
// handed the key to no window at all: `_glfwInputKey: Assertion
// window != NULL failed`, and the application aborted.
//
// Hiding first unmaps the surface, the compositor sends keyboard leave to
// a window that still exists, and leave disarms the timer. The window is
// destroyed once that has had time to arrive. Every popup goes this way,
// not only one answered from the keyboard: Fyne hands a key to the focused
// widget rather than to the canvas, so the window cannot tell reliably
// whether a key is down, and a hidden window that lingers for a second
// costs nothing. The queue is told at once either way.
func (p *popup) closeWindow() {
	if !p.hideFirst {
		p.win.Close()

		return
	}

	win := p.win
	win.Hide()

	p.u.Go(func() {
		select {
		case <-time.After(keyReleaseGrace):
		case <-p.u.ctx.Done():
		}

		p.u.do(win.Close)
	})
}

// answerView is a card with its answer pinned under it: the popup's
// content, and the request page's. Use it on the UI goroutine.
type answerView struct {
	u     *UI
	id    string
	model desktop.AnswerModel
	cardM desktop.Card

	obj  fyne.CanvasObject
	card *cardView

	// stack holds the answer, or the rule being written over the request
	// in its place; answer is the card with its footer. canvas is the
	// canvas it is drawn on, whose key handling the rule borrows.
	stack  *fyne.Container
	answer fyne.CanvasObject
	canvas fyne.Canvas

	// approve is nil on a grant-only request (decision AO).
	approve *answerButton
	deny    *answerButton
	grant   *grantPicker
	// confirm is the tick an approval waits for, on a pairing.
	confirm *kit.Check
	message *widget.Label
	// hint is the line beside the buttons: what a pairing takes, or that
	// Enter came before the default had armed.
	hint *widget.Label
	// row is the footer's buttons, and done what replaces them once the
	// instance took the answer.
	row  *fyne.Container
	done *fyne.Container

	// arm is the card's arming (decision BT), and armed the buttons that
	// draw it.
	arm   *desktop.Arm
	armed []*answerButton

	// bodyMin is what scrolls, watched for its height, and foot the footer
	// under it: together they are how tall the answer wants to be.
	// onFit is told when that changes, or when the rule writer takes the
	// answer's place.
	bodyMin *fyne.Container
	foot    fyne.CanvasObject
	onFit   func()

	// focus is what has the keyboard: Approve, Deny when there is no
	// Approve, or the tick on a card that waits for one.
	focus fyne.Focusable

	answered func(bridge.AnswerBody, error)
}

// newAnswerView lays out a card and its footer. escape is what Escape does
// on the footer's controls, nil where it does nothing; answered is called
// on the UI goroutine once the instance took the answer or said the request
// was no longer waiting. Any other failure is said on the footer and the
// buttons come back.
func newAnswerView(u *UI, card desktop.Card, escape func(),
	answered func(bridge.AnswerBody, error),
) *answerView {
	model := card.Answer
	v := answerView{u: u, id: card.ID, model: model, cardM: card, answered: answered}

	// The card arms from the moment it is drawn, which is the moment it
	// can first be seen.
	v.arm = desktop.NewArm(model.Arm, u.now())

	v.deny = newAnswerButton(model.Deny, kit.ButtonDanger, func() {
		v.send(desktop.Deny)
	}, escape)
	v.deny.Key = "Esc"

	// The reach buttons approve, so they take the same guards Approve
	// does: no click in the first moment, no key before arming.
	v.grant = newGrantPicker(model, v.send, escape)
	if v.grant != nil {
		for _, b := range v.grant.options {
			answer := b.OnTapped
			b.OnTapped = v.clicked(answer)
			b.keyed = v.entered(answer)
		}
	}

	if model.Confirm != "" {
		v.confirm = kit.NewCheck(model.Confirm, func(on bool) {
			if v.approve != nil {
				setDisabled(v.approve, !on)
			}
		})
	}

	v.card = newCardView(u, card, cardOptions{
		fetch: true, writeRule: v.writeRule, confirm: v.confirm,
	})

	actions := []fyne.CanvasObject{v.deny}

	if model.Approve != "" {
		approve := func() {
			v.send(desktop.ApproveOnce)
		}

		v.approve = newAnswerButton(model.Approve, kit.ButtonPrimary, v.clicked(approve), escape)
		v.approve.keyed = v.entered(approve)

		// Enter gives the default answer, so the default carries the key
		// and the fill that says when it will. Pair carries neither:
		// Enter never pairs.
		if model.EnterAnswers {
			v.approve.Key = "↵"
			v.arming(v.approve)
		}

		if v.confirm != nil {
			v.approve.Disable()
		}

		actions = append(actions, v.approve)
	}

	switch {
	case model.Focus == desktop.FocusConfirm && v.confirm != nil:
		v.focus = v.confirm
	case model.Focus == desktop.FocusApprove && v.approve != nil:
		v.focus = v.approve
	default:
		v.focus = v.deny
	}

	v.message = kit.Wrapped("")
	v.message.Importance = widget.DangerImportance
	v.message.Hide()

	v.hint = kit.Muted(model.Hint)
	kit.ShowIf(v.hint, model.Hint != "")

	v.row = container.NewHBox(append([]fyne.CanvasObject{v.hint, layout.NewSpacer()}, actions...)...)
	v.done = container.NewHBox()
	v.done.Hide()

	footer := []fyne.CanvasObject{v.message, container.NewStack(v.row, v.done)}

	// "Approve for a while" is the last thing on the card rather than in
	// the footer: only the refusal has to be reachable without reading to
	// the end, and a promise is the answer that most wants the card read
	// first. On a grant-only request it is the approval (decision AO), and
	// its buttons are drawn as one.
	content := []fyne.CanvasObject{v.card.obj}

	if v.grant != nil {
		grant := []fyne.CanvasObject{v.grant.obj}

		// Decision X's note goes where the promise is made, as the line
		// under it, with the fuller account in its tip.
		if card.Trust != nil && card.Trust.Note != "" {
			trust := note(sentence(card.Trust.Note))

			if card.Trust.Detail != "" {
				grant = append(grant, container.NewBorder(nil, nil, nil,
					container.NewVBox(kit.Pad(kit.TextInset(), 0, 0, 0, kit.NewHint(card.Trust.Detail))), trust))
			} else {
				grant = append(grant, trust)
			}
		}

		content = append(content, kit.Pad(8, 0, 0, 0, container.NewVBox(grant...)))
	}

	v.bodyMin = newWatched(kit.Pad(20, 16, kit.PageMargin-4, kit.PageMargin-4,
		container.New(&gapVBox{gap: cardGap}, content...)), v.refit)
	body := container.NewVScroll(v.bodyMin)
	foot := container.NewVBox(widget.NewSeparator(),
		kit.Pad(6, 8, kit.PageMargin-12, kit.PageMargin-12, container.NewVBox(footer...)))
	v.foot = foot

	v.answer = container.NewBorder(nil, foot, nil, nil, body)
	v.stack = container.NewStack(v.answer)
	v.obj = v.stack

	for _, b := range v.armed {
		b.Arm(model.Arm)
	}

	return &v
}

// arming makes a button that approves draw the card's arming.
func (v *answerView) arming(b *answerButton) {
	b.SetArm(func() float32 {
		return float32(v.arm.Progress(v.u.now()))
	}, v.armedNow)

	v.armed = append(v.armed, b)
}

// armedNow is the default answer arming: the line about an early Enter
// has nothing left to say.
func (v *answerView) armedNow() {
	if v.model.Hint == "" {
		v.hint.Hide()
	}
}

// clicked is an approval by the pointer: held back for the first moment
// the card is up, when a click is more likely to have been aimed at
// whatever was there before it.
func (v *answerView) clicked(answer func()) func() {
	return func() {
		if !v.arm.Clickable(v.u.now()) {
			v.early()

			return
		}

		answer()
	}
}

// entered is an approval by Enter or Space going down: given only once the
// default has armed, and never on a card Enter does not answer.
func (v *answerView) entered(answer func()) func() {
	return func() {
		if !v.model.EnterAnswers || !v.arm.Armed(v.u.now()) {
			v.early()

			return
		}

		answer()
	}
}

// early is an approval that came too soon: the default shakes its head and
// the line beside it says why. Nothing restarts — the fill keeps going.
func (v *answerView) early() {
	if v.approve != nil {
		v.approve.Nudge()
	} else if v.grant != nil && len(v.grant.options) > 0 {
		v.grant.options[0].Nudge()
	}

	if v.model.Hint == "" {
		v.hint.SetText(desktop.EarlyEnterOf(v.arm.Span()))
		v.hint.Show()
	}
}

// rearm is the window getting the focus back from another application: the
// default arms again over desktop.RearmTime, since a key meant for the
// window that just lost the focus is the very thing arming is for.
func (v *answerView) rearm() {
	now := v.u.now()
	v.arm.Rearm(now)

	for _, b := range v.armed {
		b.Arm(v.arm.ArmedAt().Sub(now))
	}
}

// showAnswered is the footer saying what was decided, for the moment before
// the window goes.
func (v *answerView) showAnswered(body bridge.AnswerBody) {
	line := desktop.AnsweredLine(v.cardM, body)

	icon, fill, on := kit.IconCheck, theme.ColorNameSuccess, theme.ColorNameForegroundOnSuccess

	said := kit.Bold(line)
	said.Importance = widget.SuccessImportance

	if body.Decision != desktop.ApproveOnce.Decision {
		icon, fill, on = kit.IconCross, theme.ColorNameError, theme.ColorNameForegroundOnError
		said.Importance = widget.DangerImportance
	}

	badge := container.NewGridWrap(fyne.NewSquareSize(20), container.NewStack(
		kit.NewSurface(fill, "", 10), container.NewCenter(kit.NewIconView(icon, on, 13))))

	v.done.Objects = []fyne.CanvasObject{container.NewCenter(badge), said}
	v.row.Hide()
	v.done.Show()
	v.done.Refresh()
}

// writeRule puts the rule writer for the request in the card's place, in
// the same window: from a popup, a sheet on the main window would open
// under the popup, which stays on top. Leaving it, saved or not, brings the
// card back with the request still waiting. Use it on the UI goroutine.
func (v *answerView) writeRule(id string) {
	canvas := v.canvas
	if canvas == nil {
		v.u.openRuleSheet(id, nil)

		return
	}

	var host *inlineHost

	prev := canvas.OnTypedKey()

	leave := func() {
		if host == nil || host.closed {
			return
		}

		host.closed = true

		canvas.SetOnTypedKey(prev)
		v.stack.Objects = []fyne.CanvasObject{v.answer}
		v.stack.Refresh()
		v.refit()
		canvas.Focus(v.focus)
	}

	obj, keys, h := v.u.newInlineRule(id, leave)
	if obj == nil {
		return
	}

	host = h

	canvas.SetOnTypedKey(keys)
	v.stack.Objects = []fyne.CanvasObject{obj}
	v.stack.Refresh()
	v.refit()
	canvas.Unfocus()
}

// natural is how tall the answer wants to be: its card and footer, or the
// popup's whole height while the rule writer is in its place.
func (v *answerView) natural() float32 {
	if len(v.stack.Objects) == 0 || v.stack.Objects[0] != v.answer {
		return popupHeight
	}

	return v.bodyMin.MinSize().Height + v.foot.MinSize().Height
}

// refit tells whoever holds the answer that natural changed.
func (v *answerView) refit() {
	if v.onFit != nil {
		v.onFit()
	}
}

// send answers through the bridge (decision AK), off the UI goroutine.
func (v *answerView) send(body bridge.AnswerBody) {
	v.disable(true)
	v.message.Hide()

	v.u.Go(func() {
		err := v.u.host.API().Answer(v.id, body)

		v.u.do(func() {
			if err != nil && !errors.Is(err, bridge.ErrNoSuchRequest) {
				v.disable(false)
				v.message.SetText(sentence("the answer did not go through: " + err.Error()))
				v.message.Show()

				return
			}

			v.answered(body, err)
		})
	})
}

func (v *answerView) disable(on bool) {
	if v.approve != nil {
		setDisabled(v.approve, on)
	}

	setDisabled(v.deny, on)

	if v.grant != nil {
		v.grant.disable(on)
	}
}
