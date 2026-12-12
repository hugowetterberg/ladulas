package integration_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/internal/resolve"
	"github.com/hugowetterberg/ladulas/pkg/approval"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

const testEnvFile = `profile: stage
---
DB_URL=postgres://{{local://db/user}}:{{local://db/password}}@${host}/app
PLAIN=literal
`

func resolveRequest() *ladulasv1.ResolveEnvRequest {
	return &ladulasv1.ResolveEnvRequest{
		EnvFile:     []byte(testEnvFile),
		EnvFilePath: "/work/thing/ttrun.env",
		Command:     "go",
		Argv:        []string{"run", "./cmd/thing"},
		Cwd:         "/work/thing",
		Timeout:     durationpb.New(20 * time.Second),
	}
}

// An env file is resolved by the daemon from the store's secrets once the
// engine has approved, and not before: a refusal hands back no values. The
// card carries the references and never a value (decision BD).
func TestAnEnvFileResolvesFromTheStoreOnceApproved(t *testing.T) {
	box := startPeerInstance(t, "holder")
	control := localapi.NewClient(box.control).Control()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	for name, value := range map[string]string{"db/user": "app", "db/password": "s3cret"} {
		if _, err := control.SetSecret(ctx, connect.NewRequest(
			&ladulasv1.SetSecretRequest{Name: name, Value: value})); err != nil {
			t.Fatalf("set %s: %v", name, err)
		}
	}

	if err := resolve.SaveProfiles(box.app.Config.SecretsConfigDir(), map[string]resolve.Profile{
		"stage": {Variables: map[string]string{"host": "db.stage"}},
	}); err != nil {
		t.Fatalf("write the profiles: %v", err)
	}

	list, err := control.ListSecrets(ctx, connect.NewRequest(&ladulasv1.ListSecretsRequest{Prefix: "db/"}))
	if err != nil || len(list.Msg.GetNames()) != 2 {
		t.Fatalf("list: %v, %v", list, err)
	}

	host := newScreen(&approval.Answer{
		Decision: ladulasv1.Decision_DECISION_DENY,
		Reason:   "not now",
	})
	attach(t, box.control, host)

	refused, err := control.ResolveEnv(ctx, connect.NewRequest(resolveRequest()))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if refused.Msg.GetDecision() != ladulasv1.Decision_DECISION_DENY || len(refused.Msg.GetVariables()) != 0 {
		t.Fatalf("a refusal came back as %v with %d values",
			refused.Msg.GetDecision(), len(refused.Msg.GetVariables()))
	}

	cards := host.cards()
	if len(cards) != 1 {
		t.Fatalf("%d cards", len(cards))
	}

	op := cards[0].Request.Msg.GetSecretResolution()
	if op.GetEnvFile() != "/work/thing/ttrun.env" || len(op.GetRefs()) != 2 ||
		op.GetRefs()[0] != "local://db/user" {
		t.Errorf("the card's resolution: %v", op)
	}

	// The answer is read when the next card arrives, after this one's
	// decision came back.
	host.answer = &approval.Answer{Decision: ladulasv1.Decision_DECISION_APPROVE}

	resp, err := control.ResolveEnv(ctx, connect.NewRequest(resolveRequest()))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	got := map[string]string{}
	for _, v := range resp.Msg.GetVariables() {
		got[v.GetName()] = v.GetValue()
	}

	if got["DB_URL"] != "postgres://app:s3cret@db.stage/app" || got["PLAIN"] != "literal" {
		t.Errorf("resolved %v", got)
	}

	if resp.Msg.GetProfile() != "stage" {
		t.Errorf("profile %q", resp.Msg.GetProfile())
	}
}

// A strict secret is a person's to hand over whatever a rule says, marking
// one takes effect at once, and lifting the mark is itself a request a
// person decides (decision BP).
func TestAStrictSecretIsAPersonsAndSoIsLiftingIt(t *testing.T) {
	box := startPeerInstance(t, "holder")
	control := localapi.NewClient(box.control).Control()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	for name, value := range map[string]string{"db/user": "app", "db/password": "s3cret"} {
		if _, err := control.SetSecret(ctx, connect.NewRequest(
			&ladulasv1.SetSecretRequest{Name: name, Value: value})); err != nil {
			t.Fatalf("set %s: %v", name, err)
		}
	}

	if err := resolve.SaveProfiles(box.app.Config.SecretsConfigDir(), map[string]resolve.Profile{
		"stage": {Variables: map[string]string{"host": "db.stage"}},
	}); err != nil {
		t.Fatalf("write the profiles: %v", err)
	}

	host := newScreen(&approval.Answer{Decision: ladulasv1.Decision_DECISION_DENY, Reason: "not now"})
	attach(t, box.control, host)

	if _, err := control.SaveToolRule(ctx, connect.NewRequest(&ladulasv1.SaveToolRuleRequest{
		Rule: &ladulasv1.ToolRule{
			Id: "thing-env", Effect: "allow", MatchJson: `{"kind": "secrets", "envfile": "/work/thing/*"}`,
		},
	})); err != nil {
		t.Fatalf("save a rule: %v", err)
	}

	source := func() ladulasv1.DecisionSource {
		t.Helper()

		resp, err := control.ResolveEnv(ctx, connect.NewRequest(resolveRequest()))
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}

		return resp.Msg.GetSource()
	}

	if got := source(); got != ladulasv1.DecisionSource_DECISION_SOURCE_POLICY {
		t.Fatalf("before the mark, decided by %v", got)
	}

	marked, err := control.SetSecretStrict(ctx, connect.NewRequest(
		&ladulasv1.SetSecretStrictRequest{Target: "db/", Strict: true}))
	if err != nil || len(marked.Msg.GetMarks().GetFolders()) != 1 {
		t.Fatalf("mark: %v, %v", marked, err)
	}

	if got := source(); got != ladulasv1.DecisionSource_DECISION_SOURCE_USER {
		t.Fatalf("a strict secret was decided by %v", got)
	}

	cards := host.cards()
	last := cards[len(cards)-1].Request

	if !strings.Contains(strings.Join(last.Prompt.Warnings, "\n"), "Strict: a rule cannot answer this") {
		t.Errorf("the card says %q", last.Prompt.Warnings)
	}

	// The person says no to lifting it, and it stays.
	lift := &ladulasv1.SetSecretStrictRequest{Target: "db/", Timeout: durationpb.New(20 * time.Second)}

	refused, err := control.SetSecretStrict(ctx, connect.NewRequest(lift))
	if err != nil {
		t.Fatalf("lift: %v", err)
	}

	if refused.Msg.GetDecision() != ladulasv1.Decision_DECISION_DENY ||
		len(refused.Msg.GetMarks().GetFolders()) != 1 {
		t.Fatalf("a refused lift: %v", refused.Msg)
	}

	card := host.cards()[len(host.cards())-1].Request
	if card.Msg.GetKind() != ladulasv1.RequestKind_REQUEST_KIND_STRICT_LIFT ||
		!strings.Contains(card.Prompt.Title, "db/") ||
		len(card.Msg.GetStrictLift().GetCovered()) != 2 {
		t.Errorf("the lift's card: %q, %v", card.Prompt.Title, card.Msg.GetStrictLift())
	}

	host.answer = &approval.Answer{Decision: ladulasv1.Decision_DECISION_APPROVE}

	lifted, err := control.SetSecretStrict(ctx, connect.NewRequest(lift))
	if err != nil {
		t.Fatalf("lift: %v", err)
	}

	if lifted.Msg.GetDecision() != ladulasv1.Decision_DECISION_APPROVE ||
		len(lifted.Msg.GetMarks().GetFolders()) != 0 {
		t.Fatalf("an approved lift: %v", lifted.Msg)
	}

	if got := source(); got != ladulasv1.DecisionSource_DECISION_SOURCE_POLICY {
		t.Errorf("after the lift, decided by %v", got)
	}
}
