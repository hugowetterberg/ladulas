package approval

import (
	"context"
	"slices"
	"strings"
	"sync"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// Requests that are out with approvers, and how somebody who arrives late joins
// one (decision AL).
//
// The engine used to settle the set of approvers when it fanned a request out
// and never look at it again, so a front end that attached a second later was a
// front end that would not be asked. That is not a rule about authority — the
// question has been asked of this machine, the front end is authorised by the
// socket it is on (§14), and it can answer nothing a front end attached a
// moment earlier could not. It was an accident of where the loop kept its
// count.
//
// The count is the part to be careful with. `prompt` denies with NO_APPROVER
// once every approver it asked has gone, and decision AC is the bug that lived
// in exactly that arithmetic: a peer with nobody to ask reported instantly, won
// every race, and vetoed every signature on the machine. So the denominator
// moves under a lock here rather than being a `len()` in the loop, a request
// that has been settled takes no more joiners, and a join is refused rather
// than raced when the two happen at once.

// inflight is one request out with approvers.
type inflight struct {
	req    *Request
	origin Origin
	// ctx is the request's, deadline included. A late joiner is handed this one
	// and not a fresh one: the budget belongs to the request (§9), and an
	// approver that could restart the clock by attaching would be an approver
	// who could hold a terminal open indefinitely by opening a window.
	ctx      context.Context //nolint:containedctx // it is the request's own
	results  chan promptResult
	failures chan struct{}
	// ruled is a decision the tool rules reached while the request waited
	// (ReconsiderToolRequests). It holds one: the first such decision is the
	// rules' answer, and the loop takes it or an approver's, never both.
	ruled chan *ladulasv1.ApprovalResponse

	// card is the card this road shares with the other roads the same
	// request reached this machine by (decision BY), nil when it has none.
	card *card
	// place is where a promise made through this road is kept.
	place GrantPlace
	// local is the answer given on the card, when another road is showing
	// it: the answer itself, or word that it went to another road.
	local chan promptResult
	// promoted says the road showing the card went away undecided, and this
	// one is to show it now.
	promoted chan struct{}

	mu sync.Mutex
	// asked is by handler and not by ID, because two front ends attached at
	// once are two approvers and may share a name.
	asked   map[Handler]bool
	count   int
	settled bool
}

// promptResult is one approver's answer on its way back to the loop.
type promptResult struct {
	handler Handler
	answer  *Answer
}

// newFlight is a request about to go out, before it knows who it will be put
// to: whether this machine's own screen is one of them depends on the card it
// boards (decision BY).
func (e *Engine) newFlight(ctx context.Context, req *Request) *inflight {
	return &inflight{
		req:      req,
		origin:   req.Origin,
		ctx:      ctx,
		ruled:    make(chan *ladulasv1.ApprovalResponse, 1),
		place:    e.placeOf(req),
		local:    make(chan promptResult, 1),
		promoted: make(chan struct{}, 1),
	}
}

// takeoff records a request as being out with the approvers it was fanned to,
// and makes it the entry a late arrival joins.
func (e *Engine) takeoff(flight *inflight, handlers []Handler) {
	// Buffered for the approvers asked up front, which is the whole of the
	// ordinary case. A joiner may find it full, and sends give up on the
	// context rather than blocking forever — see send.
	flight.results = make(chan promptResult, len(handlers))
	flight.failures = make(chan struct{}, len(handlers))
	flight.asked = make(map[Handler]bool, len(handlers))
	flight.count = len(handlers)

	for _, h := range handlers {
		flight.asked[h] = true
	}

	e.flightMu.Lock()

	if e.flights == nil {
		e.flights = map[string]*inflight{}
	}

	e.flights[flightKey(flight.req)] = flight

	e.flightMu.Unlock()

	e.pendingChanged()
}

// pendingChanged says the set Pending lists moved.
func (e *Engine) pendingChanged() {
	if e.onPending != nil {
		e.onPending()
	}
}

// land takes a request out of the set that can be joined. It is called when
// `prompt` returns, whatever it returns: settled, timed out or withdrawn are
// all "no longer a question anybody may be asked".
func (e *Engine) land(flight *inflight) {
	flight.mu.Lock()
	flight.settled = true
	flight.mu.Unlock()

	e.flightMu.Lock()
	if e.flights[flightKey(flight.req)] == flight {
		delete(e.flights, flightKey(flight.req))
	}
	e.flightMu.Unlock()

	e.leave(flight)

	e.pendingChanged()
}

// waiting is the requests that could still be joined, copied out so that
// nothing holds the map's lock while a handler is being called.
func (e *Engine) waiting() []*inflight {
	e.flightMu.Lock()
	defer e.flightMu.Unlock()

	out := make([]*inflight, 0, len(e.flights))
	for _, flight := range e.flights {
		out = append(out, flight)
	}

	return out
}

// offer puts every request that is still waiting in front of an approver that
// has just become eligible — one that registered, or a local prompt that a soft
// lock has just been lifted from.
//
// It is what makes "start the terminal and answer what is stuck" work at all.
// Without it the answer to a signature blocking a terminal was to have already
// been running the thing that could answer it.
func (e *Engine) offer(h Handler) {
	for _, flight := range e.waiting() {
		if !e.mayAnswer(h, flight.req) || !flight.showsCardTo(h) {
			continue
		}

		e.join(flight, h)
	}
}

// offerLocal is the same for every local prompt at once, for the moment a soft
// lock is lifted (§10).
func (e *Engine) offerLocal() {
	e.mu.RLock()
	handlers := make([]Handler, len(e.handlers))
	copy(handlers, e.handlers)
	e.mu.RUnlock()

	for _, h := range handlers {
		if _, local := h.(LocalPrompt); !local {
			continue
		}

		e.offer(h)
	}
}

// join adds one approver to a request already out, and is the only place the
// denominator grows.
//
// Three ways it refuses, and each of them is a way a card could otherwise
// appear for a question that is over: the request has been settled, its context
// has finished, or this approver has already been asked.
func (e *Engine) join(flight *inflight, h Handler) {
	flight.mu.Lock()

	if flight.settled || flight.ctx.Err() != nil || flight.asked[h] {
		flight.mu.Unlock()

		return
	}

	flight.asked[h] = true
	flight.count++

	flight.mu.Unlock()

	e.log.Debug("a request that was already waiting was offered to an approver",
		"approver", h.ID(), "request_id", flight.req.Msg.GetRequestId())

	go e.ask(flight, h)
}

// rule hands the loop a decision the tool rules reached while the request was
// waiting, and reports whether it was handed over.
//
// It is refused, as a join is, for a request that is settled or whose context
// has finished, and when a decision from the rules is already waiting to be
// taken. Handing it over is not winning: the loop may take an approver's
// answer first, and then this one is never read. That is the same race as two
// approvers answering at once, settled in the same select.
func (f *inflight) rule(resp *ladulasv1.ApprovalResponse) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.settled || f.ctx.Err() != nil {
		return false
	}

	select {
	case f.ruled <- resp:
		return true
	default:
		return false
	}
}

// ask is one approver's turn: it runs the handler and puts what came back where
// the loop can see it.
func (e *Engine) ask(flight *inflight, h Handler) {
	// Settled between the join and this goroutine being scheduled. Presenting
	// now would put a card on a screen and take it off again in the same
	// breath, which reads as a fault rather than as a race.
	if flight.ctx.Err() != nil {
		return
	}

	answer, err := h.Decide(flight.ctx, flight.req)
	if err != nil {
		if flight.ctx.Err() == nil {
			e.log.Warn("approver failed",
				"approver", h.ID(),
				"request_id", flight.req.Msg.GetRequestId(),
				"error", err.Error())
		}

		send(flight.ctx, flight.failures, struct{}{})

		return
	}

	send(flight.ctx, flight.results, promptResult{handler: h, answer: answer})
}

// send hands a result to the loop, or gives up when the request is over.
//
// The channels are sized for the approvers asked up front, so a joiner can find
// one full — and once `prompt` has returned nobody is reading either of them.
// A blocking send would leak the goroutine for as long as the process lives;
// the context is finished by then, because `prompt` cancels it on the way out.
func send[T any](ctx context.Context, to chan T, value T) {
	select {
	case to <- value:
	case <-ctx.Done():
	}
}

// showsCardTo reports whether this road puts the request in front of a
// handler: every remote one, and this machine's own screen only when the road
// is the one showing the card (decision BY).
func (f *inflight) showsCardTo(h Handler) bool {
	if _, local := h.(LocalPrompt); !local || f.card == nil {
		return true
	}

	f.card.mu.Lock()
	defer f.card.mu.Unlock()

	return f.card.lead == f
}

// riding reports whether another road is showing this request's card, so that
// the road is waiting on the person here even with none of its own approvers
// left (decision BY).
func (f *inflight) riding() bool {
	if f.card == nil {
		return false
	}

	f.card.mu.Lock()
	defer f.card.mu.Unlock()

	return f.card.decided.IsZero() && f.card.lead != nil && f.card.lead != f
}

// allGone reports whether every approver this request was put in front of has
// gone without deciding it — read under the lock, because a joiner may have
// moved the denominator since the last time round the loop.
func (f *inflight) allGone(failed int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	return failed >= f.count
}

// mayAnswer is `eligible`'s test for one handler, so that a request being fanned
// out and a request being joined apply the same rule rather than two copies of
// it.
func (e *Engine) mayAnswer(h Handler, req *Request) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()

	return e.mayAnswerLocked(h, req)
}

func (e *Engine) mayAnswerLocked(h Handler, req *Request) bool {
	// A request that came from a peer goes one hop further at most, to a
	// device that draws where it started (decision BY). See RemoteHandler.
	if remote, ok := h.(RemoteHandler); ok && req.Origin != OriginLocal && !mayRelay(remote, req) {
		return false
	}

	if _, local := h.(LocalPrompt); local && e.softLocked {
		return false
	}

	return true
}

// Pending is the requests out with approvers right now, one per request id
// however many roads it reached this instance by (decision BY), oldest first.
// It is what the Observe stream's pending topic lists (decision CE).
func (e *Engine) Pending() []*Request {
	flights := e.waiting()

	seen := make(map[string]bool, len(flights))
	out := make([]*Request, 0, len(flights))

	for _, flight := range flights {
		id := flight.req.Msg.GetRequestId()
		if seen[id] {
			continue
		}

		seen[id] = true

		out = append(out, flight.req)
	}

	slices.SortFunc(out, func(a, b *Request) int {
		if c := a.Msg.GetCreatedAt().AsTime().Compare(b.Msg.GetCreatedAt().AsTime()); c != 0 {
			return c
		}

		return strings.Compare(a.Msg.GetRequestId(), b.Msg.GetRequestId())
	})

	return out
}

// Waiting is how many requests are out with approvers right now. It is for the
// tests and for a metric; nothing decides anything with it.
func (e *Engine) Waiting() int {
	e.flightMu.Lock()
	defer e.flightMu.Unlock()

	return len(e.flights)
}
