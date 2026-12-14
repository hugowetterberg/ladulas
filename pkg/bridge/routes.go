package bridge

import "net/http"

// Route is one call the bridge answers: a method and a path pattern in
// net/http.ServeMux's syntax, wildcards and all.
type Route struct {
	Method  string
	Pattern string
}

// String is the route as ServeMux registers it.
func (r Route) String() string {
	return r.Method + " " + r.Pattern
}

// Routes lists every API call the bridge answers, in the order Handler
// registers them.
//
// It is the list a typed client is checked against: internal/frontend's API
// has one method per entry, and its test fails when a route is added here
// without one. Handler registers from the same table, so the list and what is
// served cannot drift apart. The viewer bundle served under "/" is not a call
// and is not listed.
func Routes() []Route {
	out := make([]Route, len(routeTable))

	for i, entry := range routeTable {
		out[i] = entry.route
	}

	return out
}

type routeEntry struct {
	route  Route
	handle func(s *Session, w http.ResponseWriter, r *http.Request)
}

// routeTable is the API: what Routes reports and what Handler serves.
var routeTable = []routeEntry{
	{Route{http.MethodGet, "/api/v1/instance"}, (*Session).handleInstance},
	{Route{http.MethodPost, "/api/v1/reload"}, (*Session).handleReload},
	{Route{http.MethodGet, "/api/v1/settings"}, (*Session).handleSettings},
	{Route{http.MethodPost, "/api/v1/settings/sign-timeout"}, (*Session).handleSetSignTimeout},
	{Route{http.MethodPost, "/api/v1/settings/announce"}, (*Session).handleSetAnnounce},
	{Route{http.MethodGet, "/api/v1/settings/listen"}, (*Session).handleListen},
	{Route{http.MethodPost, "/api/v1/settings/listen"}, (*Session).handleSetListen},
	{Route{http.MethodPost, "/api/v1/settings/tunnel"}, (*Session).handleSetTunnel},
	{Route{http.MethodPost, "/api/v1/settings/unlock-at-login"}, (*Session).handleSetUnlockAtLogin},
	{Route{http.MethodGet, "/api/v1/lock"}, (*Session).handleLockState},
	{Route{http.MethodPost, "/api/v1/lock/unlock"}, (*Session).handleUnlock},
	{Route{http.MethodPost, "/api/v1/lock/lock"}, (*Session).handleLock},
	{Route{http.MethodGet, "/api/v1/requests"}, (*Session).handleRequests},
	{Route{http.MethodGet, "/api/v1/requests/{id}"}, (*Session).handleRequest},
	{Route{http.MethodPost, "/api/v1/requests/{id}/answer"}, (*Session).handleAnswer},
	{Route{http.MethodPost, "/api/v1/requests/{id}/diff"}, (*Session).handleRequestDiff},
	{Route{http.MethodPost, "/api/v1/requests/{id}/strict"}, (*Session).handleRequestStrict},
	{Route{http.MethodGet, "/api/v1/activity/{id}"}, (*Session).handleActivity},
	// The peer is named in the body rather than in the path: a fingerprint
	// carries slashes, and a path segment that has to be escaped to hold one is
	// a trap for whichever host forgets to.
	{Route{http.MethodPost, "/api/v1/peers/revoke"}, (*Session).handleRevokePeer},
	{Route{http.MethodPost, "/api/v1/peers/mesh"}, (*Session).handleMesh},
	{Route{http.MethodPost, "/api/v1/peers/rename"}, (*Session).handleRenamePeer},
	{Route{http.MethodPost, "/api/v1/peers/keys"}, (*Session).handleSetPeerKeys},
	{Route{http.MethodGet, "/api/v1/pairings/invitation"}, (*Session).handleInvitation},
	{Route{http.MethodPost, "/api/v1/pairings/invite"}, (*Session).handleInvite},
	{Route{http.MethodPost, "/api/v1/pairings/stop"}, (*Session).handleStopInviting},
	{Route{http.MethodPost, "/api/v1/pairings/join"}, (*Session).handleJoin},
	{Route{http.MethodGet, "/api/v1/pairings/nearby"}, (*Session).handleNearby},
	{Route{http.MethodPost, "/api/v1/pairings/nearby/stop"}, (*Session).handleStopNearby},
	{Route{http.MethodPost, "/api/v1/keys"}, (*Session).handleGenerateKey},
	// The key is named in the body for the same reason the peer is: a
	// fingerprint carries slashes.
	{Route{http.MethodPost, "/api/v1/keys/remove"}, (*Session).handleRemoveKey},
	{Route{http.MethodPost, "/api/v1/keys/agent"}, (*Session).handleSetKeyAgentUse},
	{Route{http.MethodPost, "/api/v1/keys/enabled"}, (*Session).handleSetKeyEnabled},
	{Route{http.MethodPost, "/api/v1/keys/send"}, (*Session).handleSendKey},
	{Route{http.MethodPost, "/api/v1/keys/forget"}, (*Session).handleForgetLocalKey},
	{Route{http.MethodPost, "/api/v1/keys/offers/{id}/answer"}, (*Session).handleAnswerKeyOffer},
	{Route{http.MethodPost, "/api/v1/endorsements/retract"}, (*Session).handleRetractEndorsement},
	// {session} is last of the /pairings/ routes by convention rather than by
	// necessity — ServeMux prefers the more specific pattern — but a reader
	// checking that "invite" cannot be read as a session id should not have to
	// know that.
	{Route{http.MethodPost, "/api/v1/pairings/{session}/withdraw"}, (*Session).handleWithdraw},
	{Route{http.MethodPost, "/api/v1/grants/{id}/revoke"}, (*Session).handleRevokeGrant},
	{Route{http.MethodPost, "/api/v1/grants/{id}/extend"}, (*Session).handleExtendGrant},
	{Route{http.MethodGet, "/api/v1/avatar"}, (*Session).handleAvatar},
}
