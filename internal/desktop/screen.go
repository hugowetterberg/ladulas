package desktop

import "github.com/hugowetterberg/ladulas/pkg/bridge"

// Popups is the part of a screen the queue drives: putting one request's
// popup up, and taking it down (decision AA).
//
// OpenPopup is called with the queue's lock held, so that a request
// dismissed while its window is being made cannot slip between the two. It
// must therefore not call back into the queue on the same goroutine; a
// toolkit that runs the window on its own loop hands the work over and
// returns. ClosePopup is called without the lock, because closing a window
// runs whatever the toolkit runs on close, and that ends in Queue.Closed.
//
// Whatever takes a popup off the screen — the person closing it, an answer,
// ClosePopup — must end in exactly one call to Queue.Closed with its id.
// That call is what denies an unanswered request and opens the next one.
type Popups interface {
	OpenPopup(req *bridge.PendingRequest)
	ClosePopup(id string)
}

// Screen is the desktop as internal/desktop sees it: everything the window
// does, and nothing about how it is drawn.
//
// It is an interface so that this package holds every decision the window
// makes and none of the toolkit, and so that every one of those decisions is
// testable without a display.
type Screen interface {
	Popups

	// ShowMain opens the application window on a route, or brings the one
	// that is open to it. There is one of it (decision AA).
	ShowMain(route Route)
	// SetTray draws the tray. It is called whenever what the tray says
	// changes, from whichever goroutine noticed, and must not call back
	// into the Desktop before it returns.
	SetTray(tray Tray)
	// Observed is an event off the Observe stream (decision CE), after
	// the desktop has redrawn the tray from it: the store's state for the
	// gate and the sidebar, or that the stream broke. It is called from
	// the stream's goroutine, and must hand its drawing over rather than
	// wait for it.
	Observed(event Observed)
	// Notify is a passive system notification. A desktop with no
	// notification daemon is an ordinary desktop, so a screen that cannot
	// send one says nothing.
	Notify(title, body string)
}
