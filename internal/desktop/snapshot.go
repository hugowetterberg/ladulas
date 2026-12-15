package desktop

import (
	"context"
	"reflect"
	"sync"
	"time"

	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// PollInterval is how often the window re-reads the instance while it is on
// screen. It is the timer the countdowns and the waiting count live on, and
// a poll that finds the same answer costs one comparison and no repaint.
const PollInterval = 4 * time.Second

// Snapshot is one reading of the instance: what the window draws from, or
// why it could not be read.
type Snapshot struct {
	Instance bridge.InstanceView
	// Err is set when the instance could not be read. The bridge is this
	// process's own handler, so this is the window's half being broken
	// rather than a daemon that is down — that arrives as a lock state
	// (decision Z).
	Err error
}

// Equal says two readings would draw the same window.
func (s Snapshot) Equal(other Snapshot) bool {
	if errorText(s.Err) != errorText(other.Err) {
		return false
	}

	return reflect.DeepEqual(s.Instance, other.Instance)
}

func errorText(err error) string {
	if err == nil {
		return ""
	}

	return err.Error()
}

// Stamp is what one screen draws, as something comparable. A screen is
// repainted when its stamp changes and not otherwise.
type Stamp struct {
	route Route
	drawn any
}

// Equal says two stamps describe the same painting.
func (s Stamp) Equal(other Stamp) bool {
	return s.route == other.route && reflect.DeepEqual(s.drawn, other.drawn)
}

// Stamp is what the screen at route draws from this reading.
//
// The viewer compared the whole instance once, and repainted when any byte
// of it moved — which is how a peer's last-seen ticking redrew the Keys
// screen, a screen that does not mention peers. With a link flapping that is
// a repaint every few seconds, and what goes with it is the scroll position,
// the focus and any panel somebody had open. So a screen is stamped with the
// fields it draws. A screen missing from here is stamped with the whole
// instance, which is the safe way round: a new screen redraws too often
// rather than not at all, and the fix is to name its fields.
//
// Keep this next to the screens. A screen that grows a field and is not
// added here stops updating for it, which is the one failure this
// arrangement has.
func (s Snapshot) Stamp(route Route) Stamp {
	in := s.Instance

	stamp := Stamp{route: route}

	switch route.Name {
	case RouteHome:
		// A grant's uses are left out: Home draws only their count, and
		// moves it in place (homeView.setUses). Stamped in, every use of a
		// grant built Home again on the next poll, so an agent working
		// under one rebuilt the page every four seconds for as long as it
		// worked — throwing away the scroll position, and parsing every
		// face and icon on the page again each time, which was the bulk of
		// the window's 2.6 GB heap on 2026-12-15.
		stamp.drawn = []any{
			in.Delegations, withoutUses(in.EndedGrants), withoutUses(in.Grants),
			in.Offers, in.Pairings, in.Peers, in.Pending,
		}
	case RouteKeys:
		// The viewer's list left the parked keys out, so a key a program
		// parked did not appear until something else moved; the Fyne Keys
		// screen draws them, so they are here.
		stamp.drawn = []any{
			in.Borrowed, in.Endorsements, in.Keys, in.LocalKeys, in.Offers,
			in.Retractions,
		}
	case RouteActivity:
		stamp.drawn = []any{in.Recent}
	case RouteSettings:
		// Listen, Tunnel and UnlockAtLogin are the cards behind phase 8's
		// sheets. The viewer's stamp lacked them and got away with it
		// because its sheets forced a repaint on closing; here the poll is
		// what carries a switch's new state back to its card.
		stamp.drawn = []any{
			in.Fingerprint, in.Listen, in.Locations, in.Lock, in.Name,
			in.Settings, in.Tunnel, in.UnlockAtLogin,
		}
	default:
		stamp.drawn = in
	}

	return stamp
}

// withoutUses is grants as Home's stamp sees them: everything but how often
// and on what they were used.
func withoutUses(grants []bridge.GrantSummaryView) []bridge.GrantSummaryView {
	if grants == nil {
		return nil
	}

	out := make([]bridge.GrantSummaryView, len(grants))

	for i, grant := range grants {
		grant.UseCount = 0
		grant.Uses = nil
		out[i] = grant
	}

	return out
}

// Live says the poll may repaint the screen at route under the reader.
//
// The rest own data they went and fetched — a request card, one decision out
// of the log, a pairing somebody is halfway through setting up — and
// redrawing those would throw away what somebody is looking at to show them
// the same thing again. A machine's page is among them as it was in the
// viewer; it is drawn from the instance, and its own sheet repaints it after
// changing the pairing. No screen in this set may hold a
// text field (decision AF).
func Live(route Route) bool {
	switch route.Name {
	case RouteHome, RouteKeys, RouteSettings:
		return true
	case RouteActivity:
		// The list is live; one decision opened out of it is not.
		return route.ID == ""
	default:
		return false
	}
}

// Repaint says whether a reading should repaint the screen at route, given
// the stamp it was last painted with.
func Repaint(route Route, painted Stamp, next Snapshot) bool {
	if !Live(route) {
		return false
	}

	return !painted.Equal(next.Stamp(route))
}

// Poller reads the instance every PollInterval while the window is shown,
// and hands on a reading only when it differs from the last one.
type Poller struct {
	interval time.Duration
	read     func() (bridge.InstanceView, error)
	deliver  func(Snapshot)

	mu      sync.Mutex
	cancel  context.CancelFunc
	stopped chan struct{}
	last    *Snapshot
}

// NewPoller builds a poller over read, handing what changed to deliver. A
// zero interval is PollInterval.
func NewPoller(
	interval time.Duration,
	read func() (bridge.InstanceView, error),
	deliver func(Snapshot),
) *Poller {
	if interval <= 0 {
		interval = PollInterval
	}

	return &Poller{interval: interval, read: read, deliver: deliver}
}

// Show starts polling, with a reading at once so that the window opens on
// something; and does nothing when it is already polling. The first reading
// after Show is always delivered, since the window may have been rebuilt.
func (p *Poller) Show(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.cancel != nil {
		return
	}

	ctx, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})

	p.cancel = cancel
	p.stopped = stopped
	p.last = nil

	go p.run(ctx, stopped)
}

// Hide stops polling and waits until no reading is in flight, so that
// nothing is delivered to a window that is gone.
func (p *Poller) Hide() {
	p.mu.Lock()
	cancel := p.cancel
	stopped := p.stopped
	p.cancel = nil
	p.stopped = nil
	p.mu.Unlock()

	if cancel == nil {
		return
	}

	cancel()
	<-stopped
}

// Now reads at once, outside the timer — after an answer or an unlock,
// when the window knows the instance moved — and delivers the reading even
// when it matches the last.
func (p *Poller) Now() {
	p.poll(true)
}

func (p *Poller) run(ctx context.Context, stopped chan struct{}) {
	defer close(stopped)

	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()

	p.poll(false)

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.poll(false)
		}
	}
}

func (p *Poller) poll(force bool) {
	instance, err := p.read()
	next := Snapshot{Instance: instance, Err: err}

	p.mu.Lock()
	same := p.last != nil && p.last.Equal(next)
	p.last = &next
	p.mu.Unlock()

	if same && !force {
		return
	}

	p.deliver(next)
}
