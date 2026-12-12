package broker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/durationpb"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
)

// MaxStdin bounds the standard input a run carries: it is part of what is
// approved, and a card cannot show an unbounded one.
const MaxStdin = 1 << 20

// Decider is what the broker asks before it runs anything: ladulasd's
// RequestDecision.
type Decider interface {
	RequestDecision(
		ctx context.Context, req *connect.Request[ladulasv1.RequestDecisionRequest],
	) (*connect.Response[ladulasv1.RequestDecisionResponse], error)
}

// Remote is where a command this machine does not publish is asked for:
// ladulasd's RemoteExec, which carries it to the executing trusted machine
// (decision BE).
type Remote interface {
	RemoteExec(
		ctx context.Context, req *connect.Request[ladulasv1.ExecRequest],
	) (*connect.ServerStreamForClient[ladulasv1.ExecResponse], error)
}

// Service is the broker's BrokerService.
type Service struct {
	Published *Published
	Decide    Decider
	// Remote, when set, takes the commands this machine does not publish.
	Remote Remote
	// RemoteMCP, when set, takes the MCP sessions for servers this machine
	// does not publish.
	RemoteMCP RemoteMCP
	// Log takes the servers' standard error and the sessions' troubles.
	Log *slog.Logger
	// Tokens keeps the remote MCP servers' OAuth tokens. Nil reads them
	// from ladulasd, through Decide.
	Tokens TokenStore

	httpOnce sync.Once
	http     *httpServers
	// running is the sessions of published servers open now.
	running runningSessions
	// Home is what a leading ~ means in a working directory.
	Home string
	// Name is this machine's instance name, which the decision reports as the
	// executor.
	Name string
	// Projects resolves synced projects (decision BK): a request's project
	// to this machine's copy, and cwd_allow's project: entries. Nil knows
	// none, and a request's cwd is taken as it stands.
	Projects Projects
}

var _ ladulasv1connect.BrokerServiceHandler = (*Service)(nil)

// instanceNamer is the part of ladulasd's control service that names the instance.
type instanceNamer interface {
	Status(
		ctx context.Context, req *connect.Request[ladulasv1.StatusRequest],
	) (*connect.Response[ladulasv1.StatusResponse], error)
}

// executor is the name a decision reports as the machine running the command:
// the Ladulås instance name, asked of ladulasd each time so that a rename
// shows at once, and Name when ladulasd cannot say. Until 2026-12-09 it was
// always Name, the hostname, which is not what a card or a peer list calls
// the machine.
func (s *Service) executor(ctx context.Context) string {
	asker, ok := s.Decide.(instanceNamer)
	if !ok {
		return s.Name
	}

	resp, err := asker.Status(ctx, connect.NewRequest(&ladulasv1.StatusRequest{}))
	if err != nil || resp.Msg.GetInstanceName() == "" {
		return s.Name
	}

	return resp.Msg.GetInstanceName()
}

// NewService builds the service for the commands published in dir, asking
// decide before every run.
func NewService(dir string, decide Decider, name string) *Service {
	remote, _ := decide.(Remote)

	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}

	return &Service{
		Published: OpenPublished(dir),
		Decide:    decide,
		Remote:    remote,
		Home:      home,
		Name:      name,
	}
}

// PublishedCommands lists the published commands.
func (s *Service) PublishedCommands(
	_ context.Context, _ *connect.Request[ladulasv1.PublishedCommandsRequest],
) (*connect.Response[ladulasv1.PublishedCommandsResponse], error) {
	commands, err := s.Published.Commands()
	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}

	names, err := s.Published.Names()
	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}

	servers, err := s.Servers()
	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}

	out := &ladulasv1.PublishedCommandsResponse{Path: s.Published.Path(), Servers: servers}

	for _, name := range names {
		cmd := commands[name]

		out.Commands = append(out.Commands, &ladulasv1.PublishedCommand{
			Name:        name,
			Description: cmd.Description,
			CwdAllow:    cmd.CwdAllow,
			CwdDefault:  cmd.CwdDefault,
		})
	}

	return connect.NewResponse(out), nil
}

// Exec refuses what is not published or not allowed without asking anybody,
// asks ladulasd about the rest, and runs what is approved.
//
// The refusals come first and are never shown: an unknown command or a
// directory outside cwd_allow is outside what this machine offers, and a
// person asked about it could only say no or be talked into a yes.
func (s *Service) Exec(
	ctx context.Context, req *connect.Request[ladulasv1.ExecRequest],
	stream *connect.ServerStream[ladulasv1.ExecResponse],
) error {
	msg := req.Msg

	cmd, ok, err := s.Published.Command(msg.GetCommand())
	if err != nil {
		return connect.NewError(connect.CodeFailedPrecondition, err)
	}

	// A command this machine does not publish is asked of a trusted machine,
	// unless the request already came from one: a request relayed over the
	// peer channel carries the agent it is for, and relaying it again would
	// send it round the fleet.
	if !ok && s.Remote != nil && msg.GetAgent() == nil {
		return s.forward(ctx, msg, stream)
	}

	if !ok {
		return s.refuse(ctx, stream, fmt.Sprintf("%q is not a published command here", msg.GetCommand()))
	}

	if len(msg.GetStdin()) > MaxStdin {
		return s.refuse(ctx, stream, fmt.Sprintf("standard input is over %d bytes", MaxStdin))
	}

	cwd, err := ResolveCwd(s.withProjects(ctx, cmd), s.Home, s.requestedCwd(ctx, msg), msg.GetCwdImplicit())
	if errors.Is(err, ErrCwdNotAllowed) {
		return s.refuse(ctx, stream, err.Error())
	}

	if err != nil {
		return connect.NewError(connect.CodeInternal, err)
	}

	decision, err := s.Decide.RequestDecision(ctx, connect.NewRequest(&ladulasv1.RequestDecisionRequest{
		Operation: &ladulasv1.RequestDecisionRequest_ToolUse{ToolUse: &ladulasv1.ToolUseRequest{
			Agent:   msg.GetAgent(),
			Command: msg.GetCommand(),
			Argv:    msg.GetArgv(),
			Cwd:     cwd,
		}},
		Timeout: msg.GetTimeout(),
	}))
	if err != nil {
		return fmt.Errorf("ask ladulasd: %w", err)
	}

	if err := stream.Send(&ladulasv1.ExecResponse{Event: &ladulasv1.ExecResponse_Decision{
		Decision: &ladulasv1.ExecDecision{
			Decision:  decision.Msg.GetDecision(),
			Source:    decision.Msg.GetSource(),
			Reason:    decision.Msg.GetReason(),
			RequestId: decision.Msg.GetRequestId(),
			Cwd:       cwd,
			Executor:  s.executor(ctx),
		},
	}}); err != nil {
		return err
	}

	if decision.Msg.GetDecision() != ladulasv1.Decision_DECISION_APPROVE {
		return nil
	}

	// Runs with this machine's own environment and credentials on a
	// requester's behalf (an agent machine's, when relayed), which is safe
	// only because of what came before: the command is one this machine
	// publishes, the directory is inside its cwd_allow, and ladulasd has
	// approved this exact argv for this agent — a rule (not while away) or
	// a person. The agent on the request is the channel's, not the asker's
	// word (peer.asked). Nothing here runs without that approval.
	//
	// Its configured environment goes with it, the values that reference
	// secrets resolved by ladulasd for this approved run alone (decision
	// BQ).
	exit, err := Run(ctx, RunSpec{
		Command:        msg.GetCommand(),
		Args:           msg.GetArgv(),
		Cwd:            cwd,
		Stdin:          msg.GetStdin(),
		Timeout:        time.Duration(cmd.Timeout),
		MaxOutputBytes: cmd.MaxOutputBytes,
		Env:            WithResolved(cmd.Env, decision.Msg.GetSecretEnv()),
	}, func(which Stream, data []byte) error {
		out := ladulasv1.ExecOutput_STREAM_STDOUT
		if which == Stderr {
			out = ladulasv1.ExecOutput_STREAM_STDERR
		}

		return stream.Send(&ladulasv1.ExecResponse{Event: &ladulasv1.ExecResponse_Output{
			Output: &ladulasv1.ExecOutput{Stream: out, Data: data},
		}})
	})
	if err != nil {
		return err
	}

	return stream.Send(&ladulasv1.ExecResponse{Event: &ladulasv1.ExecResponse_Exit{
		Exit: &ladulasv1.ExecExit{
			ExitCode:  int32(exit.Code), //nolint:gosec // an exit code fits.
			Truncated: exit.Truncated,
			Error:     exit.Error,
		},
	}})
}

func (s *Service) forward(
	ctx context.Context, msg *ladulasv1.ExecRequest,
	stream *connect.ServerStream[ladulasv1.ExecResponse],
) error {
	remote, err := s.Remote.RemoteExec(ctx, connect.NewRequest(msg))
	if err != nil {
		return fmt.Errorf("ask a trusted machine: %w", err)
	}

	defer func() { _ = remote.Close() }()

	started := false

	for remote.Receive() {
		started = true

		if err := stream.Send(remote.Msg()); err != nil {
			return err
		}
	}

	err = remote.Err()

	// Nothing to ask is the same answer as nothing published: this machine
	// cannot run it, and no trusted machine was there to.
	if !started && connect.CodeOf(err) == connect.CodeFailedPrecondition {
		return s.refuse(ctx, stream, fmt.Sprintf("%q is not a published command here, "+
			"and no trusted machine could be asked: %v", msg.GetCommand(), err))
	}

	if err != nil {
		return fmt.Errorf("ask a trusted machine: %w", err)
	}

	return nil
}

func (s *Service) refuse(ctx context.Context, stream *connect.ServerStream[ladulasv1.ExecResponse], reason string) error {
	return stream.Send(&ladulasv1.ExecResponse{Event: &ladulasv1.ExecResponse_Decision{
		Decision: &ladulasv1.ExecDecision{
			Decision: ladulasv1.Decision_DECISION_DENY,
			Source:   ladulasv1.DecisionSource_DECISION_SOURCE_HARD_RULE,
			Reason:   reason,
			Executor: s.executor(ctx),
		},
	}})
}

// DecisionTimeout is a timeout for a request, or nil for the signing budget.
func DecisionTimeout(d time.Duration) *durationpb.Duration {
	if d <= 0 {
		return nil
	}

	return durationpb.New(d)
}
