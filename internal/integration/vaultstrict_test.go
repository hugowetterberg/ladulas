package integration_test

import (
	"context"
	"io"
	"net/http"
	"slices"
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

// fakeVault answers every Vault read with one field, so that a resolution can
// read a Vault path without a Vault.
func fakeVault(t *testing.T) {
	t.Helper()

	// Every address answers with the one secret, so that what is under test
	// is which address a read is made against, not whether it can be.
	t.Setenv("VAULT_TOKEN", "hvs.test")
	t.Cleanup(resolve.SetTestTransport(roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"data":{"data":{"password":"pw"}}}`)),
		}, nil
	})))
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

// A Vault path marked strict at the configured address is a person's
// whatever a rule says, at that address and at one only the asking
// program's VAULT_ADDR names, and not at another configured one; every
// path a resolution reads is recorded (decision BP, step 5).
func TestAStrictVaultPathIsAPersons(t *testing.T) {
	fakeVault(t)

	box := startPeerInstance(t, "holder")
	control := localapi.NewClient(box.control).Control()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	dir := box.app.Config.SecretsConfigDir()

	if err := resolve.SaveConfig(dir, resolve.Config{DefaultVaultAddr: "https://Vault.example/"}); err != nil {
		t.Fatal(err)
	}

	if err := resolve.SaveProfiles(dir, map[string]resolve.Profile{
		"other": {Config: resolve.ProfileConfig{VaultAddr: "https://other.example"}},
	}); err != nil {
		t.Fatal(err)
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

	resolveWith := func(profile string, environ map[string]string) *ladulasv1.ResolveEnvResponse {
		t.Helper()

		resp, err := control.ResolveEnv(ctx, connect.NewRequest(&ladulasv1.ResolveEnvRequest{
			EnvFile:     []byte("DB={{vault://secret/prod/db.password}}\n"),
			EnvFilePath: "/work/thing/ttrun.env",
			Profile:     profile,
			Environ:     environ,
			Timeout:     durationpb.New(20 * time.Second),
		}))
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}

		return resp.Msg
	}

	if got := resolveWith("", nil); got.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_POLICY ||
		len(got.GetVariables()) != 1 {
		t.Fatalf("before the mark: %v", got)
	}

	seen, err := control.SeenVaultPaths(ctx, connect.NewRequest(&ladulasv1.SeenVaultPathsRequest{}))
	if err != nil || len(seen.Msg.GetPaths()) != 1 ||
		seen.Msg.GetPaths()[0].GetPath() != "secret/prod/db" ||
		seen.Msg.GetPaths()[0].GetVaultAddr() != "https://vault.example" {
		t.Fatalf("seen: %v, %v", seen, err)
	}

	marked, err := control.SetSecretStrict(ctx, connect.NewRequest(
		&ladulasv1.SetSecretStrictRequest{Target: "vault://secret//prod/", Strict: true}))
	if err != nil {
		t.Fatalf("mark: %v", err)
	}

	if v := marked.Msg.GetMarks().GetVault(); len(v) != 1 || v[0].GetPath() != "secret/prod/" ||
		v[0].GetVaultAddr() != "https://vault.example" {
		t.Fatalf("marks %v", v)
	}

	if got := resolveWith("", nil); got.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_USER {
		t.Fatalf("a strict path was decided by %v", got.GetSource())
	}

	cards := host.cards()
	op := cards[len(cards)-1].Request.Msg.GetSecretResolution()

	if !slices.Equal(op.GetStrictRefs(), []string{"vault://secret/prod/db.password"}) ||
		op.GetVaultAddr() != "https://vault.example" {
		t.Errorf("the card's resolution: %v", op)
	}

	if got := resolveWith("", map[string]string{"VAULT_ADDR": "https://alias.example"}); got.GetSource() !=
		ladulasv1.DecisionSource_DECISION_SOURCE_USER {
		t.Errorf("an address only the caller names was decided by %v", got.GetSource())
	}

	if got := resolveWith("other", nil); got.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_POLICY {
		t.Errorf("another configured address was decided by %v", got.GetSource())
	}

	// Forgetting the path under the mark hides it from the list and leaves
	// it as strict as it was: the next read of it goes to a person, and is
	// seen again once it is approved.
	forgot, err := control.ForgetSeenVaultPaths(ctx, connect.NewRequest(&ladulasv1.ForgetSeenVaultPathsRequest{
		VaultAddr: "https://vault.example", Path: "vault://secret/prod/",
	}))
	if err != nil || forgot.Msg.GetForgotten() != 1 || len(forgot.Msg.GetPaths()) != 1 ||
		forgot.Msg.GetPaths()[0].GetVaultAddr() != "https://other.example" {
		t.Fatalf("forget: %v, %v", forgot, err)
	}

	if marks, err := control.StrictSecrets(ctx, connect.NewRequest(&ladulasv1.StrictSecretsRequest{})); err != nil ||
		len(marks.Msg.GetVault()) != 1 {
		t.Fatalf("forgetting touched the marks: %v, %v", marks, err)
	}

	host.answer = &approval.Answer{Decision: ladulasv1.Decision_DECISION_APPROVE}

	if got := resolveWith("", nil); got.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_USER {
		t.Fatalf("a forgotten strict path was decided by %v", got.GetSource())
	}

	// Lifting is a person's, and names the address.
	host.answer = &approval.Answer{Decision: ladulasv1.Decision_DECISION_APPROVE}

	lifted, err := control.SetSecretStrict(ctx, connect.NewRequest(&ladulasv1.SetSecretStrictRequest{
		Target: "vault://secret/prod/", VaultAddr: "https://vault.example:443", Timeout: durationpb.New(20 * time.Second),
	}))
	if err != nil {
		t.Fatalf("lift: %v", err)
	}

	card := host.cards()[len(host.cards())-1].Request.Msg.GetStrictLift()
	if lifted.Msg.GetDecision() != ladulasv1.Decision_DECISION_APPROVE || len(lifted.Msg.GetMarks().GetVault()) != 0 ||
		card.GetVaultAddr() != "https://vault.example" ||
		!slices.Equal(card.GetCovered(), []string{"vault://secret/prod/db"}) {
		t.Fatalf("an approved lift: %v, card %v", lifted.Msg, card)
	}

	if got := resolveWith("", nil); got.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_POLICY {
		t.Errorf("after the lift, decided by %v", got.GetSource())
	}
}
