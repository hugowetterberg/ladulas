package desktop

import (
	"context"
	"fmt"
	"time"
)

// Do-not-disturb: no popup is raised and no notification is shown while it is
// on. A request still arrives here, is listed on the tray and on Home, and can
// be answered from the window; and the daemon is told nobody is at this
// screen, so a phone is woken at once rather than after the wait that lets a
// person at the desk answer first (decision CA, decision CG). It lasts until
// it is turned off or its time is up, and only as long as this window does:
// it is the person's word about the next hour, not a setting.

// Quiet is whether do-not-disturb is on, and until when. A zero Until is
// until it is turned off.
type Quiet struct {
	On    bool
	Until time.Time
}

// QuietSpans are the lengths the tray offers. Zero is until turned off.
var QuietSpans = []time.Duration{30 * time.Minute, time.Hour, 2 * time.Hour, 0}

// QuietLabel names a span for the menu.
func QuietLabel(span time.Duration) string {
	switch {
	case span <= 0:
		return "Until turned off"
	case span < time.Hour:
		return fmt.Sprintf("For %d minutes", int(span.Minutes()))
	case span == time.Hour:
		return "For an hour"
	default:
		return fmt.Sprintf("For %g hours", span.Hours())
	}
}

// QuietTitle is the tray's line for do-not-disturb that is on.
func QuietTitle(quiet Quiet) string {
	if quiet.Until.IsZero() {
		return "Do not disturb — on"
	}

	return "Do not disturb — until " + quiet.Until.Format("15:04")
}

// Quiet is whether do-not-disturb is on now.
func (d *Desktop) Quiet() Quiet {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.quiet
}

// SetQuiet turns do-not-disturb on for a span, zero being until it is turned
// off.
func (d *Desktop) SetQuiet(span time.Duration) {
	quiet := Quiet{On: true}
	if span > 0 {
		quiet.Until = time.Now().Add(span)
	}

	d.setQuiet(quiet)
}

// EndQuiet turns do-not-disturb off, and puts up the first request that
// waited.
func (d *Desktop) EndQuiet() {
	d.setQuiet(Quiet{})
}

func (d *Desktop) setQuiet(quiet Quiet) {
	d.mu.Lock()

	if d.quietTimer != nil {
		d.quietTimer.Stop()
		d.quietTimer = nil
	}

	d.quiet = quiet
	d.quietEpoch++

	if quiet.On && !quiet.Until.IsZero() {
		epoch := d.quietEpoch

		d.quietTimer = time.AfterFunc(time.Until(quiet.Until), func() {
			d.quietOver(epoch)
		})
	}

	ctx := d.ctx
	d.mu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}

	d.queue.Hold(quiet.On)
	d.front.SetQuiet(ctx, quiet.On)
	d.refreshTray()
}

// quietOver is a span running out, unless it was changed meanwhile.
func (d *Desktop) quietOver(epoch int) {
	d.mu.Lock()
	current := d.quietEpoch == epoch
	d.mu.Unlock()

	if !current {
		return
	}

	d.EndQuiet()
}
