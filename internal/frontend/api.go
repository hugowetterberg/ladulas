package frontend

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"

	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// API is the bridge as a Go shell sees it: one typed method per route in
// bridge.Routes, each a call through bridge.Call into the session's handler.
//
// It is the one typed client every Go shell uses (§12). The terminal and the
// desktop go through the same handler the webviews do rather than reaching
// into the session, so that every surface answers through one code path — the
// bound on a promise, the audit entry naming what was on screen, and the
// refusal of a request that has since been settled are all on the far side of
// it (decision AK). The dispatch is in-process: no socket, no server, JSON at
// the rate a person reads a screen.
type API struct {
	handler http.Handler
}

// NewAPI builds the client over a bridge handler, which is a
// bridge.Session's Handler() everywhere but in tests.
func NewAPI(handler http.Handler) *API {
	return &API{handler: handler}
}

// CallError is an answer outside 2xx: the status, and the bridge's
// `{"error": …}` sentence when it gave one.
type CallError struct {
	Status  int
	Message string
}

func (e *CallError) Error() string {
	return e.Message
}

// Is lets errors.Is(err, bridge.ErrNoSuchRequest) recognise the bridge's
// refusal of a request that is no longer waiting, which is an answer that
// lost a race rather than one that failed.
func (e *CallError) Is(target error) bool {
	return target == bridge.ErrNoSuchRequest &&
		e.Status == http.StatusNotFound &&
		e.Message == bridge.NotWaiting
}

// Instance is the status pane: who this is, what is waiting, what was decided
// lately, and the store's state.
func (a *API) Instance() (bridge.InstanceView, error) {
	var view bridge.InstanceView

	err := a.call(http.MethodGet, "/api/v1/instance", nil, &view)
	if err != nil {
		return bridge.InstanceView{}, err
	}

	return view, nil
}

// Reload asks the daemon to read its configuration again.
func (a *API) Reload() error {
	return a.call(http.MethodPost, "/api/v1/reload", nil, nil)
}

// Settings is the policy a surface may draw (§9).
func (a *API) Settings() (bridge.SettingsView, error) {
	var view bridge.SettingsView

	err := a.call(http.MethodGet, "/api/v1/settings", nil, &view)
	if err != nil {
		return bridge.SettingsView{}, err
	}

	return view, nil
}

// SetSignTimeout writes the signing budget and answers with the settings as
// they now are.
func (a *API) SetSignTimeout(body bridge.SignTimeoutBody) (bridge.SettingsView, error) {
	var view bridge.SettingsView

	err := a.call(http.MethodPost, "/api/v1/settings/sign-timeout", body, &view)
	if err != nil {
		return bridge.SettingsView{}, err
	}

	return view, nil
}

// SetAnnounce writes whether requests decided without asking are announced
// (decision CA), and answers with the settings as they now are.
func (a *API) SetAnnounce(announce bool) (bridge.SettingsView, error) {
	var view bridge.SettingsView

	err := a.call(http.MethodPost, "/api/v1/settings/announce",
		bridge.AnnounceBody{Enabled: &announce}, &view)
	if err != nil {
		return bridge.SettingsView{}, err
	}

	return view, nil
}

// Listen is where the peer channel listens (§8).
func (a *API) Listen() (bridge.ListenView, error) {
	var view bridge.ListenView

	err := a.call(http.MethodGet, "/api/v1/settings/listen", nil, &view)
	if err != nil {
		return bridge.ListenView{}, err
	}

	return view, nil
}

// SetListen changes where the peer channel listens, or clears the setting.
func (a *API) SetListen(body bridge.ListenBody) (bridge.ListenChangeView, error) {
	var view bridge.ListenChangeView

	err := a.call(http.MethodPost, "/api/v1/settings/listen", body, &view)
	if err != nil {
		return bridge.ListenChangeView{}, err
	}

	return view, nil
}

// SetTunnel turns the tunnel upgrade on or off (decision AX).
func (a *API) SetTunnel(body bridge.TunnelBody) (bridge.TunnelView, error) {
	var view bridge.TunnelView

	err := a.call(http.MethodPost, "/api/v1/settings/tunnel", body, &view)
	if err != nil {
		return bridge.TunnelView{}, err
	}

	return view, nil
}

// SetUnlockAtLogin enrols the platform keychain or forgets it (decision I).
func (a *API) SetUnlockAtLogin(
	body bridge.UnlockAtLoginBody,
) (bridge.UnlockAtLoginView, error) {
	var view bridge.UnlockAtLoginView

	err := a.call(http.MethodPost, "/api/v1/settings/unlock-at-login", body, &view)
	if err != nil {
		return bridge.UnlockAtLoginView{}, err
	}

	return view, nil
}

// LockState is whether the store is open, locked or sealed.
func (a *API) LockState() (bridge.LockView, error) {
	var view bridge.LockView

	err := a.call(http.MethodGet, "/api/v1/lock", nil, &view)
	if err != nil {
		return bridge.LockView{}, err
	}

	return view, nil
}

// Unlock hands the passphrase to the daemon, which is the only process that
// can do anything with it.
//
// The bytes are the caller's to wipe, and this keeps no copy of them: the
// encoded body is wiped before it returns. It is not a guarantee — Go moves
// memory and the daemon has its own copy — but it takes the obvious copy out
// of this process's heap, which is what keystore.Wipe does on the other side
// of the socket.
func (a *API) Unlock(passphrase []byte) (bridge.LockView, error) {
	encoded, err := json.Marshal(bridge.UnlockBody{Passphrase: passphrase})
	if err != nil {
		return bridge.LockView{}, fmt.Errorf("encode the passphrase: %w", err)
	}

	defer wipe(encoded)

	var view bridge.LockView

	err = a.callRaw(http.MethodPost, "/api/v1/lock/unlock", encoded, &view)
	if err != nil {
		return bridge.LockView{}, err
	}

	return view, nil
}

// Lock suspends approval at this instance, or with Seal wipes the key.
func (a *API) Lock(body bridge.LockBody) (bridge.LockView, error) {
	var view bridge.LockView

	err := a.call(http.MethodPost, "/api/v1/lock/lock", body, &view)
	if err != nil {
		return bridge.LockView{}, err
	}

	return view, nil
}

// Requests lists what is waiting for an answer here.
func (a *API) Requests() ([]bridge.PendingView, error) {
	var views []bridge.PendingView

	err := a.call(http.MethodGet, "/api/v1/requests", nil, &views)
	if err != nil {
		return nil, err
	}

	return views, nil
}

// Request is the card for one waiting request. A request that has been
// settled since is an error matching bridge.ErrNoSuchRequest.
func (a *API) Request(id string) (bridge.RequestView, error) {
	var view bridge.RequestView

	err := a.call(http.MethodGet, "/api/v1/requests/"+url.PathEscape(id), nil, &view)
	if err != nil {
		return bridge.RequestView{}, err
	}

	return view, nil
}

// Answer decides a waiting request. An answer that lost the race to another
// approver is an error matching bridge.ErrNoSuchRequest.
func (a *API) Answer(id string, body bridge.AnswerBody) error {
	return a.call(http.MethodPost,
		"/api/v1/requests/"+url.PathEscape(id)+"/answer", body, nil)
}

// Diff asks the requester for the rest of a diff the caps cut short (§5). An
// empty path in the body means the whole of it.
func (a *API) Diff(id string, body bridge.DiffBody) (bridge.DiffView, error) {
	var view bridge.DiffView

	err := a.call(http.MethodPost,
		"/api/v1/requests/"+url.PathEscape(id)+"/diff", body, &view)
	if err != nil {
		return bridge.DiffView{}, err
	}

	return view, nil
}

// MakeStrict asks the requester to mark strict what a request hands over, by
// the labels its card offered (decision BS).
func (a *API) MakeStrict(id string, body bridge.StrictBody) (bridge.StrictMarkedView, error) {
	var view bridge.StrictMarkedView

	err := a.call(http.MethodPost,
		"/api/v1/requests/"+url.PathEscape(id)+"/strict", body, &view)
	if err != nil {
		return bridge.StrictMarkedView{}, err
	}

	return view, nil
}

// Activity is one past decision, opened again (§18).
func (a *API) Activity(id string) (bridge.ActivityDetailView, error) {
	var view bridge.ActivityDetailView

	err := a.call(http.MethodGet, "/api/v1/activity/"+url.PathEscape(id), nil, &view)
	if err != nil {
		return bridge.ActivityDetailView{}, err
	}

	return view, nil
}

// Mesh introduces the machines this one is trusted for to each other
// (decision BV), and returns the pairs it introduced.
func (a *API) Mesh() ([]string, error) {
	var view bridge.MeshView

	if err := a.call(http.MethodPost, "/api/v1/peers/mesh", struct{}{}, &view); err != nil {
		return nil, err
	}

	return view.Pairs, nil
}

// RevokePeer forgets a paired machine, and everything the pairing lent.
func (a *API) RevokePeer(body bridge.PeerBody) error {
	return a.call(http.MethodPost, "/api/v1/peers/revoke", body, nil)
}

// RenamePeer changes what a paired machine is called here.
func (a *API) RenamePeer(body bridge.RenamePeerBody) (bridge.PeerView, error) {
	var view bridge.PeerView

	err := a.call(http.MethodPost, "/api/v1/peers/rename", body, &view)
	if err != nil {
		return bridge.PeerView{}, err
	}

	return view, nil
}

// SetPeerKeys changes which of this instance's keys a paired machine may use.
func (a *API) SetPeerKeys(body bridge.PeerKeysBody) (bridge.PeerView, error) {
	var view bridge.PeerView

	err := a.call(http.MethodPost, "/api/v1/peers/keys", body, &view)
	if err != nil {
		return bridge.PeerView{}, err
	}

	return view, nil
}

// Invitation is the pairing code on display, if there is one.
func (a *API) Invitation() (bridge.InvitationView, error) {
	var view bridge.InvitationView

	err := a.call(http.MethodGet, "/api/v1/pairings/invitation", nil, &view)
	if err != nil {
		return bridge.InvitationView{}, err
	}

	return view, nil
}

// Invite puts a pairing code on screen (§7, decision AD).
func (a *API) Invite(body bridge.InviteBody) (bridge.InvitationView, error) {
	var view bridge.InvitationView

	err := a.call(http.MethodPost, "/api/v1/pairings/invite", body, &view)
	if err != nil {
		return bridge.InvitationView{}, err
	}

	return view, nil
}

// StopInviting takes the code off display.
func (a *API) StopInviting() error {
	return a.call(http.MethodPost, "/api/v1/pairings/stop", nil, nil)
}

// Join dials a machine that is displaying a code.
func (a *API) Join(body bridge.JoinBody) (bridge.JoinView, error) {
	var view bridge.JoinView

	err := a.call(http.MethodPost, "/api/v1/pairings/join", body, &view)
	if err != nil {
		return bridge.JoinView{}, err
	}

	return view, nil
}

// Nearby lists the machines on the local network showing a PIN, and asking
// is what keeps the host looking (decision AW).
func (a *API) Nearby() ([]bridge.NearbyView, error) {
	var views []bridge.NearbyView

	err := a.call(http.MethodGet, "/api/v1/pairings/nearby", nil, &views)
	if err != nil {
		return nil, err
	}

	return views, nil
}

// StopNearby stops looking now rather than when the host notices nobody is
// asking.
func (a *API) StopNearby() error {
	return a.call(http.MethodPost, "/api/v1/pairings/nearby/stop", nil, nil)
}

// GenerateKey makes a key in the instance's store.
func (a *API) GenerateKey(body bridge.GenerateKeyBody) (bridge.KeyView, error) {
	var view bridge.KeyView

	err := a.call(http.MethodPost, "/api/v1/keys", body, &view)
	if err != nil {
		return bridge.KeyView{}, err
	}

	return view, nil
}

// RemoveKey forgets a key the instance holds.
func (a *API) RemoveKey(body bridge.KeyBody) error {
	return a.call(http.MethodPost, "/api/v1/keys/remove", body, nil)
}

// SetKeyAgentUse puts a key into the agent's identity list or takes it out
// (decision T).
func (a *API) SetKeyAgentUse(body bridge.KeyAgentUseBody) (bridge.KeyView, error) {
	var view bridge.KeyView

	err := a.call(http.MethodPost, "/api/v1/keys/agent", body, &view)
	if err != nil {
		return bridge.KeyView{}, err
	}

	return view, nil
}

// SetKeyEnabled turns a key off, or back on.
func (a *API) SetKeyEnabled(body bridge.KeyEnabledBody) (bridge.KeyView, error) {
	var view bridge.KeyView

	err := a.call(http.MethodPost, "/api/v1/keys/enabled", body, &view)
	if err != nil {
		return bridge.KeyView{}, err
	}

	return view, nil
}

// SendKey hands a portable key to a paired machine (decision S).
//
// The passphrase in the body is the caller's to wipe, and the encoded copy is
// wiped here, as Unlock's is.
func (a *API) SendKey(body bridge.SendKeyBody) (bridge.SentKeyView, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return bridge.SentKeyView{}, fmt.Errorf("encode the request: %w", err)
	}

	defer wipe(encoded)

	var view bridge.SentKeyView

	err = a.callRaw(http.MethodPost, "/api/v1/keys/send", encoded, &view)
	if err != nil {
		return bridge.SentKeyView{}, err
	}

	return view, nil
}

// ForgetLocalKey drops a key a program parked in the agent (decision AU).
func (a *API) ForgetLocalKey(body bridge.KeyBody) error {
	return a.call(http.MethodPost, "/api/v1/keys/forget", body, nil)
}

// AnswerKeyOffer takes a key a peer handed over into the store, or forgets it
// (decision S).
func (a *API) AnswerKeyOffer(id string, body bridge.KeyOfferAnswerBody) error {
	return a.call(http.MethodPost,
		"/api/v1/keys/offers/"+url.PathEscape(id)+"/answer", body, nil)
}

// RetractEndorsement takes back a promise another holder of a key made about
// a machine (decision AG), and says which holders could not be told.
func (a *API) RetractEndorsement(
	body bridge.RetractEndorsementBody,
) (bridge.RetractedView, error) {
	var view bridge.RetractedView

	err := a.call(http.MethodPost, "/api/v1/endorsements/retract", body, &view)
	if err != nil {
		return bridge.RetractedView{}, err
	}

	return view, nil
}

// Withdraw calls a pairing off (§7).
func (a *API) Withdraw(session string) error {
	return a.call(http.MethodPost,
		"/api/v1/pairings/"+url.PathEscape(session)+"/withdraw", nil, nil)
}

// RevokeGrant takes back an "approve for a while" (§9).
func (a *API) RevokeGrant(id string) error {
	return a.call(http.MethodPost,
		"/api/v1/grants/"+url.PathEscape(id)+"/revoke", nil, nil)
}

// ExtendGrant gives a promise more time (decision V).
func (a *API) ExtendGrant(id string, body bridge.ExtendGrantBody) error {
	return a.call(http.MethodPost,
		"/api/v1/grants/"+url.PathEscape(id)+"/extend", body, nil)
}

// Avatar draws the picture that goes beside a fingerprint (§7), as SVG.
func (a *API) Avatar(seed string) ([]byte, error) {
	return a.fetch("/api/v1/avatar?" + url.Values{"seed": {seed}}.Encode())
}

// call runs one request through the handler and reads the answer into into,
// when there is one to read.
func (a *API) call(method, path string, body, into any) error {
	var encoded []byte

	if body != nil {
		marshalled, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode the request: %w", err)
		}

		encoded = marshalled
	}

	return a.callRaw(method, path, encoded, into)
}

// callRaw is the same with the body already encoded, for the callers that
// have to be able to clear the buffer afterwards.
func (a *API) callRaw(method, path string, body []byte, into any) error {
	resp, err := a.roundTrip(method, path, body)
	if err != nil {
		return err
	}

	// A 204, or a caller that wants only the status, has nothing to read.
	if into == nil || len(resp.Body) == 0 {
		return nil
	}

	if err := json.Unmarshal(resp.Body, into); err != nil {
		return fmt.Errorf("read the answer: %w", err)
	}

	return nil
}

// fetch is a GET whose answer is not JSON — the two pictures the bridge draws.
func (a *API) fetch(path string) ([]byte, error) {
	resp, err := a.roundTrip(http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}

	return resp.Body, nil
}

// roundTrip dispatches one call and turns the bridge's `{"error": …}` into a
// CallError.
func (a *API) roundTrip(method, path string, body []byte) (*bridge.CallResponse, error) {
	req := &bridge.CallRequest{Method: method, Path: path}

	if body != nil {
		req.Body = body
		req.ContentType = "application/json"
	}

	resp := bridge.Call(a.handler, req)

	if resp.Status >= 200 && resp.Status <= 299 {
		return resp, nil
	}

	failure := &CallError{
		Status:  resp.Status,
		Message: fmt.Sprintf("the instance answered %d", resp.Status),
	}

	var answer struct {
		Error string `json:"error"`
	}

	err := json.Unmarshal(resp.Body, &answer)
	if err != nil || answer.Error == "" {
		return nil, failure
	}

	failure.Message = answer.Error

	return nil, failure
}

// wipe clears a buffer that held key material.
func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
