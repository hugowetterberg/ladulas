package desktopui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// Activity: what was decided lately, and one decision opened again (§18).

// activityPage lists the recent decisions, each opening the card it was
// made on when the log has it. The poll redraws it when the list changes,
// so it holds no text field (decision AF). Call it on the UI goroutine.
func (u *UI) activityPage(in bridge.InstanceView) fyne.CanvasObject {
	if len(in.Recent) == 0 {
		return page(kit.Heading("Activity"), kit.Section("Recent decisions",
			"Nothing has been decided yet. Every request answered here, on a "+
				"paired machine or by a grant is listed, with the card it was "+
				"answered on."))
	}

	rows := make([]fyne.CanvasObject, 0, len(in.Recent))

	for _, item := range in.Recent {
		var title fyne.CanvasObject = kit.Bold(item.Title)

		// A row the log has not been told about yet, or on a host that
		// keeps no log, has nothing to open.
		if item.ID != "" {
			route := desktop.Route{Name: desktop.RouteActivity, ID: item.ID}

			title = kit.NewTapLabel(item.Title, fyne.TextStyle{Bold: true}, func() {
				u.navigate(route)
			})
		}

		rows = append(rows, kit.Row([]fyne.CanvasObject{title, kit.Muted(item.When)},
			kit.NewPill(item.Outcome)))
	}

	return page(kit.Heading("Activity"),
		kit.Section(titled("Recent decisions", len(in.Recent)), "", rows...))
}

// decisionPage is one decision out of the log: the card as it stood, what
// was done about it, and the text the log recorded as shown. It has no
// buttons, and it is never repainted (desktop.Live): it is a record, and a
// record that moves under the reader is not one. Call it on the UI
// goroutine.
func (u *UI) decisionPage(id string) fyne.CanvasObject {
	holder := container.NewStack(page(kit.Muted("Reading the log…")))

	u.Go(func() {
		detail, err := u.host.API().Activity(id)

		u.do(func() {
			// The reader went somewhere else while the log was read.
			if u.page != holder {
				return
			}

			holder.Objects = []fyne.CanvasObject{u.decisionBody(detail, err)}
			holder.Refresh()
		})
	})

	return holder
}

func (u *UI) decisionBody(detail bridge.ActivityDetailView, err error) fyne.CanvasObject {
	back := kit.Hyperlink("Activity", func() {
		u.navigate(desktop.Route{Name: desktop.RouteActivity})
	})

	if err != nil {
		return page(container.NewHBox(back), kit.Heading("A decision"),
			kit.Wrapped(sentence("this decision could not be opened: "+err.Error())))
	}

	// The request is no longer waiting, so the diff in it offers no fetch.
	card := newCardView(u, desktop.CardOf(detail.Request), cardOptions{})

	parts := []fyne.CanvasObject{
		container.NewHBox(back),
		card.obj,
		kit.Subheading("Decision"),
		factGrid(desktop.DecisionOf(detail)),
	}

	// The log's own line, under the card that says the same things better:
	// it is the text this instance committed to having put on screen.
	if detail.Prompt != "" {
		parts = append(parts, kit.Subheading("What the log recorded"),
			kit.Framed(kit.Pad(4, 4, 8, 8, selectableText(detail.Prompt, true))))
	}

	return page(parts...)
}
