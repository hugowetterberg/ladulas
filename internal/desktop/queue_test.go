package desktop_test

import (
	"slices"
	"sync"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/pkg/approval"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// popups stands in for a toolkit: it records what was opened and closed,
// and closing a popup ends in Queue.Closed the way a window's close hook
// does.
type popups struct {
	queue *desktop.Queue

	mu     sync.Mutex
	opened []string
	closed []string
	denied map[string]string
}

func newQueue(t *testing.T) (*desktop.Queue, *popups, *int) {
	t.Helper()

	screen := &popups{denied: map[string]string{}}
	changes := 0

	screen.queue = desktop.NewQueue(desktop.QueueOptions{
		Popups: screen,
		Deny: func(id, reason string) {
			screen.mu.Lock()
			defer screen.mu.Unlock()

			screen.denied[id] = reason
		},
		Changed: func() {
			changes++
		},
	})

	return screen.queue, screen, &changes
}

func (p *popups) OpenPopup(req *bridge.PendingRequest) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.opened = append(p.opened, req.ID)
}

func (p *popups) ClosePopup(id string) {
	p.mu.Lock()
	p.closed = append(p.closed, id)
	p.mu.Unlock()

	p.queue.Closed(id)
}

func (p *popups) state() (opened, closed []string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	return slices.Clone(p.opened), slices.Clone(p.closed)
}

func (p *popups) deniedWith(id string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	reason, ok := p.denied[id]

	return reason, ok
}

func pending(id string) *bridge.PendingRequest {
	return &bridge.PendingRequest{
		ID:      id,
		Request: &approval.Request{Prompt: approval.Prompt{Title: "title " + id}},
	}
}

func TestQueueShowsOneAtATimeInOrder(t *testing.T) {
	queue, screen, _ := newQueue(t)

	if queue.Present(pending("a")) {
		t.Error("the first request was queued behind nothing")
	}

	if !queue.Present(pending("b")) || !queue.Present(pending("c")) {
		t.Error("a request behind the one on screen was not queued")
	}

	if opened, _ := screen.state(); !slices.Equal(opened, []string{"a"}) {
		t.Fatalf("more than one popup opened: %v", opened)
	}

	want := []desktop.Waiting{
		{ID: "a", Title: "title a"}, {ID: "b", Title: "title b"}, {ID: "c", Title: "title c"},
	}
	if got := queue.Waiting(); !slices.Equal(got, want) {
		t.Errorf("waiting: %v", got)
	}

	// Closing the one in front opens the next, in arrival order.
	queue.Closed("a")
	queue.Closed("b")

	if opened, _ := screen.state(); !slices.Equal(opened, []string{"a", "b", "c"}) {
		t.Errorf("opened: %v", opened)
	}

	if queue.Showing() != "c" {
		t.Errorf("showing %q", queue.Showing())
	}
}

func TestQueueClosingDenies(t *testing.T) {
	queue, screen, _ := newQueue(t)

	queue.Present(pending("a"))
	queue.Closed("a")

	reason, denied := screen.deniedWith("a")
	if !denied || reason != desktop.ClosedWithoutAnswer {
		t.Errorf("a popup closed without an answer was not denied: %q", reason)
	}

	if reason != "the prompt was closed without answering" {
		t.Errorf("the reason changed: %q", reason)
	}

	if queue.Showing() != "" {
		t.Errorf("still showing %q", queue.Showing())
	}

	// A close for something that is not on screen moves nothing.
	queue.Present(pending("b"))
	queue.Closed("stray")

	if queue.Showing() != "b" {
		t.Errorf("a stray close moved the queue: %q", queue.Showing())
	}
}

func TestQueueDismiss(t *testing.T) {
	queue, screen, changes := newQueue(t)

	queue.Present(pending("a"))
	queue.Present(pending("b"))
	queue.Present(pending("c"))

	before := *changes

	// One that never got its turn leaves without a window coming down.
	queue.Dismiss("b")

	if _, closed := screen.state(); len(closed) != 0 {
		t.Errorf("dismissing a waiting request closed a popup: %v", closed)
	}

	if *changes == before {
		t.Error("dismissing a waiting request was not reported as a change")
	}

	// The one on screen is closed, and the close starts the next.
	queue.Dismiss("a")

	opened, closed := screen.state()
	if !slices.Equal(closed, []string{"a"}) || !slices.Equal(opened, []string{"a", "c"}) {
		t.Errorf("opened %v, closed %v", opened, closed)
	}

	// Something the queue never held is nothing to do.
	queue.Dismiss("unknown")

	if _, closed := screen.state(); len(closed) != 1 {
		t.Errorf("an unknown dismissal closed something: %v", closed)
	}
}

func TestQueueOpensNothingWhileQuitting(t *testing.T) {
	queue, screen, _ := newQueue(t)

	queue.Present(pending("a"))
	queue.Present(pending("b"))
	queue.Quit()

	if !queue.Quitting() {
		t.Error("the queue does not know it is quitting")
	}

	queue.Closed("a")

	if !queue.Present(pending("c")) {
		t.Error("a request arriving while quitting was not held back")
	}

	if opened, _ := screen.state(); !slices.Equal(opened, []string{"a"}) {
		t.Errorf("a popup opened while quitting: %v", opened)
	}
}

func TestPresenter(t *testing.T) {
	queue, screen, _ := newQueue(t)

	var queued int

	var announced []bridge.ActivityView

	presenter := desktop.NewPresenter(queue, desktop.PresenterOptions{
		Queued: func() {
			queued++
		},
		Announced: func(activity bridge.ActivityView) {
			announced = append(announced, activity)
		},
	})

	presenter.Present(pending("a"))
	presenter.Present(pending("b"))

	if queued != 1 {
		t.Errorf("the tray heard of %d queued requests, want 1", queued)
	}

	presenter.Dismiss("a")

	if opened, _ := screen.state(); !slices.Equal(opened, []string{"a", "b"}) {
		t.Errorf("opened: %v", opened)
	}

	presenter.Announce(bridge.ActivityView{Title: "Sign a commit", Outcome: "approved"})

	if len(announced) != 1 {
		t.Errorf("announced %v", announced)
	}

	// A presenter with no hooks is still a presenter.
	bare := desktop.NewPresenter(queue, desktop.PresenterOptions{})
	bare.Present(pending("c"))
	bare.Announce(bridge.ActivityView{})
}

func TestQueueHoldsPopupsBack(t *testing.T) {
	queue, screen, _ := newQueue(t)

	queue.Hold(true)
	queue.Present(pending("a"))
	queue.Present(pending("b"))

	if len(screen.opened) != 0 {
		t.Fatalf("opened %v while held", screen.opened)
	}

	if got := len(queue.Waiting()); got != 2 {
		t.Fatalf("%d waiting while held, want 2", got)
	}

	queue.Dismiss("a")
	queue.Hold(false)

	if !slices.Equal(screen.opened, []string{"b"}) {
		t.Fatalf("opened %v after the hold, want [b]", screen.opened)
	}

	if len(screen.denied) != 0 {
		t.Fatalf("held requests were refused: %v", screen.denied)
	}
}
