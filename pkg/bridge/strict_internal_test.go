package bridge

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// A run's card carries what it hands over and the marks a card may offer
// from it, from both the env and the headers, each reference once and the
// strict ones left out (decision BS).
func TestAgentViewOffersMarks(t *testing.T) {
	view := RequestView{}

	attachOperation(&view, &ladulasv1.ApprovalRequest{
		Operation: &ladulasv1.ApprovalRequest_ToolUse{ToolUse: &ladulasv1.ToolUseRequest{
			Secrets: []*ladulasv1.SecretVariable{
				{Name: "DB", Refs: []string{"local://prod/db", "local://strict/x"}},
			},
			SecretHeaders: []*ladulasv1.SecretVariable{
				{Name: "Authorization", Refs: []string{"vault://secret/prod/api.token", "local://prod/db"}},
			},
			StrictRefs: []string{"local://strict/x"},
			VaultAddr:  "https://vault.example",
		}},
	})

	agent := view.Agent
	if agent == nil {
		t.Fatal("no agent view")
	}

	if want := []string{"local://prod/db", "local://strict/x", "vault://secret/prod/api.token"}; !slices.Equal(agent.Refs, want) {
		t.Errorf("refs %v, want %v", agent.Refs, want)
	}

	want := []StrictOfferView{
		{Label: "local://prod/db"},
		{Label: "local://prod/", Folder: true},
		{Label: "vault://secret/prod/api"},
		{Label: "vault://secret/prod/", Folder: true},
	}
	if !slices.Equal(agent.StrictOffers, want) {
		t.Errorf("offers %+v, want %+v", agent.StrictOffers, want)
	}

	// The phones read it, so it is in the bridge's camelCase and names no
	// address or target an approver could send back.
	body, err := json.Marshal(agent)
	if err != nil {
		t.Fatal(err)
	}

	for _, key := range []string{`"strictOffers"`, `"strictRefs"`, `"vaultAddr"`} {
		if !strings.Contains(string(body), key) {
			t.Errorf("%s has no %s", body, key)
		}
	}

	if strings.Contains(string(body), `"target"`) || strings.Contains(string(body), `"addr"`) {
		t.Errorf("an offer carries more than its label: %s", body)
	}
}
