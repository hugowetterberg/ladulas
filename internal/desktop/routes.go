package desktop

import "github.com/hugowetterberg/ladulas/pkg/bridge"

// Route is a screen of the application window: which one, and for the
// screens about one thing, which thing — a request's id, a peer's
// fingerprint, an audit entry's id.
//
// It is the viewer shell's `#/name/id` fragment as a value (§12, decision
// AA). The window navigates on it rather than on a string a caller spelled
// out, and nothing navigates on its own: a route changes because somebody
// asked for one.
type Route struct {
	Name string
	ID   string
}

// The screens, by name. They are the shell's names, so that a route written
// down in one window means the same in the other while both exist.
const (
	RouteHome     = "home"
	RouteKeys     = "keys"
	RouteActivity = "activity"
	RouteSettings = "settings"
	RouteRules    = "rules"
	RoutePeer     = "peer"
	RoutePair     = "pair"
	RouteRequest  = "request"
	// RouteSync is sync's pages (step 4 of one Ladulås, decision BN).
	// Its ID, when set, is the place to open on this machine, as the sync
	// pages name it: SyncConflicts, or a parent folder's page from the
	// sidebar. Empty is Sync's Home, of whichever machine the pages
	// manage.
	RouteSync = "sync"
)

// SyncConflicts is sync's conflicts page, as a RouteSync ID. It is the
// sync pages' own name for it (appui.PageConflicts), which a test holds the
// two to.
const SyncConflicts = "Conflicts"

// Home is where a window opens when nobody asked for anything in particular.
var Home = Route{Name: RouteHome}

// gates are the store states that leave nothing else worth drawing (§10). A
// locked store still has its keys, still lists its peers and can still be
// approved for by a paired approver, so it is an ordinary screen with an
// Unlock button on it; these three are a gate.
var gates = map[string]bool{
	bridge.StateSealed:     true,
	bridge.StateNotRunning: true,
	bridge.StateNoStore:    true,
}

// Gated says the gate replaces the pane, wherever the reader is standing. A
// store with no key in it cannot answer for anything, and every screen would
// be empty lists and a countdown to nothing; the sidebar stays, so that the
// window still looks like the application it is.
func Gated(lock bridge.LockView) bool {
	return gates[lock.State]
}

// RuleGroupRoute is the Rules page of one group of rules, by its key
// (RuleGroup.Key). RouteRules with no ID is the landing page, which lists
// the groups.
func RuleGroupRoute(key string) Route {
	return Route{Name: RouteRules, ID: key}
}

// The ways a page can arrive.
const (
	// SlideNone puts the page in place at once.
	SlideNone = 0
	// SlideIn is going deeper: the page comes in from the right over the
	// one it replaces, which moves a little to the left.
	SlideIn = 1
	// SlideBack is coming back out: the page leaves to the right and
	// uncovers the one under it.
	SlideBack = -1
)

// SlideOf is how a move from one route to another is drawn. The Rules
// pages slide, from the list of groups into one group and back, and so do
// the Tools pages (decision BQ): a list into one server or command, and one
// Secrets folder into a deeper one. Those are hierarchies a reader walks
// down and up. The sidebar's screens are siblings, and replace each other
// in place.
func SlideOf(from, to Route) int {
	if IsToolsRoute(to.Name) {
		return toolsSlide(from, to)
	}

	if from.Name != RouteRules || to.Name != RouteRules {
		return SlideNone
	}

	switch {
	case from.ID == "" && to.ID != "":
		return SlideIn
	case from.ID != "" && to.ID == "":
		return SlideBack
	default:
		return SlideNone
	}
}
