package integration_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/internal/broker"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/pkg/approval"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// trustEachOther writes the two records a pairing would: holder approves for
// agent, and agent may ask holder.
func trustEachOther(t *testing.T, holder, agent *peerInstance) {
	t.Helper()

	record := func(of *peerInstance, approves bool) *storepb.TrustRecord {
		id := of.app.Vault().Identity()

		return &storepb.TrustRecord{
			Fingerprint:       id.Fingerprint(),
			Name:              of.name,
			IdentityPublicKey: id.PublicKey().Marshal(),
			Addresses:         []string{of.address},
			MayApprove:        approves,
			MayRequest:        !approves,
			PairedAt:          timestamppb.Now(),
		}
	}

	if err := agent.app.Vault().PutPeer(record(holder, true)); err != nil {
		t.Fatal(err)
	}

	if err := holder.app.Vault().PutPeer(record(agent, false)); err != nil {
		t.Fatal(err)
	}

	agent.app.Peer().Reconcile()
	holder.app.Peer().Reconcile()
}

// serveBroker runs a broker for a holder, publishing echo, as the holder's
// child (decision BO): its daemon hands an agent machine's exec to it over
// the channel.
func serveBroker(t *testing.T, holder *peerInstance) {
	t.Helper()

	dir := holder.app.Config.BrokerConfigDir()

	if err := broker.WriteCommandFile(filepath.Join(dir, broker.CommandsFile), broker.CommandFile{
		Commands: map[string]broker.Command{"echo": {CwdDefault: "/"}},
	}); err != nil {
		t.Fatal(err)
	}

	startBrokerChild(t, holder)
}

type remoteRun struct {
	executor string
	stdout   string
	err      error
}

func remoteExec(ctx context.Context, control ladulasv1connect.ControlServiceClient, word string) remoteRun {
	stream, err := control.RemoteExec(ctx, connect.NewRequest(&ladulasv1.ExecRequest{
		Command: "echo",
		Argv:    []string{word},
		Timeout: durationpb.New(20 * time.Second),
	}))
	if err != nil {
		return remoteRun{err: err}
	}

	var (
		run remoteRun
		out strings.Builder
	)

	for stream.Receive() {
		switch ev := stream.Msg().GetEvent().(type) {
		case *ladulasv1.ExecResponse_Decision:
			run.executor = ev.Decision.GetExecutor()
		case *ladulasv1.ExecResponse_Output:
			out.Write(ev.Output.GetData())
		}
	}

	run.stdout = out.String()
	run.err = stream.Err()

	return run
}

// Two trusted machines and one agent machine, and execution moved back and
// forth between them: by a pin on the agent machine, by a trusted machine
// taking over, and with a request in flight, which moves to the new machine
// and keeps its deadline. The test docat never had (decision BE).
func TestExecutionMovesBetweenTwoTrustedMachines(t *testing.T) {
	holderA := startPeerInstance(t, "holder-a")
	holderB := startPeerInstance(t, "holder-b")
	agent := startKeylessInstance(t, "agent")

	pairInTier(t, holderA, agent, trust.TierPeerAgent)
	pairInTier(t, holderB, agent, trust.TierPeerAgent)
	serveBroker(t, holderA)
	serveBroker(t, holderB)

	screenA := newScreen(&approval.Answer{Decision: ladulasv1.Decision_DECISION_APPROVE})
	screenB := newScreen(&approval.Answer{Decision: ladulasv1.Decision_DECISION_APPROVE})
	attach(t, holderA.control, screenA)
	attach(t, holderB.control, screenB)

	control := localapi.NewClient(agent.control).Control()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	waitFor(t, "both trusted machines to be up", func() bool {
		resp, err := control.ExecutingHolders(ctx, connect.NewRequest(&ladulasv1.ExecutingHoldersRequest{}))
		if err != nil {
			return false
		}

		up := 0

		for _, h := range resp.Msg.GetHolders() {
			if h.GetOnline() {
				up++
			}
		}

		return up == 2
	})

	pin := func(name string) {
		t.Helper()

		if _, err := control.PinExecutingHolder(ctx, connect.NewRequest(
			&ladulasv1.PinExecutingHolderRequest{Holder: name})); err != nil {
			t.Fatalf("pin %s: %v", name, err)
		}
	}

	for _, name := range []string{"holder-a", "holder-b", "holder-a"} {
		pin(name)

		run := remoteExec(ctx, control, "to "+name)
		if run.err != nil || run.executor != name || run.stdout != "to "+name+"\n" {
			t.Fatalf("pinned to %s: %+v", name, run)
		}
	}

	took, err := localapi.NewClient(holderB.control).Control().TakeExecution(ctx,
		connect.NewRequest(&ladulasv1.TakeExecutionRequest{Claim: true}))
	if err != nil || len(took.Msg.GetTold()) != 1 {
		t.Fatalf("holder-b takes over: %v, %v", took, err)
	}

	if run := remoteExec(ctx, control, "taken"); run.executor != "holder-b" {
		t.Fatalf("after holder-b took over: %+v", run)
	}

	// A request in flight on holder-a, whose desk does not answer, moves to
	// holder-b when the pin does.
	pin("holder-a")

	screenA.answer = nil
	before := len(screenA.cards())

	result := make(chan remoteRun, 1)

	go func() {
		result <- remoteExec(ctx, control, "moved")
	}()

	waitFor(t, "the request to reach holder-a", func() bool {
		return len(screenA.cards()) > before
	})

	pin("holder-b")

	run := <-result
	if run.err != nil || run.executor != "holder-b" || run.stdout != "moved\n" {
		t.Fatalf("the moved request: %+v", run)
	}

	waitFor(t, "holder-a's card to be taken down", func() bool {
		screenA.mu.Lock()
		defer screenA.mu.Unlock()

		return len(screenA.dismissed) > 0
	})

	cards := screenB.cards()
	last := cards[len(cards)-1].Request.Msg

	if got := last.GetTimeout().AsDuration(); got <= 0 || got >= 20*time.Second {
		t.Errorf("the moved request asked holder-b with %s, not what was left of 20s", got)
	}

	if last.GetToolUse().GetAgent().GetMachine() != "agent" {
		t.Errorf("holder-b's card names %q", last.GetToolUse().GetAgent().GetMachine())
	}
}

// An agent machine with no secrets of its own has its env files resolved by
// the trusted machine, whose card names the agent machine from the channel's
// proof (decision BE).
func TestAnAgentMachineResolvesOnTheTrustedMachine(t *testing.T) {
	holder := startPeerInstance(t, "holder")
	agent := startKeylessInstance(t, "agent")

	trustEachOther(t, holder, agent)

	if err := holder.app.Vault().PutSecret("db/password", "s3cret"); err != nil {
		t.Fatal(err)
	}

	screen := newScreen(&approval.Answer{Decision: ladulasv1.Decision_DECISION_APPROVE})
	attach(t, holder.control, screen)

	control := localapi.NewClient(agent.control).Control()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	waitFor(t, "the trusted machine to be up", func() bool {
		resp, err := control.ExecutingHolders(ctx, connect.NewRequest(&ladulasv1.ExecutingHoldersRequest{}))

		return err == nil && len(resp.Msg.GetHolders()) == 1 && resp.Msg.GetHolders()[0].GetOnline()
	})

	resp, err := control.ResolveEnv(ctx, connect.NewRequest(&ladulasv1.ResolveEnvRequest{
		EnvFile:     []byte("PASSWORD={{local://db/password}}\n"),
		EnvFilePath: "/work/ttrun.env",
		Command:     "go",
		Agent:       &ladulasv1.AgentContext{Machine: "somebody else"},
		Timeout:     durationpb.New(20 * time.Second),
	}))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if vars := resp.Msg.GetVariables(); len(vars) != 1 || vars[0].GetValue() != "s3cret" {
		t.Fatalf("resolved %v", vars)
	}

	cards := screen.cards()
	if len(cards) != 1 || cards[0].Request.Msg.GetSecretResolution().GetAgent().GetMachine() != "agent" {
		t.Fatalf("the holder's card: %v", cards)
	}
}

// An agent machine publishes nothing, so what it can ask for is the trusted
// machine's list: `ladulas mcp list` and `commands list` there used to read
// only the local broker and say nothing was published.
func TestAnAgentMachineListsWhatTheTrustedMachinePublishes(t *testing.T) {
	holder := startPeerInstance(t, "holder")
	agent := startKeylessInstance(t, "agent")

	trustEachOther(t, holder, agent)
	serveBroker(t, holder)

	control := localapi.NewClient(agent.control).Control()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	waitFor(t, "the trusted machine to be up", func() bool {
		resp, err := control.ExecutingHolders(ctx, connect.NewRequest(&ladulasv1.ExecutingHoldersRequest{}))

		return err == nil && len(resp.Msg.GetHolders()) == 1 && resp.Msg.GetHolders()[0].GetOnline()
	})

	for _, holderName := range []string{"", "holder"} {
		resp, err := control.RemotePublishedCommands(ctx,
			connect.NewRequest(&ladulasv1.RemotePublishedCommandsRequest{Holder: holderName}))
		if err != nil {
			t.Fatalf("ask %q: %v", holderName, err)
		}

		if resp.Msg.GetExecutor() != "holder" {
			t.Errorf("ask %q: answered by %q", holderName, resp.Msg.GetExecutor())
		}

		if cmds := resp.Msg.GetCommands(); len(cmds) != 1 || cmds[0].GetName() != "echo" {
			t.Errorf("ask %q: published %v", holderName, cmds)
		}
	}

	_, err := control.RemotePublishedCommands(ctx,
		connect.NewRequest(&ladulasv1.RemotePublishedCommandsRequest{Holder: "nobody"}))
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("asking a machine that is not a holder: %v", err)
	}
}
