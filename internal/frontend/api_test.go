package frontend_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/pkg/approval"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// apiMethods is every API method, keyed by the route it calls. The test below
// holds it to bridge.Routes exactly, so a route added to the bridge without a
// method here — or a method calling a route that is not the one it is filed
// under — fails rather than leaving a shell to reach for a map.
var apiMethods = map[string]func(a *frontend.API) error{
	"GET /api/v1/instance": func(a *frontend.API) error {
		_, err := a.Instance()

		return err
	},
	"POST /api/v1/reload": func(a *frontend.API) error {
		return a.Reload()
	},
	"GET /api/v1/settings": func(a *frontend.API) error {
		_, err := a.Settings()

		return err
	},
	"POST /api/v1/settings/sign-timeout": func(a *frontend.API) error {
		_, err := a.SetSignTimeout(bridge.SignTimeoutBody{})

		return err
	},
	"POST /api/v1/settings/announce": func(a *frontend.API) error {
		_, err := a.SetAnnounce(false)

		return err
	},
	"GET /api/v1/settings/listen": func(a *frontend.API) error {
		_, err := a.Listen()

		return err
	},
	"POST /api/v1/settings/listen": func(a *frontend.API) error {
		_, err := a.SetListen(bridge.ListenBody{})

		return err
	},
	"POST /api/v1/settings/tunnel": func(a *frontend.API) error {
		_, err := a.SetTunnel(bridge.TunnelBody{})

		return err
	},
	"POST /api/v1/settings/unlock-at-login": func(a *frontend.API) error {
		_, err := a.SetUnlockAtLogin(bridge.UnlockAtLoginBody{})

		return err
	},
	"GET /api/v1/lock": func(a *frontend.API) error {
		_, err := a.LockState()

		return err
	},
	"POST /api/v1/lock/unlock": func(a *frontend.API) error {
		_, err := a.Unlock([]byte("x"))

		return err
	},
	"POST /api/v1/lock/lock": func(a *frontend.API) error {
		_, err := a.Lock(bridge.LockBody{})

		return err
	},
	"GET /api/v1/requests": func(a *frontend.API) error {
		_, err := a.Requests()

		return err
	},
	"GET /api/v1/requests/{id}": func(a *frontend.API) error {
		_, err := a.Request("req-1")

		return err
	},
	"POST /api/v1/requests/{id}/answer": func(a *frontend.API) error {
		return a.Answer("req-1", bridge.AnswerBody{})
	},
	"POST /api/v1/requests/{id}/diff": func(a *frontend.API) error {
		_, err := a.Diff("req-1", bridge.DiffBody{})

		return err
	},
	"POST /api/v1/requests/{id}/strict": func(a *frontend.API) error {
		_, err := a.MakeStrict("req-1", bridge.StrictBody{Marks: []string{"local://prod/"}})

		return err
	},
	"GET /api/v1/activity/{id}": func(a *frontend.API) error {
		_, err := a.Activity("entry-1")

		return err
	},
	"POST /api/v1/peers/revoke": func(a *frontend.API) error {
		return a.RevokePeer(bridge.PeerBody{})
	},
	"POST /api/v1/peers/mesh": func(a *frontend.API) error {
		_, err := a.Mesh()

		return err
	},
	"POST /api/v1/peers/rename": func(a *frontend.API) error {
		_, err := a.RenamePeer(bridge.RenamePeerBody{})

		return err
	},
	"POST /api/v1/peers/keys": func(a *frontend.API) error {
		_, err := a.SetPeerKeys(bridge.PeerKeysBody{})

		return err
	},
	"GET /api/v1/pairings/invitation": func(a *frontend.API) error {
		_, err := a.Invitation()

		return err
	},
	"POST /api/v1/pairings/invite": func(a *frontend.API) error {
		_, err := a.Invite(bridge.InviteBody{})

		return err
	},
	"POST /api/v1/pairings/stop": func(a *frontend.API) error {
		return a.StopInviting()
	},
	"POST /api/v1/pairings/join": func(a *frontend.API) error {
		_, err := a.Join(bridge.JoinBody{})

		return err
	},
	"GET /api/v1/pairings/nearby": func(a *frontend.API) error {
		_, err := a.Nearby()

		return err
	},
	"POST /api/v1/pairings/nearby/stop": func(a *frontend.API) error {
		return a.StopNearby()
	},
	"POST /api/v1/keys": func(a *frontend.API) error {
		_, err := a.GenerateKey(bridge.GenerateKeyBody{})

		return err
	},
	"POST /api/v1/keys/remove": func(a *frontend.API) error {
		return a.RemoveKey(bridge.KeyBody{})
	},
	"POST /api/v1/keys/agent": func(a *frontend.API) error {
		_, err := a.SetKeyAgentUse(bridge.KeyAgentUseBody{})

		return err
	},
	"POST /api/v1/keys/enabled": func(a *frontend.API) error {
		_, err := a.SetKeyEnabled(bridge.KeyEnabledBody{})

		return err
	},
	"POST /api/v1/keys/send": func(a *frontend.API) error {
		_, err := a.SendKey(bridge.SendKeyBody{})

		return err
	},
	"POST /api/v1/keys/forget": func(a *frontend.API) error {
		return a.ForgetLocalKey(bridge.KeyBody{})
	},
	"POST /api/v1/keys/offers/{id}/answer": func(a *frontend.API) error {
		return a.AnswerKeyOffer("offer-1", bridge.KeyOfferAnswerBody{})
	},
	"POST /api/v1/endorsements/retract": func(a *frontend.API) error {
		_, err := a.RetractEndorsement(bridge.RetractEndorsementBody{})

		return err
	},
	"POST /api/v1/pairings/{session}/withdraw": func(a *frontend.API) error {
		return a.Withdraw("session-1")
	},
	"POST /api/v1/grants/{id}/revoke": func(a *frontend.API) error {
		return a.RevokeGrant("grant-1")
	},
	"POST /api/v1/grants/{id}/extend": func(a *frontend.API) error {
		return a.ExtendGrant("grant-1", bridge.ExtendGrantBody{})
	},
	"GET /api/v1/avatar": func(a *frontend.API) error {
		_, err := a.Avatar("SHA256:seed")

		return err
	},
}

// TestEveryRouteHasAnAPIMethod holds frontend.API to bridge.Routes: every
// route has a method, every method is filed under a route, and calling it
// reaches that route and no other.
func TestEveryRouteHasAnAPIMethod(t *testing.T) {
	var (
		mu  sync.Mutex
		hit []string
	)

	// A handler with the bridge's routes and none of its behaviour, which
	// answers every call with a JSON null so that any method can decode it.
	mux := http.NewServeMux()

	routes := make([]string, 0, len(bridge.Routes()))

	for _, route := range bridge.Routes() {
		pattern := route.String()

		routes = append(routes, pattern)

		mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			hit = append(hit, pattern)
			mu.Unlock()

			_, err := w.Write([]byte("null"))
			if err != nil {
				t.Errorf("write the answer: %v", err)
			}
		})
	}

	for _, route := range routes {
		if _, ok := apiMethods[route]; !ok {
			t.Errorf("bridge route %q has no frontend.API method", route)
		}
	}

	for route := range apiMethods {
		if !slices.Contains(routes, route) {
			t.Errorf("frontend.API method filed under %q, which the bridge does not serve", route)
		}
	}

	api := frontend.NewAPI(mux)

	for route, method := range apiMethods {
		mu.Lock()
		hit = nil
		mu.Unlock()

		if err := method(api); err != nil {
			t.Errorf("%s: %v", route, err)

			continue
		}

		mu.Lock()
		got := slices.Clone(hit)
		mu.Unlock()

		if len(got) != 1 || got[0] != route {
			t.Errorf("the method filed under %q called %v", route, got)
		}
	}
}

// presenter records what the session asked to have shown.
type presenter struct {
	mu        sync.Mutex
	presented []string
}

func (p *presenter) Present(req *bridge.PendingRequest) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.presented = append(p.presented, req.ID)
}

func (p *presenter) Dismiss(_ string) {
}

func (p *presenter) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()

	return len(p.presented)
}

func pairingRequest(id string) *approval.Request {
	msg := &ladulasv1.ApprovalRequest{
		RequestId: id,
		Kind:      ladulasv1.RequestKind_REQUEST_KIND_PAIRING,
		Operation: &ladulasv1.ApprovalRequest_Pairing{
			Pairing: &ladulasv1.PairingRequest{
				PeerName:         "builder",
				PeerFingerprint:  "SHA256:thepeer",
				RemoteAddress:    "100.64.0.9:52104",
				PeerMayRequest:   true,
				LocalName:        "desktop",
				LocalFingerprint: "SHA256:ourselves",
			},
		},
	}

	return &approval.Request{Msg: msg, Prompt: approval.RenderPrompt(msg)}
}

// decide puts a request in front of the session and waits until it is on
// screen, returning the channel its answer arrives on.
func decide(
	t *testing.T, session *bridge.Session, host *presenter, req *approval.Request,
) chan *approval.Answer {
	t.Helper()

	before := host.count()
	answers := make(chan *approval.Answer, 1)

	go func() {
		answer, err := session.Decide(context.Background(), req)
		if err != nil {
			answers <- nil

			return
		}

		answers <- answer
	}()

	deadline := time.Now().Add(2 * time.Second)
	for host.count() == before && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}

	if host.count() == before {
		t.Fatal("the request was never presented")
	}

	return answers
}

func TestAPIInstance(t *testing.T) {
	session := bridge.NewSession(bridge.Options{
		Name:        "workstation",
		Fingerprint: "SHA256:instance",
		Presenter:   &presenter{},
	})

	view, err := frontend.NewAPI(session.Handler()).Instance()
	if err != nil {
		t.Fatalf("instance: %v", err)
	}

	if view.Name != "workstation" || view.Fingerprint != "SHA256:instance" {
		t.Fatalf("instance view %+v", view)
	}
}

func TestAPIRequestAndAnswer(t *testing.T) {
	host := &presenter{}
	session := bridge.NewSession(bridge.Options{Name: "desktop", Presenter: host})
	api := frontend.NewAPI(session.Handler())

	answers := decide(t, session, host, pairingRequest("pair-1"))

	view, err := api.Request("pair-1")
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	if view.ID != "pair-1" || view.Pairing == nil {
		t.Fatalf("request view %+v", view)
	}

	pending, err := api.Requests()
	if err != nil {
		t.Fatalf("requests: %v", err)
	}

	if len(pending) != 1 || pending[0].ID != "pair-1" {
		t.Fatalf("pending %+v", pending)
	}

	if err := api.Answer("pair-1", bridge.AnswerBody{Decision: "approve"}); err != nil {
		t.Fatalf("answer: %v", err)
	}

	select {
	case answer := <-answers:
		if answer == nil || answer.Decision != ladulasv1.Decision_DECISION_APPROVE {
			t.Fatalf("the session decided %+v", answer)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the answer never reached the session")
	}
}

// TestAPIAnswerThatLostTheRace is the refusal of a request somebody else has
// settled: it is an error a shell can recognise, not a sentence it has to
// match.
func TestAPIAnswerThatLostTheRace(t *testing.T) {
	host := &presenter{}
	session := bridge.NewSession(bridge.Options{Name: "desktop", Presenter: host})
	api := frontend.NewAPI(session.Handler())

	answers := decide(t, session, host, pairingRequest("pair-2"))

	if err := api.Answer("pair-2", bridge.AnswerBody{Decision: "deny"}); err != nil {
		t.Fatalf("first answer: %v", err)
	}

	<-answers

	err := api.Answer("pair-2", bridge.AnswerBody{Decision: "approve"})
	if !errors.Is(err, bridge.ErrNoSuchRequest) {
		t.Fatalf("the second answer: %v, want bridge.ErrNoSuchRequest", err)
	}

	var failure *frontend.CallError
	if !errors.As(err, &failure) || failure.Status != http.StatusNotFound {
		t.Fatalf("the second answer: %#v", err)
	}

	if err.Error() != bridge.NotWaiting {
		t.Fatalf("the error says %q", err.Error())
	}

	_, err = api.Request("pair-2")
	if !errors.Is(err, bridge.ErrNoSuchRequest) {
		t.Fatalf("reading a settled request: %v", err)
	}
}

// fakeLock is a store with one passphrase.
type fakeLock struct {
	mu         sync.Mutex
	state      string
	passphrase string
	received   []byte
}

func (l *fakeLock) State() bridge.LockView {
	l.mu.Lock()
	defer l.mu.Unlock()

	return bridge.LockView{State: l.state}
}

func (l *fakeLock) Unlock(passphrase []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.received = passphrase

	if string(passphrase) != l.passphrase {
		return errors.New("that is not the passphrase")
	}

	l.state = bridge.StateUnlocked

	return nil
}

func (l *fakeLock) Lock(_ bool) error {
	return nil
}

func TestAPIUnlock(t *testing.T) {
	lock := &fakeLock{state: "sealed", passphrase: "correct horse"}
	session := bridge.NewSession(bridge.Options{
		Name: "desktop", Lock: lock, Presenter: &presenter{},
	})
	api := frontend.NewAPI(session.Handler())

	_, err := api.Unlock([]byte("hunter2"))

	var failure *frontend.CallError
	if !errors.As(err, &failure) || failure.Status != http.StatusForbidden ||
		failure.Message != "that is not the passphrase" {
		t.Fatalf("the wrong passphrase: %#v", err)
	}

	passphrase := []byte("correct horse")

	view, err := api.Unlock(passphrase)
	if err != nil {
		t.Fatalf("unlock: %v", err)
	}

	if view.State != bridge.StateUnlocked {
		t.Fatalf("state %q after unlocking", view.State)
	}

	// The caller's buffer is the caller's: the API neither wipes it nor
	// hands it on, so what the store received was a decoded copy.
	if string(passphrase) != "correct horse" {
		t.Fatalf("the caller's passphrase was changed to %q", passphrase)
	}

	if len(lock.received) > 0 && &lock.received[0] == &passphrase[0] {
		t.Fatal("the store was handed the caller's buffer")
	}
}

// TestAPIErrorBecomesAGoError is the bridge's `{"error": …}` arriving as an
// error with the status beside it, and not as an empty view.
func TestAPIErrorBecomesAGoError(t *testing.T) {
	session := bridge.NewSession(bridge.Options{Name: "headless"})
	api := frontend.NewAPI(session.Handler())

	_, err := api.Settings()

	var failure *frontend.CallError
	if !errors.As(err, &failure) {
		t.Fatalf("settings on a host without any: %#v", err)
	}

	if failure.Status != http.StatusNotImplemented ||
		failure.Message != "this host has no settings to show" {
		t.Fatalf("the failure %+v", failure)
	}

	if errors.Is(err, bridge.ErrNoSuchRequest) {
		t.Fatal("a 501 read as a request that is no longer waiting")
	}
}
