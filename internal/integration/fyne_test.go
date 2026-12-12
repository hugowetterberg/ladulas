package integration_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	fynedesktop "fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/test"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// A real daemon's request opens as a Fyne popup — on the test driver, with
// no display — and pressing Enter on it, where the focus is on Approve,
// gets the requester its signature. It is the whole path the window takes:
// the front end attached to the control socket, desktop.Queue, the card
// composed by desktop.CardOf and drawn by desktopui, and the answer through
// the bridge.
func TestTheFynePopupApproves(t *testing.T) {
	box := startPeerInstance(t, "fyne")

	a := test.NewTempApp(t)

	// The test driver runs fyne.Do on whichever goroutine calls it, so
	// everything that touches the window goes through one lock, the
	// shell's work and the test's alike.
	var mu sync.Mutex

	onUI := func(f func()) {
		mu.Lock()
		defer mu.Unlock()

		f()
	}

	ctx, cancel := context.WithCancel(context.Background())

	u, err := desktopui.Start(ctx, a, desktopui.Options{
		SyncSocket: "off",
		Client:     localapi.NewClient(box.control),
		Do:         onUI,
	})
	if err != nil {
		t.Fatalf("start the shell: %v", err)
	}

	t.Cleanup(func() {
		cancel()
		u.Wait()
	})

	// The request has to find the window attached, or it is denied for
	// want of an approver before there is a popup to draw: under a loaded
	// test run the stream came up a second after the request went in.
	attachDeadline := time.Now().Add(10 * time.Second)

	for box.app.Engine().Away() {
		if time.Now().After(attachDeadline) {
			t.Fatal("the shell never attached to the daemon")
		}

		time.Sleep(20 * time.Millisecond)
	}

	signed := make(chan *ladulasv1.SignPayloadResponse, 1)
	failed := make(chan error, 1)

	go func() {
		signCtx, cancelSign := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancelSign()

		resp, err := localapi.NewClient(box.control).SignPayload(signCtx,
			&ladulasv1.SignPayloadRequest{
				PublicKey: box.app.Vault().KeyRefs()[0].GetPublicKey(),
				Payload:   []byte(desktopCommit),
				Namespace: "git",
				Timeout:   durationpb.New(20 * time.Second),
				GitContext: &ladulasv1.GitContext{
					RepositoryPath: "/home/hugo/Projects/ladulas",
					Branch:         "main",
					Operation:      "commit",
				},
			})
		if err != nil {
			failed <- err

			return
		}

		signed <- resp
	}()

	// The popup is the window titled for the request, and its card is
	// drawn once the focus is on a button in it.
	var popup fyne.Window

	deadline := time.Now().Add(20 * time.Second)

	for popup == nil {
		if time.Now().After(deadline) {
			t.Fatal("no popup was drawn for the request")
		}

		select {
		case err := <-failed:
			t.Fatalf("sign: %v", err)
		default:
		}

		onUI(func() {
			for _, w := range a.Driver().AllWindows() {
				if strings.HasPrefix(w.Title(), "Ladulås — ") && w.Canvas().Focused() != nil {
					popup = w
				}
			}
		})

		time.Sleep(10 * time.Millisecond)
	}

	// Enter answers once the default has armed, and only as a key going
	// down (decision BT): the driver sends KeyDown and then TypedKey for a
	// press, and only TypedKey for a repeat.
	time.Sleep(desktop.ArmTimeWarned)

	onUI(func() {
		focused := popup.Canvas().Focused()

		if keyable, ok := focused.(fynedesktop.Keyable); ok {
			keyable.KeyDown(&fyne.KeyEvent{Name: fyne.KeyReturn})
		}

		focused.TypedKey(&fyne.KeyEvent{Name: fyne.KeyReturn})
	})

	select {
	case resp := <-signed:
		if !resp.GetApproved() {
			t.Fatalf("the request was not approved: %s", resp.GetReason())
		}

		if resp.GetArmoredSignature() == "" {
			t.Error("approved, with no signature")
		}
	case err := <-failed:
		t.Fatalf("sign: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("the signature never came back")
	}

	// Answered, the popup comes down.
	deadline = time.Now().Add(10 * time.Second)

	for {
		var open bool

		onUI(func() {
			for _, w := range a.Driver().AllWindows() {
				if strings.HasPrefix(w.Title(), "Ladulås — ") {
					open = true
				}
			}
		})

		if !open {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("the popup stayed up after the answer")
		}

		time.Sleep(10 * time.Millisecond)
	}
}
