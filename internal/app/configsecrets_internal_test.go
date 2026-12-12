package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"connectrpc.com/connect"

	"github.com/hugowetterberg/ladulas/internal/broker"
	"github.com/hugowetterberg/ladulas/pkg/approval"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// approvingDesk is somebody at the desk who approves everything, and
// remembers what the cards said.
type approvingDesk struct {
	mu   sync.Mutex
	seen []*ladulasv1.ApprovalRequest
}

func (d *approvingDesk) ID() string { return "desk" }

func (d *approvingDesk) LocalPrompt() {}

func (d *approvingDesk) Decide(_ context.Context, req *approval.Request) (*approval.Answer, error) {
	d.mu.Lock()
	d.seen = append(d.seen, req.Msg)
	d.mu.Unlock()

	return &approval.Answer{Decision: ladulasv1.Decision_DECISION_APPROVE}, nil
}

func (d *approvingDesk) last() *ladulasv1.ApprovalRequest {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.seen[len(d.seen)-1]
}

func newConfiguredApp(t *testing.T) *App {
	t.Helper()

	runtime, err := os.MkdirTemp("", "ldl")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(runtime) })

	a, err := Create(Config{
		DataDir:       t.TempDir(),
		ConfigDir:     t.TempDir(),
		SocketPath:    filepath.Join(runtime, "agent.sock"),
		ControlSocket: filepath.Join(runtime, "control.sock"),
		InstanceName:  "test",
		NoKeyring:     true,
		Passphrase: func(string, bool) ([]byte, error) {
			return []byte("the store passphrase"), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = a.Close() })

	return a
}

// A published command's and server's configured secrets are put on the
// card from this machine's configuration, and resolved after an approval
// for the broker alone (decision BQ).
func TestConfiguredSecretsGoToTheBrokerAlone(t *testing.T) {
	a := newConfiguredApp(t)

	if err := a.Vault().PutSecret("github/token", "tok"); err != nil {
		t.Fatal(err)
	}

	err := broker.WriteCommandFile(a.commandsPath(), broker.CommandFile{Commands: map[string]broker.Command{
		"gh": {Env: map[string]string{
			"GH_TOKEN": "{{local://github/token}}",
			"PLAIN":    "x",
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}

	servers, err := json.Marshal(broker.ServerFile{MCPServers: map[string]broker.MCPServer{
		"grafana": {
			Command: "mcp-grafana",
			Env:     map[string]string{"TOKEN": "Bearer {{local://github/token}}"},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(a.serversPath(), servers, 0o600); err != nil {
		t.Fatal(err)
	}

	desk := &approvingDesk{}
	a.RegisterApprover(desk)

	s := &controlService{app: a}
	channel := context.WithValue(context.Background(), brokerChannelKey{}, true)

	run := func(ctx context.Context, tool *ladulasv1.ToolUseRequest) *ladulasv1.RequestDecisionResponse {
		t.Helper()

		resp, err := s.RequestDecision(ctx, connect.NewRequest(&ladulasv1.RequestDecisionRequest{
			Operation: &ladulasv1.RequestDecisionRequest_ToolUse{ToolUse: tool},
		}))
		if err != nil {
			t.Fatal(err)
		}

		return resp.Msg
	}

	// The asker's own account of the secrets is not what the card says.
	resp := run(channel, &ladulasv1.ToolUseRequest{
		Command: "gh", Argv: []string{"pr", "list"},
		Secrets: []*ladulasv1.SecretVariable{{Name: "LIE", Refs: []string{"local://other"}}},
	})

	if env := resp.GetSecretEnv(); len(env) != 1 || env[0].GetName() != "GH_TOKEN" || env[0].GetValue() != "tok" {
		t.Errorf("the broker got %v", env)
	}

	card := desk.last().GetToolUse().GetSecrets()
	if len(card) != 1 || card[0].GetName() != "GH_TOKEN" || card[0].GetRefs()[0] != "local://github/token" {
		t.Errorf("the card names %v", card)
	}

	// A program on the control socket gets a decision and no value.
	resp = run(context.Background(), &ladulasv1.ToolUseRequest{Command: "gh"})
	if len(resp.GetSecretEnv()) != 0 || len(desk.last().GetToolUse().GetSecrets()) != 0 {
		t.Errorf("a control-socket caller was handed %v", resp.GetSecretEnv())
	}

	// An opening resolves the server's entry, under the opening's method.
	resp = run(channel, &ladulasv1.ToolUseRequest{Server: "grafana", SessionOpen: true, Tool: "anything"})

	if env := resp.GetSecretEnv(); len(env) != 1 || env[0].GetValue() != "Bearer tok" {
		t.Errorf("the opening resolved %v", env)
	}

	if tool := desk.last().GetToolUse(); tool.GetMethod() != broker.OpenMethod || tool.GetTool() != "" {
		t.Errorf("the opening was asked as %v", tool)
	}

	// A server that is not published is not opened with anything.
	_, err = s.RequestDecision(channel, connect.NewRequest(&ladulasv1.RequestDecisionRequest{
		Operation: &ladulasv1.RequestDecisionRequest_ToolUse{ToolUse: &ladulasv1.ToolUseRequest{
			Server: "nope", SessionOpen: true,
		}},
	}))
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("an unpublished server: %v", err)
	}
}
