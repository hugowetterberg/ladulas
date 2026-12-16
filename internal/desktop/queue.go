package desktop

import (
	"slices"
	"sync"

	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// ClosedWithoutAnswer is the reason a popup closed without an answer is
// denied with. Anything other than a refusal would mean a stray click could
// approve; by the time a window that has been answered closes, the request
// has left the pending set and the refusal lands on nothing, which is what
// makes closing that one harmless.
const ClosedWithoutAnswer = "the prompt was closed without answering"

// Waiting is one request the queue holds, as the tray and Home list it.
type Waiting struct {
	ID    string
	Title string
}

// QueueOptions configure a queue.
type QueueOptions struct {
	// Popups is what puts a request on screen. Required.
	Popups Popups
	// Deny refuses a request, with a reason for the audit log. Required; a
	// bridge.Session's Deny everywhere but in tests.
	Deny func(id, reason string)
	// Changed is called after the queue changed — a request arrived, left,
	// or moved up — outside the queue's lock. Optional.
	Changed func()
}

// Queue is decision AA's popup queue: one request on screen at a time, the
// rest waiting their turn, and the closing of the one in front starting the
// next — so the answer to a signature is never a stack of overlapping windows
// to be clicked through in whatever order the compositor stacked them.
//
// It is shared by every desktop shell. It was the Wails shell's own state
// until the Fyne one needed the same rules, and a queue is exactly the kind
// of thing two shells would come to disagree about.
type Queue struct {
	popups  Popups
	deny    func(id, reason string)
	changed func()

	mu sync.Mutex
	// showing is the request whose popup is on screen, and waiting are the
	// ones that arrived while it was.
	showing *bridge.PendingRequest
	waiting []*bridge.PendingRequest
	// quitting says the application is on its way out, and is what stops the
	// queue opening a window during shutdown. On Wails that was the whole of
	// a hang: it closes the windows it knows about while holding its own
	// window lock, the closing hooks run on the goroutine draining a
	// five-deep event channel, and a hook that asked for a new window there
	// waited on a lock shutdown was holding — so the application simply did
	// not exit.
	quitting bool
	// holding says do-not-disturb is on: requests queue, and nothing opens
	// until it is off (Hold).
	holding bool
}

// NewQueue builds an empty queue.
func NewQueue(opts QueueOptions) *Queue {
	return &Queue{
		popups:  opts.Popups,
		deny:    opts.Deny,
		changed: opts.Changed,
	}
}

// Present puts a request in the queue, and on screen if there is nothing in
// front of it. It reports whether the request had to wait, which is the news
// a shell puts on its tray: a queued request has no window of its own to say
// so with.
func (q *Queue) Present(req *bridge.PendingRequest) bool {
	queued := q.present(req)

	q.notify()

	return queued
}

func (q *Queue) present(req *bridge.PendingRequest) bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	// While quitting nothing opens, and a request that arrives then waits
	// with the rest. The front end is going too, and the daemon settles
	// whatever it was showing when the stream drops.
	if q.showing != nil || q.quitting || q.holding {
		q.waiting = append(q.waiting, req)

		return true
	}

	q.open(req)

	return false
}

// Dismiss takes a request out, whatever settled it.
//
// A request that never got its turn just leaves the queue: there is no
// window to take down and nothing to advance. The one on screen is closed,
// and the close is what starts the next — so a request that was answered and
// one that was abandoned leave by the same door.
func (q *Queue) Dismiss(id string) {
	q.mu.Lock()

	index := slices.IndexFunc(q.waiting, func(req *bridge.PendingRequest) bool {
		return req.ID == id
	})
	if index >= 0 {
		q.waiting = slices.Delete(q.waiting, index, index+1)
		q.mu.Unlock()

		q.notify()

		return
	}

	showing := q.showing != nil && q.showing.ID == id
	q.mu.Unlock()

	if !showing {
		return
	}

	// Outside the lock, because closing ends in Closed, which takes it.
	q.popups.ClosePopup(id)
}

// Closed is one popup leaving the screen, however it left, and the queue
// moving up.
//
// The request is denied first. One that was answered has left the pending
// set already and the refusal lands on nothing; one that was not is refused
// rather than left waiting for a window that is gone.
func (q *Queue) Closed(id string) {
	q.deny(id, ClosedWithoutAnswer)

	if !q.closed(id) {
		return
	}

	q.notify()
}

func (q *Queue) closed(id string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.showing == nil || q.showing.ID != id {
		return false
	}

	q.showing = nil

	if len(q.waiting) == 0 || q.quitting || q.holding {
		return true
	}

	next := q.waiting[0]
	q.waiting = q.waiting[1:]

	q.open(next)

	return true
}

// open puts one request on screen. The caller holds the lock.
func (q *Queue) open(req *bridge.PendingRequest) {
	q.showing = req
	q.popups.OpenPopup(req)
}

// Quit says the application is on its way out. Nothing opens after it: not
// the next popup in the queue, and not one that arrives.
//
// It is said before the toolkit is asked to quit, because what it stops is a
// window being opened while the windows are being closed.
func (q *Queue) Quit() {
	q.mu.Lock()
	defer q.mu.Unlock()

	q.quitting = true
}

// Hold keeps popups off the screen while on, which is do-not-disturb: a
// request that arrives waits in the queue, and is listed on the tray and on
// Home like any other, without a window of its own. A popup already on
// screen when it is turned on stays up, because taking it down would be the
// same as closing it, and closing refuses. Turning it off opens the first
// request that waited.
func (q *Queue) Hold(on bool) {
	q.mu.Lock()

	q.holding = on

	if on || q.showing != nil || q.quitting || len(q.waiting) == 0 {
		q.mu.Unlock()

		return
	}

	next := q.waiting[0]
	q.waiting = q.waiting[1:]

	q.open(next)
	q.mu.Unlock()

	q.notify()
}

// Quitting reports whether Quit has been called.
func (q *Queue) Quitting() bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	return q.quitting
}

// Showing is the id of the request on screen, or empty.
func (q *Queue) Showing() string {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.showing == nil {
		return ""
	}

	return q.showing.ID
}

// Waiting lists what the queue holds, the request on screen first and the
// rest in the order they will be shown.
func (q *Queue) Waiting() []Waiting {
	q.mu.Lock()
	defer q.mu.Unlock()

	var list []Waiting

	if q.showing != nil {
		list = append(list, waitingOf(q.showing))
	}

	for _, req := range q.waiting {
		list = append(list, waitingOf(req))
	}

	return list
}

func (q *Queue) notify() {
	if q.changed == nil {
		return
	}

	q.changed()
}

func waitingOf(req *bridge.PendingRequest) Waiting {
	waiting := Waiting{ID: req.ID}

	if req.Request != nil {
		waiting.Title = req.Request.Prompt.Title
	}

	return waiting
}

// PresenterOptions are what a shell does beside the queue.
type PresenterOptions struct {
	// Queued is called when a request had to wait behind the one on screen.
	// Optional.
	Queued func()
	// Announced is an auto-approved request, which still says so (§9).
	// Optional.
	Announced func(activity bridge.ActivityView)
}

// Presenter is the bridge's Presenter and Announcer for a desktop: it hands
// every request to the queue, and the rest to the shell.
type Presenter struct {
	queue     *Queue
	queued    func()
	announced func(activity bridge.ActivityView)
}

var (
	_ bridge.Presenter = (*Presenter)(nil)
	_ bridge.Announcer = (*Presenter)(nil)
)

// NewPresenter builds the presenter over a queue.
func NewPresenter(queue *Queue, opts PresenterOptions) *Presenter {
	return &Presenter{
		queue:     queue,
		queued:    opts.Queued,
		announced: opts.Announced,
	}
}

// Present implements bridge.Presenter by putting the request in the queue.
//
// The bridge calls it from the goroutine that is deciding, and does the
// waiting itself, so this only has to put the window up — or not, and let
// the popup that is already there be answered first.
func (p *Presenter) Present(req *bridge.PendingRequest) {
	if !p.queue.Present(req) || p.queued == nil {
		return
	}

	p.queued()
}

// Dismiss implements bridge.Presenter.
func (p *Presenter) Dismiss(id string) {
	p.queue.Dismiss(id)
}

// Announce implements bridge.Announcer: a silent auto-approval is how
// approval fatigue turns into an unnoticed compromise (§9).
func (p *Presenter) Announce(activity bridge.ActivityView) {
	if p.announced == nil {
		return
	}

	p.announced(activity)
}
