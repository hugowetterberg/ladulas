package desktopui

import (
	"context"
	"time"
)

// The page's clocks (decision CE). What the window is told carries instants,
// never "in 4h 31m" or "last seen 4m ago": a relative time is wrong a minute
// after it was worked out, and one worked out again is a change every minute
// with nothing having happened. So a page that says how long ago or how long
// left registers what says it while it is built, and the window moves those
// values in place as the clock moves, for as long as the page is on screen.
// Home keeps its own clocks, ticking every second for its countdowns
// (homeView.tick); these are the others, which say minutes.

// pageTick is how often a page's clocks move. What they say changes by the
// minute, so a few seconds late is never seen, and a page with no clock on it
// starts no ticker at all.
const pageTick = 5 * time.Second

// pageClocks are the clocks of the page on screen.
type pageClocks struct {
	cancel context.CancelFunc
	set    []func(now time.Time)
}

// ticking registers a value on the page being built that says a time against
// now, and sets it once at once. Call it on the UI goroutine, while building
// a page; setPane starts the page's clocks when it puts the page up.
func (u *UI) ticking(set func(now time.Time)) {
	set(u.now())

	u.building = append(u.building, set)
}

// startClocks stops the clocks of the page going away and starts those of the
// page registered since. Call it on the UI goroutine, from setPane.
func (u *UI) startClocks() {
	if u.clocks != nil {
		u.clocks.cancel()
		u.clocks = nil
	}

	set := u.building
	u.building = nil

	if len(set) == 0 {
		return
	}

	ctx, cancel := context.WithCancel(u.ctx)
	clocks := &pageClocks{cancel: cancel, set: set}
	u.clocks = clocks

	go func() {
		t := time.NewTicker(pageTick)
		defer t.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				u.do(func() {
					if ctx.Err() == nil {
						clocks.tick(u.now())
					}
				})
			}
		}
	}()
}

// tick moves every clock on the page to now. Call it on the UI goroutine.
func (c *pageClocks) tick(now time.Time) {
	for _, set := range c.set {
		set(now)
	}
}
