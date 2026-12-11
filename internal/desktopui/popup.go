package desktopui

import (
	"errors"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	fynedesktop "fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// Popups (decision AA): one window per request, one on screen at a time
// with the rest queued by desktop.Queue, and the answer pinned to the foot
// of the card so that refusing never means reading to the end first.

// A popup's size. It is a dialog's shape, tall enough for the four lead
// facts, a verdict and the footer without scrolling.
const (
	popupWidth  = 700
	popupHeight = 680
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
}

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
	w.Resize(fyne.NewSize(popupWidth, popupHeight))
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
	w.SetContent(kit.WithTips(w, p.content))

	u.popup = p

	w.Show()
	w.RequestFocus()

	// GNOME on Wayland refuses a window the focus it asks for, and a
	// window under others says nothing; a person who is somewhere else
	// is told.
	if !u.foreground.Load() {
		u.Go(func() {
			u.Notify("Ladulås — waiting for you", title)
		})
	}

	u.Go(p.load)
}

// ClosePopup implements desktop.Popups: the request left, answered
// somewhere else or abandoned. The window closes, and closing it is what
// tells the queue. A popup that is already gone told it already.
func (u *UI) ClosePopup(id string) {
	u.do(func() {
		if u.popup != nil && u.popup.id == id {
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
		closeButton := widget.NewButton("Close", p.dismiss)

		p.setContent(kit.Pad(24, 24, kit.PageMargin, kit.PageMargin, container.NewVBox(
			kit.Wrapped(sentence("the request could not be read: "+err.Error())+
				" Closing this window denies it."),
			container.NewHBox(closeButton))))

		return
	}

	p.view = newAnswerView(p.u, desktop.CardOf(view), p.dismiss, p.answered)
	p.view.canvas = p.win.Canvas()

	p.setContent(p.view.obj)
	p.win.Canvas().Focus(p.view.focus)
}

// answered is the instance taking the answer, or refusing it because it
// was settled elsewhere. Either way the popup has served its purpose.
func (p *popup) answered(_ bridge.AnswerBody, err error) {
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
	u  *UI
	id string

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
	message *widget.Label

	// focus is the button that has the keyboard: Approve, or Deny when
	// there is no Approve.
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
	v := answerView{u: u, id: card.ID, answered: answered}

	v.card = newCardView(u, card, cardOptions{fetch: true, writeRule: v.writeRule})

	model := card.Answer

	v.deny = newAnswerButton(model.Deny, func() {
		v.send(desktop.Deny)
	}, escape)
	v.deny.Importance = widget.DangerImportance

	v.grant = newGrantPicker(model, v.send, escape)

	var actions []fyne.CanvasObject

	// On a grant-only request the reach buttons are the approval, so they
	// sit where Approve would, beside Deny and coloured like an approval.
	// Decision X's note rides on the offer as a triangle: what a timed
	// promise takes on the requester's word, said where the promise is
	// made, in a tip rather than a paragraph in the card.
	var trustHint fyne.CanvasObject
	if card.Trust != nil && card.Trust.Note != "" {
		trustHint = container.NewCenter(kit.NewHint(card.Trust.Note))
	}

	if model.GrantOnly && v.grant != nil {
		for _, b := range v.grant.reach {
			actions = append(actions, b)
		}

		if trustHint != nil {
			actions = append(actions, trustHint)
		}
	}

	if model.Approve != "" {
		v.approve = newAnswerButton(model.Approve, func() {
			v.send(desktop.ApproveOnce)
		}, escape)
		v.approve.Importance = widget.HighImportance

		actions = append(actions, v.approve)
	}

	actions = append(actions, v.deny)

	v.focus = v.deny
	if model.Focus == desktop.FocusApprove && v.approve != nil {
		v.focus = v.approve
	}

	v.message = kit.Wrapped("")
	v.message.Importance = widget.DangerImportance
	v.message.Hide()

	footer := []fyne.CanvasObject{v.message, container.NewHBox(actions...)}

	if v.grant != nil {
		if !model.GrantOnly {
			reach := []fyne.CanvasObject{kit.Muted("Or approve for a while:")}
			for _, b := range v.grant.reach {
				reach = append(reach, b)
			}

			if trustHint != nil {
				reach = append(reach, trustHint)
			}

			footer = append(footer, container.NewHBox(reach...))
		}

		footer = append(footer, v.grant.picker)
	}

	body := container.NewVScroll(kit.Pad(16, 16, kit.PageMargin, kit.PageMargin, v.card.obj))
	foot := container.NewVBox(widget.NewSeparator(),
		kit.Pad(8, 12, kit.PageMargin, kit.PageMargin, container.NewVBox(footer...)))

	v.answer = container.NewBorder(nil, foot, nil, nil, body)
	v.stack = container.NewStack(v.answer)
	v.obj = v.stack

	return &v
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
	canvas.Unfocus()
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
