package app_test

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/durationpb"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// The Tools pages write the broker's files through ladulasd (decision BQ),
// and moving a plain header into the store never sends its value over the
// socket.
func TestToolsConfigWritesAndMovesAHeader(t *testing.T) {
	inst := start(t)
	ctx := context.Background()
	control := inst.client.Control()

	_, err := control.SaveMCPServer(ctx, connect.NewRequest(&ladulasv1.SaveMCPServerRequest{
		Server: &ladulasv1.MCPServerConfig{
			Name: "sentry",
			Type: "http",
			Url:  "https://mcp.sentry.dev/mcp",
			Headers: []*ladulasv1.ConfigVariable{
				{Name: "Authorization", Value: "Bearer plain"},
			},
		},
	}))
	if err != nil {
		t.Fatalf("save a server: %v", err)
	}

	_, err = control.SavePublishedCommand(ctx, connect.NewRequest(&ladulasv1.SavePublishedCommandRequest{
		Command: &ladulasv1.CommandConfig{
			Name:    "gh",
			Timeout: durationpb.New(2 * time.Minute),
			Env:     []*ladulasv1.ConfigVariable{{Name: "GH_TOKEN", Value: "{{local://github/token}}"}},
		},
	}))
	if err != nil {
		t.Fatalf("publish a command: %v", err)
	}

	resp, err := control.ToolsConfig(ctx, connect.NewRequest(&ladulasv1.ToolsConfigRequest{}))
	if err != nil {
		t.Fatal(err)
	}

	if len(resp.Msg.GetServers()) != 1 || !resp.Msg.GetServers()[0].GetPlainAuthorization() {
		t.Fatalf("servers = %v, want sentry with a plain Authorization header", resp.Msg.GetServers())
	}

	cmds := resp.Msg.GetCommands()
	if len(cmds) != 1 || cmds[0].GetTimeout().AsDuration() != 2*time.Minute ||
		len(cmds[0].GetEnv()) != 1 || cmds[0].GetEnv()[0].GetRefs()[0] != "local://github/token" {
		t.Fatalf("commands = %v", cmds)
	}

	moved, err := control.MoveHeaderToSecret(ctx, connect.NewRequest(&ladulasv1.MoveHeaderToSecretRequest{
		Server: "sentry", Header: "Authorization", Secret: "sentry/token",
	}))
	if err != nil {
		t.Fatalf("move the header: %v", err)
	}

	server := moved.Msg.GetServers()[0]
	if server.GetPlainAuthorization() || server.GetHeaders()[0].GetValue() != "{{local://sentry/token}}" {
		t.Errorf("after the move: %v", server)
	}

	value, err := inst.Vault().Secret("sentry/token")
	if err != nil || value != "Bearer plain" {
		t.Errorf("the stored secret = %q, %v", value, err)
	}

	_, err = control.SaveMCPServer(ctx, connect.NewRequest(&ladulasv1.SaveMCPServerRequest{
		Server: &ladulasv1.MCPServerConfig{Name: "sentry", Command: "x"},
	}))
	if connect.CodeOf(err) != connect.CodeAlreadyExists {
		t.Errorf("a new server over an existing name: %v", err)
	}
}

// A profile is written from a screen through ladulasd, and read back with
// its values as the file holds them.
func TestSecretsProfilesAreWrittenThroughLadulasd(t *testing.T) {
	inst := start(t)
	ctx := context.Background()
	control := inst.client.Control()

	resp, err := control.SaveSecretsProfile(ctx, connect.NewRequest(&ladulasv1.SaveSecretsProfileRequest{
		Name:         "stage",
		Variables:    []*ladulasv1.ConfigVariable{{Name: "TOKEN", Value: "{{local://stage/token}}"}},
		ApiEndpoints: []*ladulasv1.ConfigVariable{{Name: "repository", Value: "https://repo.stage.example"}},
	}))
	if err != nil {
		t.Fatalf("save a profile: %v", err)
	}

	profiles := resp.Msg.GetProfiles()
	if len(profiles) != 1 || profiles[0].GetName() != "stage" ||
		profiles[0].GetVariableValues()[0].GetRefs()[0] != "local://stage/token" ||
		profiles[0].GetEndpointValues()[0].GetValue() != "https://repo.stage.example" {
		t.Fatalf("profiles = %v", profiles)
	}

	if _, err := control.SaveSecretsProfile(ctx, connect.NewRequest(&ladulasv1.SaveSecretsProfileRequest{
		Name: "stage",
	})); connect.CodeOf(err) != connect.CodeAlreadyExists {
		t.Errorf("a second stage: %v", err)
	}

	resp, err = control.DeleteSecretsProfile(ctx, connect.NewRequest(&ladulasv1.DeleteSecretsProfileRequest{Name: "stage"}))
	if err != nil || len(resp.Msg.GetProfiles()) != 0 {
		t.Fatalf("after the delete: %v, %v", resp, err)
	}
}

// ToolsStatus answers without a broker, saying the sessions are unknown
// rather than none.
func TestToolsStatusWithoutABroker(t *testing.T) {
	inst := start(t)

	resp, err := inst.client.Control().ToolsStatus(context.Background(),
		connect.NewRequest(&ladulasv1.ToolsStatusRequest{}))
	if err != nil {
		t.Fatal(err)
	}

	if resp.Msg.GetSessionsError() == "" || resp.Msg.GetHandedOutError() != "" {
		t.Errorf("status %v", resp.Msg)
	}
}
