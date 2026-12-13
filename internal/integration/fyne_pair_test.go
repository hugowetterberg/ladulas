package integration_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// Two real daemons pair through the Fyne shell's Add a machine page, on the
// test driver with no display: the question answered on the page, the full
// code taken off it with Copy, the other machine dialling with it, and the
// confirmation answered in the popup it raises here. It is the path a person
// takes at the desk, from the page to a peer written down on both sides.
func TestTheFynePagePairsTwoDaemons(t *testing.T) {
	desk := startPeerInstance(t, "fyne-desk")
	joiner := startPeerInstance(t, "laptop")

	a := test.NewTempApp(t)

	var mu sync.Mutex

	onUI := func(f func()) {
		mu.Lock()
		defer mu.Unlock()

		f()
	}

	ctx, cancel := context.WithCancel(context.Background())

	u, err := desktopui.Start(ctx, a, desktopui.Options{
		SyncSocket: "off",
		Client:     localapi.NewClient(desk.control),
		Do:         onUI,
	})
	if err != nil {
		t.Fatalf("start the shell: %v", err)
	}

	t.Cleanup(func() {
		cancel()
		u.Wait()
	})

	// The test driver never runs the app's loop, so its start is said
	// here: until it is, the shell shows no window.
	lifecycle, ok := a.Lifecycle().(interface{ OnStarted() func() })
	if !ok {
		t.Fatal("the test driver's lifecycle cannot be started")
	}

	if started := lifecycle.OnStarted(); started != nil {
		started()
	}

	u.ShowMain(desktop.Route{Name: desktop.RoutePair})

	tapButton(t, onUI, u.Window, "This is an agent machine")
	tapButton(t, onUI, u.Window, "Show a PIN")
	tapButton(t, onUI, u.Window, "Copy")

	full := a.Clipboard().Content()

	code, err := trust.DecodeCode(full)
	if err != nil {
		t.Fatalf("decode the code the page copied (%q): %v", full, err)
	}

	pairCtx, cancelPair := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelPair()

	pending, err := joiner.app.Peer().PairWith(pairCtx, "", code)
	if err != nil {
		t.Fatalf("join with the code the page showed: %v", err)
	}

	if pending.GetMayApprove() || !pending.GetMayRequest() {
		t.Errorf("the joining side recorded approve=%v request=%v",
			pending.GetMayApprove(), pending.GetMayRequest())
	}

	answerPending(t, pairCtx, joiner, desk.app.Vault().Identity().Fingerprint())

	// The confirmation arrives here as a popup, with the focus on the
	// tick saying the fingerprints match: a pairing is agreed to by
	// ticking it and clicking Pair, never by Enter (decision BT).
	var popup fyne.Window

	waitFor(t, "the pairing popup", func() bool {
		onUI(func() {
			for _, w := range a.Driver().AllWindows() {
				if strings.HasPrefix(w.Title(), "Ladulås — ") && w.Canvas().Focused() != nil {
					popup = w
				}
			}
		})

		return popup != nil
	})

	onUI(func() {
		popup.Canvas().Focused().TypedRune(' ')
	})

	// A click in the first moment the card is up is not taken.
	time.Sleep(desktop.ClickGuard)
	tapButton(t, onUI, popup, "Pair")

	joined := joiner.app.Vault().Identity().Fingerprint()

	waitFor(t, "the desk pairs", func() bool {
		_, ok := desk.app.Vault().Peer(joined)

		return ok
	})

	record, _ := desk.app.Vault().Peer(joined)
	if !record.GetMayApprove() || record.GetMayRequest() {
		t.Errorf("the desk recorded approve=%v request=%v, want the intent chosen on the page",
			record.GetMayApprove(), record.GetMayRequest())
	}
}

// tapButton waits for a button to be on the window and enabled, and taps it.
func tapButton(t *testing.T, onUI func(func()), w fyne.Window, text string) {
	t.Helper()

	var found *widget.Button

	waitFor(t, "the button "+text, func() bool {
		onUI(func() {
			found = findButton(w.Canvas().Content(), text)
		})

		if found == nil {
			return false
		}

		var disabled bool

		onUI(func() {
			disabled = found.Disabled()
		})

		return !disabled
	})

	onUI(func() {
		test.Tap(found)
	})
}

func findButton(o fyne.CanvasObject, text string) *widget.Button {
	switch c := o.(type) {
	case *widget.Button:
		if c.Text == text && c.Visible() {
			return c
		}
	case *fyne.Container:
		if !c.Visible() {
			return nil
		}

		for _, child := range c.Objects {
			if b := findButton(child, text); b != nil {
				return b
			}
		}
	case *container.Scroll:
		return findButton(c.Content, text)
	case interface{ Base() *widget.Button }:
		// The kit's buttons, and the popup's, which embed one.
		if b := c.Base(); b.Text == text && b.Visible() {
			return b
		}
	case fyne.Widget:
		// Any other widget — the kit's sections and cards are widgets now,
		// not containers — is looked inside through what it draws.
		if !c.Visible() {
			return nil
		}

		for _, child := range test.WidgetRenderer(c).Objects() {
			if b := findButton(child, text); b != nil {
				return b
			}
		}
	}

	return nil
}
