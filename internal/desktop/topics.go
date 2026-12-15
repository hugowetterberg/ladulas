package desktop

import (
	"reflect"
	"slices"

	"github.com/hugowetterberg/ladulas/pkg/bridge"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// Topic is a part of the instance's state the Observe stream carries
// (decision CE).
type Topic = ladulasv1.ObserveTopic

// The topics, by the names this package uses.
const (
	TopicLock         = ladulasv1.ObserveTopic_OBSERVE_TOPIC_LOCK
	TopicChildren     = ladulasv1.ObserveTopic_OBSERVE_TOPIC_CHILDREN
	TopicPending      = ladulasv1.ObserveTopic_OBSERVE_TOPIC_PENDING
	TopicPeers        = ladulasv1.ObserveTopic_OBSERVE_TOPIC_PEERS
	TopicPairings     = ladulasv1.ObserveTopic_OBSERVE_TOPIC_PAIRINGS
	TopicKeys         = ladulasv1.ObserveTopic_OBSERVE_TOPIC_KEYS
	TopicGrants       = ladulasv1.ObserveTopic_OBSERVE_TOPIC_GRANTS
	TopicEndorsements = ladulasv1.ObserveTopic_OBSERVE_TOPIC_ENDORSEMENTS
	TopicActivity     = ladulasv1.ObserveTopic_OBSERVE_TOPIC_ACTIVITY
	TopicSettings     = ladulasv1.ObserveTopic_OBSERVE_TOPIC_SETTINGS
	TopicTools        = ladulasv1.ObserveTopic_OBSERVE_TOPIC_TOOLS
)

// What the window watches, and what makes a page be built again.
//
// Until 2026-12-15 the window read the whole instance every four seconds
// while it was shown (Poller, PollInterval) — one GET /api/v1/instance through
// the bridge, a dozen control calls and an audit log read behind it, then
// JSON both ways — and handed a reading on whenever any byte of it differed.
// A page was rebuilt when the fields its Stamp named differed. That cost three
// things worth not having again: a seal reached the gate up to four seconds
// late; a field that ticks by itself delivered a reading every minute with
// nothing having happened; and a field that changes with ordinary use rebuilt
// a page on every poll — grant uses rebuilt Home every four seconds while an
// agent worked, parsing every face and icon on it again, which was the bulk
// of a window found at 2.6 GB of Go heap. Shortening the interval would have
// bought latency with more of the same.
//
// Now the window is told. A page names the topics it draws (PageTopics), the
// window asks the daemon for those and its own (TopicsFor), and an event for
// one of them is drawn in place where the page can move a value — Home's
// clocks, counts, feed and badges, the sidebar's dots, the tray — and builds
// the page again only when it changes what the page lays out (Shape). The
// Stamp's field lists became the shapes below, a topic at a time; the rule
// from Home, that what changes with ordinary use moves in place and only what
// changes the page's shape rebuilds it, is the rule for every page.

// GlobalTopics are the Observe topics the desktop watches whatever the window
// shows, and whether or not it is on screen: the store's state, which the
// gate, the tray and the sidebar draw, and the daemon's children, which the
// tray draws.
var GlobalTopics = []Topic{TopicLock, TopicChildren}

// WindowTopics are what the window draws wherever it stands while it is on
// screen: the sidebar's waiting count, its machines and their dots, the Keys
// badge for a key offered, and the Tools counts; and the requests waiting, which
// a request page watches to learn that its card was answered elsewhere.
var WindowTopics = []Topic{TopicPending, TopicPeers, TopicKeys, TopicTools}

// PageTopics is what the page at route draws from the stream. A page that
// fetches its own data — a request card, one decision, a pairing being set
// up, the Tools pages — draws none of it beyond what the window watches
// anyway.
func PageTopics(route Route) []Topic {
	switch route.Name {
	case RouteHome:
		return []Topic{TopicLock, TopicGrants, TopicKeys, TopicPairings,
			TopicPeers, TopicPending, TopicActivity}
	case RouteKeys:
		return []Topic{TopicKeys, TopicEndorsements}
	case RouteActivity:
		if route.ID != "" {
			return nil
		}

		return []Topic{TopicActivity}
	case RouteSettings:
		return []Topic{TopicLock, TopicChildren, TopicSettings}
	case RoutePeer:
		return []Topic{TopicPeers}
	case RouteRules:
		return []Topic{TopicLock}
	default:
		return nil
	}
}

// TopicsFor is the whole set the desktop asks for: the global topics always,
// and while the window is shown, the window's and its page's. A hidden window
// draws nothing but the tray, and the daemon works out nothing for it.
func TopicsFor(route Route, shown bool) []Topic {
	topics := slices.Clone(GlobalTopics)

	if !shown {
		return topics
	}

	for _, topic := range append(slices.Clone(WindowTopics), PageTopics(route)...) {
		if !slices.Contains(topics, topic) {
			topics = append(topics, topic)
		}
	}

	return topics
}

// Shape is what the page at route lays out from one topic: the part of it
// that, changed, builds the page again. Nil is a topic the page does not lay
// out — it does not draw it, or draws it in place.
//
// Keep this next to the pages. A page that grows a field and is not given it
// here stops being rebuilt for it, which is the one failure this has; the
// tests in topics_test.go hold the cards the sheets update to it.
func Shape(route Route, topic Topic, in bridge.InstanceView) any {
	if !Live(route) {
		return nil
	}

	switch route.Name {
	case RouteHome:
		return homeShape(topic, in)
	case RouteKeys:
		switch topic {
		case TopicKeys:
			// The viewer's list left the parked keys out, so a key a
			// program parked did not appear until something else moved;
			// the Fyne Keys screen draws them, so they are here.
			return []any{in.Borrowed, in.Keys, in.LocalKeys, in.Offers}
		case TopicEndorsements:
			return []any{in.Endorsements, in.Retractions}
		}
	case RouteActivity:
		if topic == TopicActivity {
			return in.Recent
		}
	case RoutePeer:
		if topic == TopicPeers {
			return peerShape(route.ID, in)
		}
	case RouteSettings:
		switch topic {
		case TopicLock:
			// The identity heads the page, and the state decides which of
			// Lock, Seal and Unlock it offers. Away is not drawn here.
			return []any{in.Fingerprint, in.Name, in.Lock}
		case TopicChildren:
			return in.Children
		case TopicSettings:
			// Listen, Tunnel and UnlockAtLogin are the cards behind the
			// sheets: an event is what carries a switch's new state back
			// to its card.
			return []any{in.Listen, in.Locations, in.Settings, in.Tunnel, in.UnlockAtLogin}
		}
	}

	return nil
}

// homeShape is what Home lays out of a topic. A grant's uses are left out:
// Home draws only their count, and moves it in place (homeView.setUses). Laid
// out, every use of a grant built Home again, so an agent working under one
// rebuilt the page for as long as it worked — throwing away the scroll
// position and parsing every face and icon on the page again each time. The
// feed and the instance's own name are moved in place too.
func homeShape(topic Topic, in bridge.InstanceView) any {
	switch topic {
	case TopicGrants:
		return []any{in.Delegations, withoutUses(in.EndedGrants), withoutUses(in.Grants)}
	case TopicKeys:
		return in.Offers
	case TopicPairings:
		return in.Pairings
	case TopicPeers:
		return in.Peers
	case TopicPending:
		return in.Pending
	default:
		return nil
	}
}

// peerShape is the machine a machine's page draws, or nil while the
// instance holds no such machine: another machine moving does not build it
// again.
func peerShape(fingerprint string, in bridge.InstanceView) any {
	for _, peer := range in.Peers {
		if peer.Fingerprint == fingerprint {
			return peer
		}
	}

	return nil
}

// withoutUses is grants as Home lays them out: everything but how often and
// on what they were used.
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

// Live says an event may build the page at route again under the reader.
//
// The rest own data they went and fetched — a request card, one decision out
// of the log, a pairing somebody is halfway through setting up — and
// redrawing those would throw away what somebody is looking at to show them
// the same thing again. No screen in this set may hold a text field
// (decision AF).
//
// A machine's page was among those that own their data until the review of
// decision CE: it asked for the peers topic and never drew it, so a machine
// that went offline with its page open still said online until somebody
// navigated. It is built again when its own machine changes, and only then
// (peerShape); its sheets still ask for it to be drawn again after changing
// the pairing (UI.reread), since the write's event may come before or after.
func Live(route Route) bool {
	switch route.Name {
	case RouteHome, RouteKeys, RouteSettings, RoutePeer:
		return true
	case RouteActivity:
		// The list is live; one decision opened out of it is not.
		return route.ID == ""
	default:
		return false
	}
}

// Repaint says whether an event for topic should build the page at route
// again, given the instance the page was drawn from and the one the event
// left.
func Repaint(route Route, topic Topic, drawn, now bridge.InstanceView) bool {
	if !slices.Contains(PageTopics(route), topic) {
		return false
	}

	return !reflect.DeepEqual(Shape(route, topic, drawn), Shape(route, topic, now))
}
