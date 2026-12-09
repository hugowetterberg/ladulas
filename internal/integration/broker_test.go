package integration_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/hugowetterberg/ladulas/internal/broker"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/pkg/approval"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
)

type execResult struct {
	decision *ladulasv1.ExecDecision
	stdout   string
	exit     *ladulasv1.ExecExit
}

func execOn(t *testing.T, client ladulasv1connect.BrokerServiceClient, req *ladulasv1.ExecRequest) execResult {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	stream, err := client.Exec(ctx, connect.NewRequest(req))
	if err != nil {
		t.Fatalf("exec: %v", err)
	}

	var (
		res execResult
		out strings.Builder
	)

	for stream.Receive() {
		switch ev := stream.Msg().GetEvent().(type) {
		case *ladulasv1.ExecResponse_Decision:
			res.decision = ev.Decision
		case *ladulasv1.ExecResponse_Output:
			if ev.Output.GetStream() == ladulasv1.ExecOutput_STREAM_STDOUT {
				out.Write(ev.Output.GetData())
			}
		case *ladulasv1.ExecResponse_Exit:
			res.exit = ev.Exit
		}
	}

	if err := stream.Err(); err != nil {
		t.Fatalf("exec stream: %v", err)
	}

	res.stdout = out.String()

	return res
}

// The broker refuses what is not published without asking, asks ladulasd
// about what is, and runs it only once approved (decision BD).
func TestTheBrokerRunsAPublishedCommandOnceApproved(t *testing.T) {
	box := startPeerInstance(t, "holder")
	control := localapi.NewClient(box.control).Control()

	dir := box.app.Config.BrokerConfigDir()
	work := t.TempDir()

	if err := broker.WriteCommandFile(filepath.Join(dir, broker.CommandsFile), broker.CommandFile{
		Commands: map[string]broker.Command{
			"echo": {Description: "say it", CwdAllow: []string{work}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	service := broker.NewService(dir, control, "holder")
	mux := http.NewServeMux()
	mux.Handle(ladulasv1connect.NewBrokerServiceHandler(service))

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	client := ladulasv1connect.NewBrokerServiceClient(server.Client(), server.URL)

	host := newScreen(&approval.Answer{Decision: ladulasv1.Decision_DECISION_APPROVE})
	attach(t, box.control, host)

	refused := execOn(t, client, &ladulasv1.ExecRequest{Command: "bash", Argv: []string{"-c", "true"}})
	if refused.decision.GetSource() != ladulasv1.DecisionSource_DECISION_SOURCE_HARD_RULE || refused.exit != nil {
		t.Errorf("an unpublished command: %+v", refused)
	}

	outside := execOn(t, client, &ladulasv1.ExecRequest{Command: "echo", Cwd: t.TempDir()})
	if outside.decision.GetDecision() != ladulasv1.Decision_DECISION_DENY {
		t.Errorf("a directory outside cwd_allow: %+v", outside)
	}

	if n := len(host.cards()); n != 0 {
		t.Fatalf("%d cards for requests that were refused before anybody was asked", n)
	}

	ran := execOn(t, client, &ladulasv1.ExecRequest{
		Command: "echo", Argv: []string{"hello"}, Cwd: work,
		Agent: &ladulasv1.AgentContext{Machine: "guppy", Client: "ladulas exec"},
	})
	if ran.decision.GetDecision() != ladulasv1.Decision_DECISION_APPROVE ||
		ran.stdout != "hello\n" || ran.exit.GetExitCode() != 0 {
		t.Fatalf("an approved run: %+v", ran)
	}

	cards := host.cards()
	if len(cards) != 1 {
		t.Fatalf("%d cards", len(cards))
	}

	op := cards[0].Request.Msg.GetToolUse()
	if op.GetCommand() != "echo" || op.GetCwd() != work || op.GetAgent().GetMachine() != "guppy" {
		t.Errorf("the card: %v", op)
	}

	list, err := client.PublishedCommands(context.Background(),
		connect.NewRequest(&ladulasv1.PublishedCommandsRequest{}))
	if err != nil || len(list.Msg.GetCommands()) != 1 || list.Msg.GetCommands()[0].GetDescription() != "say it" {
		t.Errorf("published: %v, %v", list, err)
	}
}
