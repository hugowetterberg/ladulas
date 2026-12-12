package bridge_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/hugowetterberg/ladulas/pkg/approval"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// A card for a peer's request asks the peer to mark what it hands over, and
// the card stays up: marking is not an answer (decision BS).
func TestACardAsksTheRequesterToMarkStrict(t *testing.T) {
	host := &presenter{}

	var asked []string

	session := bridge.NewSession(bridge.Options{
		Name:      "phone",
		Presenter: host,
		MakeStrict: func(
			_ context.Context, req *approval.Request, marks []string,
		) ([]string, error) {
			asked = append(asked, req.Msg.GetRequestId())

			return marks, nil
		},
	})

	server := httptest.NewServer(session.Handler())
	t.Cleanup(server.Close)

	f := &diffFixture{fixture: &fixture{session: session, presenter: host, server: server}}

	msg := &ladulasv1.ApprovalRequest{
		RequestId: "req-strict",
		Kind:      ladulasv1.RequestKind_REQUEST_KIND_SECRET_RESOLUTION,
		Requester: &ladulasv1.RequesterInfo{InstanceId: "SHA256:headless", Name: "headless"},
		Operation: &ladulasv1.ApprovalRequest_SecretResolution{
			SecretResolution: &ladulasv1.SecretResolutionRequest{
				EnvFile: "/work/ttrun.env",
				Refs:    []string{"local://prod/db"},
			},
		},
	}

	answers := f.decide(t, &approval.Request{Msg: msg, Prompt: approval.RenderPrompt(msg)})

	status, body := f.post(t, "/api/v1/requests/req-strict/strict", `{"marks":["local://prod/"]}`)
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, body)
	}

	var view bridge.StrictMarkedView
	if err := json.Unmarshal(body, &view); err != nil {
		t.Fatalf("decode: %v\n%s", err, body)
	}

	if !slices.Equal(view.Marked, []string{"local://prod/"}) || !slices.Equal(asked, []string{"req-strict"}) {
		t.Errorf("marked %v, asked about %v", view.Marked, asked)
	}

	if status, _ := f.post(t, "/api/v1/requests/req-strict/strict", `{"marks":[]}`); status != http.StatusBadRequest {
		t.Errorf("no marks was answered %d", status)
	}

	// Still waiting: the card is still there to be answered.
	if status, _ := f.post(t, "/api/v1/requests/req-strict/strict", `{"marks":["local://prod/db"]}`); status != http.StatusOK {
		t.Errorf("the request stopped waiting after a mark: %d", status)
	}

	f.session.Deny("req-strict", "done")
	<-answers

	if status, _ := f.post(t, "/api/v1/requests/req-strict/strict", `{"marks":["local://prod/"]}`); status != http.StatusNotFound {
		t.Errorf("a settled request was marked from: %d", status)
	}
}

// A host that cannot ask a requester says so.
func TestAHostWithoutMarkingSaysSo(t *testing.T) {
	f := newDiffFixture(t)

	status, _ := f.post(t, "/api/v1/requests/req-1/strict", `{"marks":["local://prod/"]}`)
	if status != http.StatusNotImplemented {
		t.Errorf("status %d", status)
	}
}
