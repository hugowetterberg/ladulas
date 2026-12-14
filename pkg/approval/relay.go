package approval

import (
	"context"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// A request that reaches this instance by more than one road (decision BY).
//
// Every approver is the same person on another of their devices. A request
// that started on one machine can reach this one several ways at once: from
// the machine itself, and passed on by each of the machines it asked — every
// holder of a borrowed key, every trusted machine of an agent machine. That
// is one question, and the person sees it once: one card on this machine's
// screen, however many roads it came by.
//
// Each road stays a request of its own, because each is owed an answer
// signed over its own bytes, by the machine that sent it. What is shared is
// the card. The first road to arrive shows it; the others ride along and
// leave this machine's screen alone, while still passing themselves on to
// whatever devices they reach. The answer given on the card goes to one road
// — the place the person picked for the promise, or the default — and every
// other road is told it was answered elsewhere: a report, not a decision, so
// the machine on the far end goes on waiting for the road that has it.

// GrantPlace is one machine a promise made on a card could be kept on.
type GrantPlace struct {
	// ID is what an answer names: the fingerprint of the machine the road
	// came from, or empty for this machine.
	ID string
	// Name is the machine's name, for a button.
	Name string
	// Here is this machine, which keeps the promise itself.
	Here bool
}

// card is one request as the person sees it on this machine.
type card struct {
	mu    sync.Mutex
	roads []*inflight
	// lead is the road whose flight shows the card to this machine's local
	// prompts.
	lead *inflight
	// decided is when the card was answered. A road arriving after it is
	// told at once that the request was answered elsewhere, rather than
	// putting the same request on the screen a second time.
	decided time.Time
	// answeredOn is the place the answer went to.
	answeredOn GrantPlace
}

// cardTTL is how long an answered card is remembered for roads that arrive
// late. A road is a request some machine is still waiting on, so it cannot
// be later than that machine's budget; an hour is the longest one (§9).
const cardTTL = time.Hour

// promoteGrace is how long a card waits before showing itself again on
// another road when the one showing it went away undecided. A road usually
// goes because the request was decided somewhere else, and its sibling roads
// are then withdrawn moments later; drawing the card again in between would
// be a card the person sees flash and vanish.
const promoteGrace = 2 * time.Second

// cardKey is what makes two requests the same one: the machine it started on,
// its request id, and the exact operation — kind, key and the digest of the
// bytes to be signed. A road that names the same origin and id for different
// bytes is a different request and gets a card of its own.
//
// Only a request from a peer can have more than one road, and only one with
// bytes to compare.
func cardKey(req *Request) (string, bool) {
	if req.Origin == OriginLocal {
		return "", false
	}

	msg := req.Msg

	origin := msg.GetRequester().GetInstanceId()
	if relayed := msg.GetRelay().GetOrigin(); relayed != nil {
		origin = relayed.GetInstanceId()
	}

	if origin == "" || msg.GetRequestId() == "" || len(msg.GetPayloadSha256()) == 0 {
		return "", false
	}

	return origin + "\x00" + msg.GetRequestId() + "\x00" +
		msg.GetKind().String() + "\x00" +
		msg.GetKey().GetFingerprint() + "\x00" +
		hex.EncodeToString(msg.GetPayloadSha256()), true
}

// flightKey is a road's own key: the machine that sent it and its request id.
// The request id alone is not one, since every road of a request carries the
// same id.
func flightKey(req *Request) string {
	if req.Origin == OriginLocal {
		return req.Msg.GetRequestId()
	}

	return req.Msg.GetRequester().GetInstanceId() + "\x00" + req.Msg.GetRequestId()
}

// placeOf is where a promise made through this road is kept: here, for a
// signature this machine makes; otherwise the machine the road came from,
// which applies it as a delegation (decision P).
func (e *Engine) placeOf(req *Request) GrantPlace {
	if req.Origin == OriginPeerSigning || req.Origin == OriginLocal {
		return GrantPlace{Name: e.identity.Name(), Here: true}
	}

	name := req.Msg.GetRequester().GetName()
	if name == "" {
		name = req.Msg.GetRequester().GetInstanceId()
	}

	return GrantPlace{ID: req.Msg.GetRequester().GetInstanceId(), Name: name}
}

// board puts a road on its card, and reports whether this road is the one
// showing it. A road arriving at a card that has been answered is given the
// answer at once.
func (e *Engine) board(flight *inflight) bool {
	key, ok := cardKey(flight.req)
	if !ok {
		return true
	}

	e.flightMu.Lock()

	if e.cards == nil {
		e.cards = map[string]*card{}
	}

	now := e.now()

	for k, c := range e.cards {
		c.mu.Lock()
		stale := !c.decided.IsZero() && now.Sub(c.decided) > cardTTL
		c.mu.Unlock()

		if stale {
			delete(e.cards, k)
		}
	}

	c := e.cards[key]
	if c == nil {
		c = &card{}
		e.cards[key] = c
	}

	e.flightMu.Unlock()

	c.mu.Lock()
	defer c.mu.Unlock()

	flight.card = c
	flight.req.card = c

	if !c.decided.IsZero() {
		flight.local <- e.elsewhere(c.answeredOn)

		return false
	}

	c.roads = append(c.roads, flight)

	if c.lead == nil {
		c.lead = flight

		return true
	}

	return false
}

// leave takes a road off its card. A road that was showing the card hands it
// to the next one when it went undecided, after a moment's grace.
func (e *Engine) leave(flight *inflight) {
	c := flight.card
	if c == nil {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	for i, r := range c.roads {
		if r == flight {
			c.roads = append(c.roads[:i], c.roads[i+1:]...)

			break
		}
	}

	if c.lead != flight {
		return
	}

	c.lead = nil

	if !c.decided.IsZero() || len(c.roads) == 0 {
		return
	}

	time.AfterFunc(promoteGrace, func() {
		c.mu.Lock()
		defer c.mu.Unlock()

		if c.lead != nil || !c.decided.IsZero() || len(c.roads) == 0 {
			return
		}

		c.lead = c.roads[0]

		select {
		case c.lead.promoted <- struct{}{}:
		default:
		}
	})
}

// route takes the answer given on the card to the road it is for, tells every
// other road it was answered elsewhere, and returns what the showing road
// itself is to make of it.
func (e *Engine) route(flight *inflight, r promptResult) promptResult {
	c := flight.card
	if c == nil {
		return r
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if len(c.roads) < 2 {
		c.decided = e.now()
		c.answeredOn = flight.place

		return r
	}

	target := e.pick(c.roads, r.answer)
	c.decided = e.now()
	c.answeredOn = target.place

	other := promptResult{handler: r.handler, answer: e.elsewhere(c.answeredOn).answer}

	for _, road := range c.roads {
		if road == flight {
			continue
		}

		result := other
		if road == target {
			result = r
		}

		select {
		case road.local <- result:
		default:
		}
	}

	if target == flight {
		return r
	}

	return other
}

// pick is the road an answer goes to: the place it names, or the default —
// this machine when it is the one signing, then a road straight from the
// machine the request started on, then the first to arrive.
func (e *Engine) pick(roads []*inflight, answer *Answer) *inflight {
	if answer != nil && answer.GrantTTL > 0 {
		for _, road := range roads {
			if road.place.ID == answer.GrantPlace {
				return road
			}
		}
	}

	for _, road := range roads {
		if road.place.Here {
			return road
		}
	}

	for _, road := range roads {
		if road.req.Msg.GetRelay() == nil {
			return road
		}
	}

	return roads[0]
}

// elsewhere is what a road is told when the card was answered for another:
// nobody here will decide it, which is a report about this machine and not a
// decision about the request (decision AC), so the machine waiting on it goes
// on waiting for the road that has the answer.
func (e *Engine) elsewhere(place GrantPlace) promptResult {
	where := "through " + place.Name
	if place.Here {
		where = "on " + place.Name
	}

	return promptResult{
		handler: elsewhereHandler{},
		answer: &Answer{
			Decision: ladulasv1.Decision_DECISION_DENY,
			Source:   ladulasv1.DecisionSource_DECISION_SOURCE_NO_APPROVER,
			Reason:   "answered " + where,
		},
	}
}

// elsewhereHandler stands for the card when a road is told it was answered on
// another one.
type elsewhereHandler struct{}

func (elsewhereHandler) ID() string {
	return "another road"
}

func (elsewhereHandler) Decide(context.Context, *Request) (*Answer, error) {
	return nil, errors.New("approval: a card is not an approver")
}

// GrantPlaces are the machines a promise made on this request could be kept
// on, when it reached this machine by more than one road; nil when there is
// nothing to choose. It is read when a card is drawn, so a road arriving
// after that is not on offer, and an answer naming none of them takes the
// default.
func (r *Request) GrantPlaces() []GrantPlace {
	c := r.card
	if c == nil {
		return r.Places
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if len(c.roads) < 2 {
		return nil
	}

	var out []GrantPlace

	seen := map[string]bool{}

	for _, road := range c.roads {
		place := road.place
		if seen[place.ID] {
			continue
		}

		seen[place.ID] = true

		out = append(out, place)
	}

	return out
}

// promiseFor is the request a promise made on it is about: itself, or — for
// one another machine passed on — the request as the machine it started on
// asked it (decision BY). A promise about a request Horatio started is a
// promise about Horatio, wherever it is kept.
func promiseFor(msg *ladulasv1.ApprovalRequest) *ladulasv1.ApprovalRequest {
	origin := msg.GetRelay().GetOrigin()
	if origin == nil {
		return msg
	}

	view := proto.CloneOf(msg)
	view.Requester = proto.CloneOf(origin)
	view.Relay = nil

	return view
}

// mayRelay reports whether a remote approver may be passed a request that came
// from a peer (decision BY).
//
// One hop is all it can ever be: what is passed on is marked as passed on, and
// a request that arrives so marked goes no further, whatever the receiving
// machine is. Never back to the machine that sent it, never a pairing, which
// is settled between the two machines at their two screens, and only to a
// device that draws where the request started.
func mayRelay(h RemoteHandler, req *Request) bool {
	if req.Msg.GetRelay() != nil {
		return false
	}

	if req.Msg.GetKind() == ladulasv1.RequestKind_REQUEST_KIND_PAIRING {
		return false
	}

	relay, ok := h.(RelayApprover)
	if !ok || !relay.TakesRelayed() {
		return false
	}

	asker := req.Msg.GetRequester().GetInstanceId()

	return asker != "" && h.Peer() != asker
}
