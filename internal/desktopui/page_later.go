package desktopui

import (
	"fyne.io/fyne/v2"

	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// The pages later phases build. Each says what it will hold and what does
// the job meanwhile, rather than being drawn half-built: a half-built page
// is one somebody trusts to be the whole of what there is.

// notYet is what every page not built yet says.
const notYet = "Not yet in this build."

// laterPage is a page a later phase builds.
func laterPage(title, holds, meanwhile string) fyne.CanvasObject {
	return page(
		kit.Heading(title),
		kit.Section(notYet, holds+" "+meanwhile),
	)
}

// requestPage is a request that is waiting, until phase 5 draws its card.
// It is where a row on Home, an attention item on the tray and an arriving
// request all bring the window, so that the request is at least visible.
func requestPage(in bridge.InstanceView, id string) fyne.CanvasObject {
	title := "A request"
	subject := ""
	waiting := false

	for _, item := range in.Pending {
		if item.ID != id {
			continue
		}

		title = item.Title
		subject = item.Subject
		waiting = true
	}

	words := "Answering a request in this window comes with the popups, " +
		"in a later build; until then this build cannot answer it. It " +
		"waits for a paired approver, or for its timeout."
	if !waiting {
		words = "This request is no longer waiting."
	}

	sections := []fyne.CanvasObject{kit.Heading(title)}

	if subject != "" {
		sections = append(sections, kit.Muted(subject))
	}

	return page(append(sections, kit.Section(notYet, words))...)
}

// peerName is a paired machine's name, for its page's title.
func peerName(in bridge.InstanceView, fingerprint string) string {
	for _, peer := range in.Peers {
		if peer.Fingerprint == fingerprint {
			return peer.Name
		}
	}

	return "A paired machine"
}
