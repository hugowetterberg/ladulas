package desktopui

import (
	"errors"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// notWaiting is the request page's title once the request has left.
const notWaiting = "Not waiting any more"

// requestPage is one waiting request answered in the pane: the popup's card
// and footer, where a row on Home, an attention item on the tray, and a
// popup closed by accident all lead (decision AA).
//
// It owns what it fetched, so the poll never repaints it (desktop.Live);
// what the poll does tell it is that the request stopped waiting, and then
// it says so rather than offering buttons that would be refused. Use it on
// the UI goroutine.
type requestPage struct {
	u  *UI
	id string

	obj  *fyne.Container
	view *answerView

	// seen says a reading listed the request as waiting, which is what
	// makes a later reading that does not list it news. A reading from
	// before it arrived says nothing.
	seen    bool
	settled bool
}

func (u *UI) newRequestPage(id string) *requestPage {
	p := requestPage{u: u, id: id}

	p.obj = container.NewStack(page(kit.Muted("Reading the request…")))

	u.Go(p.load)

	return &p
}

// load reads the request off the UI goroutine.
func (p *requestPage) load() {
	view, err := p.u.host.API().Request(p.id)

	p.u.do(func() {
		p.draw(view, err)
	})
}

func (p *requestPage) draw(view bridge.RequestView, err error) {
	if p.settled || p.u.req != p {
		return
	}

	switch {
	case errors.Is(err, bridge.ErrNoSuchRequest):
		p.settle()

		return
	case err != nil:
		p.set(page(kit.Heading("A request"),
			kit.Wrapped(sentence("the request could not be read: "+err.Error()))))

		return
	}

	p.view = newAnswerView(p.u, desktop.CardOf(view), nil, p.answered)
	p.view.canvas = p.u.Window.Canvas()
	p.set(p.view.obj)
}

// answered is the instance taking the answer, or saying it had already been
// settled. The window goes Home with the outcome in a toast, as the viewer
// said it in place.
func (p *requestPage) answered(body bridge.AnswerBody, err error) {
	if errors.Is(err, bridge.ErrNoSuchRequest) {
		p.settle()
		p.u.Go(func() {
			p.u.toast(answeredElsewhere)
		})

		return
	}

	said := "Approved."
	if body.Decision != desktop.ApproveOnce.Decision {
		said = "Denied."
	}

	if p.u.req == p {
		p.u.navigate(desktop.Home)
	}

	// The toast hands itself to the UI goroutine, so it is said from off
	// it, with the reading that takes the request off Home.
	p.u.Go(func() {
		p.u.toast(said)
		p.u.pollNow()
	})
}

// observe is a reading's list of what is waiting.
func (p *requestPage) observe(pending []bridge.PendingView) {
	for _, item := range pending {
		if item.ID == p.id {
			p.seen = true

			return
		}
	}

	if p.seen {
		p.settle()
	}
}

// settle is the request gone: answered elsewhere, withdrawn, or timed out.
func (p *requestPage) settle() {
	if p.settled {
		return
	}

	p.settled = true

	p.set(page(
		kit.Heading(notWaiting),
		kit.Wrapped("This request was answered, withdrawn by the machine that "+
			"asked, or timed out. What was decided is under Activity."),
		container.NewHBox(
			kit.Hyperlink("Activity", func() {
				p.u.navigate(desktop.Route{Name: desktop.RouteActivity})
			}),
			kit.Hyperlink("Home", func() {
				p.u.navigate(desktop.Home)
			})),
	))
}

func (p *requestPage) set(obj fyne.CanvasObject) {
	p.obj.Objects = []fyne.CanvasObject{obj}
	p.obj.Refresh()
}
