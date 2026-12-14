package app

import (
	"context"
	"errors"
	"testing"

	"connectrpc.com/connect"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
)

// Printing a secret is an operator's act (decision CB): a holder answers a
// trusted machine's `ladulas secrets get` and refuses an agent machine's
// before anybody is asked, while still resolving for what the agent runs.
func TestOnlyATrustedMachineMayPrintASecret(t *testing.T) {
	a := newConfiguredApp(t)

	if err := a.Vault().PutSecret("grafana-ops/token", "tok"); err != nil {
		t.Fatal(err)
	}

	desk := &approvingDesk{}
	a.RegisterApprover(desk)

	holder := credentialsHandler{app: a, vault: a.Vault()}

	reveal := &ladulasv1.ResolveEnvRequest{
		EnvFile: []byte("SECRET={{local://grafana-ops/token}}\n"),
		Command: "ladulas secrets get",
		Argv:    []string{"grafana-ops/token"},
		Reveal:  true,
	}

	agent := &storepb.TrustRecord{Name: "agentbox", Tier: ladulasv1.PairingTier_PAIRING_TIER_PEER_AGENT}
	trusted := &storepb.TrustRecord{Name: "laptop", Tier: ladulasv1.PairingTier_PAIRING_TIER_TRUSTED}

	_, err := holder.ResolveEnv(context.Background(), agent, reveal)

	var connectErr *connect.Error
	if !errors.As(err, &connectErr) || connectErr.Code() != connect.CodePermissionDenied {
		t.Fatalf("an agent machine's reveal: %v", err)
	}

	out, err := holder.ResolveEnv(context.Background(), trusted, reveal)
	if err != nil {
		t.Fatal(err)
	}

	if out.GetDecision() != ladulasv1.Decision_DECISION_APPROVE ||
		len(out.GetVariables()) != 1 || out.GetVariables()[0].GetValue() != "tok" {
		t.Fatalf("a trusted machine's reveal: %v %v", out.GetDecision(), out.GetVariables())
	}

	// What an agent machine runs is still resolved for it.
	run := &ladulasv1.ResolveEnvRequest{
		EnvFile:     []byte("TOKEN={{local://grafana-ops/token}}\n"),
		EnvFilePath: "/srv/agent/ttrun.env",
		Command:     "mcp-grafana",
	}

	out, err = holder.ResolveEnv(context.Background(), agent, run)
	if err != nil {
		t.Fatal(err)
	}

	if out.GetDecision() != ladulasv1.Decision_DECISION_APPROVE {
		t.Fatalf("an agent machine's run: %v %s", out.GetDecision(), out.GetReason())
	}
}
