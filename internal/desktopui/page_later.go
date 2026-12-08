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

// peerName is a paired machine's name, for its page's title.
func peerName(in bridge.InstanceView, fingerprint string) string {
	for _, peer := range in.Peers {
		if peer.Fingerprint == fingerprint {
			return peer.Name
		}
	}

	return "A paired machine"
}
