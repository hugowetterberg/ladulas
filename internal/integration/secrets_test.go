package integration_test

import (
	"context"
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
