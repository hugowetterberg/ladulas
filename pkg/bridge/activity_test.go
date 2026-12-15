package bridge_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hugowetterberg/ladulas/pkg/bridge"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// What a past decision can be asked about afterwards (§18).
//
// The promise the log makes is that it records what was in front of somebody,
// and the promise is only worth something if it can be read back: the card
// comes back.

// TestAPastDecisionOpensAsItStood: an activity row is a way back to the card,
// not a summary of one.
func TestAPastDecisionOpensAsItStood(t *testing.T) {
	entry := &ladulasv1.AuditEntry{
		EntryId:   "audit-1",
		Event:     ladulasv1.AuditEvent_AUDIT_EVENT_DECISION,
		RequestId: "req-past",
		Request:   remoteGitRequest(t, "req-past", parentCommit).Msg,
		Response: &ladulasv1.ApprovalResponse{
			Decision: ladulasv1.Decision_DECISION_APPROVE,
			Source:   ladulasv1.DecisionSource_DECISION_SOURCE_USER,
			Reason:   "approved at the phone",
			Approver: &ladulasv1.ApproverInfo{Name: "iPhone"},
		},
		PromptShown: "Sign a commit\ntighten the socket permissions\n",
	}

	session := bridge.NewSession(bridge.Options{
		Name: "phone",
		History: func(_ int) ([]*ladulasv1.AuditEntry, error) {
			return []*ladulasv1.AuditEntry{entry}, nil
		},
	})

	handler := session.Handler()

	recent := session.Recent()
	if len(recent) != 1 || recent[0].ID != "audit-1" {
		t.Fatalf("the activity list is %+v", recent)
	}

	var detail bridge.ActivityDetailView

	getJSON(t, handler, "/api/v1/activity/audit-1", &detail)

	if detail.Outcome != "approved" || detail.Decided != "Answered at iPhone" {
		t.Errorf("the decision reads %q / %q", detail.Outcome, detail.Decided)
	}

	if detail.Reason != "approved at the phone" {
		t.Errorf("the reason is %q", detail.Reason)
	}

	// The card, rendered from the request the log kept — and worded by the same
	// renderer that worded it on the day.
	if !strings.Contains(detail.Request.Subject, "tighten the socket") {
		t.Errorf("the card reads %q / %q",
			detail.Request.Title, detail.Request.Subject)
	}

	if detail.Request.Kind != "git-sign" || detail.Request.Git == nil {
		t.Errorf("the commit card did not come back: %+v", detail.Request)
	}

	// No buttons. The offer to approve for a while was made once.
	if detail.Request.Grant != nil {
		t.Errorf("a decided request still offers %+v", detail.Request.Grant)
	}

	// A decision the log no longer goes back to is a plain answer rather than
	// an empty screen.
	resp := getFrom(t, handler, "/api/v1/activity/audit-404")
	if resp.Code != http.StatusNotFound {
		t.Errorf("an unknown decision answered with %d", resp.Code)
	}
}

// A host that keeps no log has nothing to open, and says so rather than
// pretending the row is missing.
func TestActivityWithoutALogHasNothingToOpen(t *testing.T) {
	session := bridge.NewSession(bridge.Options{Name: "desktop"})

	resp := getFrom(t, session.Handler(), "/api/v1/activity/whatever")
	if resp.Code != http.StatusNotFound {
		t.Fatalf("status %d", resp.Code)
	}

	var body map[string]string

	if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if !strings.Contains(body["error"], "does not go back") {
		t.Errorf("the answer is %q", body["error"])
	}
}

// TestAnActivityRowNamesWhoAsked: the row carries the asking instance, so a
// list can draw that machine's face beside it.
func TestAnActivityRowNamesWhoAsked(t *testing.T) {
	req := remoteGitRequest(t, "req-who", parentCommit).Msg
	req.Requester = &ladulasv1.RequesterInfo{InstanceId: "SHA256:guppy", Name: "guppy"}

	entry := &ladulasv1.AuditEntry{
		EntryId:   "audit-who",
		Event:     ladulasv1.AuditEvent_AUDIT_EVENT_DECISION,
		RequestId: "req-who",
		Request:   req,
		Response:  &ladulasv1.ApprovalResponse{Decision: ladulasv1.Decision_DECISION_DENY},
	}

	session := bridge.NewSession(bridge.Options{
		Name: "phone",
		History: func(_ int) ([]*ladulasv1.AuditEntry, error) {
			return []*ladulasv1.AuditEntry{entry}, nil
		},
	})

	recent := session.Recent()
	if len(recent) != 1 {
		t.Fatalf("the activity list is %+v", recent)
	}

	if recent[0].Requester != "guppy" || recent[0].RequesterFingerprint != "SHA256:guppy" {
		t.Errorf("the row names %q / %q", recent[0].Requester, recent[0].RequesterFingerprint)
	}
}

// TestTheFeedSaysWhatDecided: a copy withdrawn because another approver
// answered first is not this machine's activity, and a refusal nobody made
// says what happened rather than "denied". The Observe activity topic goes
// through the same conversion (ActivityFromAudit), so it is held here too.
func TestTheFeedSaysWhatDecided(t *testing.T) {
	entry := func(id string, decision ladulasv1.Decision, source ladulasv1.DecisionSource) *ladulasv1.AuditEntry {
		return &ladulasv1.AuditEntry{
			EntryId:   id,
			Event:     ladulasv1.AuditEvent_AUDIT_EVENT_DECISION,
			RequestId: "req-" + id,
			Request:   remoteGitRequest(t, "req-"+id, parentCommit).Msg,
			Response:  &ladulasv1.ApprovalResponse{Decision: decision, Source: source},
		}
	}

	deny := ladulasv1.Decision_DECISION_DENY
	entries := []*ladulasv1.AuditEntry{
		entry("approved", ladulasv1.Decision_DECISION_APPROVE, ladulasv1.DecisionSource_DECISION_SOURCE_USER),
		entry("denied", deny, ladulasv1.DecisionSource_DECISION_SOURCE_USER),
		entry("withdrawn", deny, ladulasv1.DecisionSource_DECISION_SOURCE_CANCELLED),
		entry("timeout", deny, ladulasv1.DecisionSource_DECISION_SOURCE_TIMEOUT),
		entry("nobody", deny, ladulasv1.DecisionSource_DECISION_SOURCE_NO_APPROVER),
		entry("error", deny, ladulasv1.DecisionSource_DECISION_SOURCE_ERROR),
		entry("rule", deny, ladulasv1.DecisionSource_DECISION_SOURCE_HARD_RULE),
	}

	want := map[string]string{
		"approved": "approved",
		"denied":   "denied",
		"timeout":  "timed out",
		"nobody":   "no approver",
		"error":    "failed",
		"rule":     "denied",
	}

	session := bridge.NewSession(bridge.Options{
		Name: "laptop",
		History: func(_ int) ([]*ladulasv1.AuditEntry, error) {
			return entries, nil
		},
	})

	for name, recent := range map[string][]bridge.ActivityView{
		"the listing":    session.Recent(),
		"the conversion": bridge.ActivityFromAudit(entries),
	} {
		got := make(map[string]string, len(recent))

		for _, item := range recent {
			got[item.ID] = item.Outcome
		}

		if _, ok := got["withdrawn"]; ok {
			t.Errorf("%s lists a withdrawn copy", name)
		}

		for id, outcome := range want {
			if got[id] != outcome {
				t.Errorf("%s says %q for %s, want %q", name, got[id], id, outcome)
			}
		}
	}
}
