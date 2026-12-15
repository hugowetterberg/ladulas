package integration_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// desktopScreen stands in for the window internal/desktop drives: it records
// the popups it is asked for and reports each one closed the way a toolkit's
// close hook does.
type desktopScreen struct {
	desk   *desktop.Desktop
	popups chan *bridge.PendingRequest

	mu     sync.Mutex
	closed []string
}

func (s *desktopScreen) OpenPopup(req *bridge.PendingRequest) {
	s.popups <- req
}

func (s *desktopScreen) ClosePopup(id string) {
	s.mu.Lock()
	s.closed = append(s.closed, id)
	s.mu.Unlock()

	s.desk.Queue().Closed(id)
}

func (s *desktopScreen) ShowMain(desktop.Route) {}

func (s *desktopScreen) SetTray(desktop.Tray) {}

func (s *desktopScreen) Observed(desktop.Observed) {}

func (s *desktopScreen) Notify(string, string) {}

func (s *desktopScreen) gone() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.closed...)
}

// A request reaches internal/desktop's queue as a popup, and the answer the
// popup's button sends through the typed bridge client settles it — the path
// the Fyne shell's card will take, with nothing of a toolkit in it.
func TestTheDesktopAnswersThroughTheBridge(t *testing.T) {
	box := startPeerInstance(t, "desktop")

	screen := &desktopScreen{popups: make(chan *bridge.PendingRequest, 4)}

	desk, err := desktop.New(desktop.Options{
		Client: localapi.NewClient(box.control),
		Screen: screen,
	})
	if err != nil {
		t.Fatalf("build the desktop: %v", err)
	}

	screen.desk = desk

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})

	go func() {
		defer close(stopped)

		if err := desk.Run(ctx); err != nil {
			t.Errorf("run the desktop: %v", err)
		}
	}()

	t.Cleanup(func() {
		cancel()

		select {
		case <-stopped:
		case <-time.After(10 * time.Second):
			t.Error("the desktop did not stop")
		}
	})

	deadline := time.Now().Add(10 * time.Second)
	for !desk.Attached() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	if !desk.Attached() {
		t.Fatal("the desktop never attached to the instance")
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

	var popup *bridge.PendingRequest

	select {
	case popup = <-screen.popups:
	case err := <-failed:
		t.Fatalf("sign: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("no popup was opened for the request")
	}

	// The card the popup draws is composed from the bridge's view of it.
	view, err := desk.API().Request(popup.ID)
	if err != nil {
		t.Fatalf("read the request: %v", err)
	}

	card := desktop.CardOf(view)
	if card.Lead.What == "" || card.Body != "" {
		t.Errorf("the card: lead %+v, body %q", card.Lead, card.Body)
	}

	if err := desk.API().Answer(popup.ID, desktop.ApproveOnce); err != nil {
		t.Fatalf("answer through the bridge: %v", err)
	}

	select {
	case resp := <-signed:
		if !resp.GetApproved() {
			t.Fatalf("the request was not approved: %s", resp.GetReason())
		}
	case err := <-failed:
		t.Fatalf("sign: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("the signature never came back")
	}

	// Settled, the popup comes down and the queue is empty.
	deadline = time.Now().Add(10 * time.Second)
	for len(screen.gone()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	if gone := screen.gone(); len(gone) != 1 || gone[0] != popup.ID {
		t.Errorf("the popup was not taken down: %v", gone)
	}

	if waiting := desk.Queue().Waiting(); len(waiting) != 0 {
		t.Errorf("the queue still holds %v", waiting)
	}
}
