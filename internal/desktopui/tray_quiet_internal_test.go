package desktopui

import (
	"testing"
	"time"

	"fyne.io/fyne/v2"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

func TestTheTrayOffersDoNotDisturb(t *testing.T) {
	u, _, onUI := newUI(t, bridge.Options{})

	labels := func(items []*fyne.MenuItem) []string {
		var out []string

		for _, item := range items {
			out = append(out, item.Label)
		}

		return out
	}

	off := read(onUI, func() []*fyne.MenuItem {
		return u.quietItems(desktop.Quiet{})
	})

	if len(off) != 1 || off[0].ChildMenu == nil || len(off[0].ChildMenu.Items) != len(desktop.QuietSpans) {
		t.Fatalf("while off the menu has %v", labels(off))
	}

	on := read(onUI, func() []*fyne.MenuItem {
		return u.quietItems(desktop.Quiet{On: true, Until: time.Now().Add(time.Hour)})
	})

	if len(on) != 2 || !on[0].Disabled || on[1].Label != "Turn off do not disturb" {
		t.Fatalf("while on the menu has %v", labels(on))
	}
}
