package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"connectrpc.com/connect"

	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/internal/mcpproxy"
	"github.com/hugowetterberg/ladulas/internal/resolve"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// Proxied MCP sessions (decision BG): docat's HPC executor, moved into the
// broker. A session is one server started for one shim, because stdio MCP is
// a per-client protocol; every message from the client that acts on something
// is decided by ladulasd before the server sees it.

// ServersFile is the published MCP servers' file, in the broker's
// configuration directory: docat's mcp.json as it was.
const ServersFile = "mcp.json"

// OpenMethod is the method an MCP session's opening is decided under
// (decision BQ), so that a rule can name the opening apart from the calls.
// It is no MCP method, and a client that sends it is refused rather than
// asked about: its call would otherwise share the opening's rules.
const OpenMethod = "ladulas/open"

// DefaultStartupTimeout bounds how long opening a session waits for the
// server to come up and, on a re-homing, to answer the replayed handshake.
const DefaultStartupTimeout = 30 * time.Second

// DefaultMCPDecisionTimeout is how long a call waits for a decision: docat's
// request_timeout.
const DefaultMCPDecisionTimeout = 10 * time.Minute

// ServerType is how a published MCP server is reached.
type ServerType string

// The published MCP server types, as in the standard mcpServers format.
const (
	// ServerStdio is a child process spoken to over stdio, the default.
	ServerStdio ServerType = "stdio"
	// ServerHTTP is a remote Streamable HTTP endpoint.
	ServerHTTP ServerType = "http"
)

// ServerOptions is the "docat" object of an mcp.json entry, the one
// extension docat made to the standard format, kept under its name so that
// the file reads unchanged.
type ServerOptions struct {
	// ReadOnly declares that every tool the server exposes is read-only.
	ReadOnly bool `json:"readOnly,omitempty"`
}

// MCPServer is one entry of mcp.json. Its command line, URL and environment
// never leave this machine.
type MCPServer struct {
	Type ServerType `json:"type,omitempty"`

	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`

	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`

	Docat *ServerOptions `json:"docat,omitempty"`
}

// Kind returns the server's type, defaulting to [ServerStdio].
func (s MCPServer) Kind() ServerType {
	if s.Type == "" {
		return ServerStdio
	}

	return s.Type
}

// ReadOnly reports whether the server declared every tool read-only.
func (s MCPServer) ReadOnly() bool {
	return s.Docat != nil && s.Docat.ReadOnly
}

// ServerFile is mcp.json, in the standard mcpServers shape.
type ServerFile struct {
	MCPServers map[string]MCPServer `json:"mcpServers"`
}

// ReadServerFile reads mcp.json; a missing file publishes nothing. It is read
// for every session rather than cached: it is small, and a session is rare
// next to the calls inside it.
func ReadServerFile(path string) (ServerFile, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return ServerFile{}, nil
	}

	if err != nil {
		return ServerFile{}, fmt.Errorf("read %s: %w", path, err)
	}

	var file ServerFile

	if err := json.Unmarshal(data, &file); err != nil {
		return ServerFile{}, fmt.Errorf("decode %s: %w", path, err)
	}

	return file, nil
}

// Logf is where a component's diagnostics go.
type Logf func(format string, args ...any)

func discardLogf(string, ...any) {
}

// openOptions is the recorded handshake a session is opened with.
type openOptions struct {
	initializeParams json.RawMessage
	initialized      bool
}

func sortedKeys(m map[string]string) []string {
	return slices.Sorted(maps.Keys(m))
}

// RemoteMCP is where a session for a server this machine does not publish is
// opened: ladulasd's RemoteMCPSession, which carries it to the executing
// trusted machine.
type RemoteMCP func(ctx context.Context) *connect.BidiStreamForClient[
	ladulasv1.MCPSessionRequest, ladulasv1.MCPSessionResponse]

// Servers lists the published MCP servers, sorted by name.
func (s *Service) Servers() ([]*ladulasv1.PublishedServer, error) {
	file, err := ReadServerFile(s.serversPath())
	if err != nil {
		return nil, err
	}

	out := make([]*ladulasv1.PublishedServer, 0, len(file.MCPServers))

	for _, name := range slices.Sorted(maps.Keys(file.MCPServers)) {
		entry := file.MCPServers[name]

		out = append(out, &ladulasv1.PublishedServer{
			Name:     name,
			ReadOnly: entry.ReadOnly(),
			Type:     string(entry.Kind()),
		})
	}

	return out, nil
}

func (s *Service) serversPath() string {
	return filepath.Join(filepath.Dir(s.Published.Path()), ServersFile)
}

// mcpStream is the server side of an MCPSession stream.
type mcpStream = connect.BidiStream[ladulasv1.MCPSessionRequest, ladulasv1.MCPSessionResponse]

// MCPSession serves one proxied MCP session: a server this machine
// publishes, started for this session, or — for one it does not, and a
// session not already relayed from an agent machine — the executing trusted
// machine's, through ladulasd.
func (s *Service) MCPSession(ctx context.Context, stream *mcpStream) error {
	first, err := stream.Receive()
	if err != nil {
		return fmt.Errorf("read the session's opening: %w", err)
	}

	open := first.GetOpen()
	if open == nil {
		return connect.NewError(connect.CodeInvalidArgument,
			errors.New("a session starts with its opening"))
	}

	file, err := ReadServerFile(s.serversPath())
	if err != nil {
		return s.refuseSession(ctx, stream, err.Error())
	}

	entry, published := file.MCPServers[open.GetServer()]

	if !published && s.RemoteMCP != nil && open.GetAgent() == nil {
		return s.forwardSession(ctx, first, stream)
	}

	if !published {
		return s.refuseSession(ctx, stream,
			fmt.Sprintf("%q is not a published MCP server here", open.GetServer()))
	}

	// An entry that references secrets is opened only once the opening is
	// approved, and with the values ladulasd resolved for this session
	// (decision BQ): the broker cannot ask for a secret by name.
	if entry.HasSecrets() {
		var refused string

		entry, refused, err = s.openWithSecrets(ctx, open, entry)
		if localapi.IsSealed(err) {
			return s.refuseSealed(ctx, stream)
		}

		if err != nil {
			return s.refuseSession(ctx, stream, err.Error())
		}

		if refused != "" {
			return s.refuseSession(ctx, stream, refused)
		}
	}

	o := openOptions{
		initializeParams: open.GetInitializeParams(),
		initialized:      open.GetInitialized(),
	}

	var session *mcpSession

	switch entry.Kind() {
	case ServerStdio:
		session, err = openStdio(ctx, open.GetServer(), open.GetSession(), entry, o, s.logf())
	case ServerHTTP:
		session, err = s.httpServers().open(ctx, open.GetServer(), open.GetSession(), entry, o)
	default:
		err = fmt.Errorf("%q has the unknown type %q", open.GetServer(), entry.Kind())
	}

	if err != nil {
		return s.refuseSession(ctx, stream, err.Error())
	}

	defer func() { _ = session.Close() }()

	if err := stream.Send(&ladulasv1.MCPSessionResponse{Frame: &ladulasv1.MCPSessionResponse_Opened{
		Opened: &ladulasv1.MCPSessionOpened{Executor: s.executor(ctx)},
	}}); err != nil {
		return err
	}

	tracked, untrack := s.running.track(open, time.Now())
	defer untrack()

	p := &proxied{
		service:  s,
		stream:   stream,
		session:  session,
		open:     open,
		readOnly: entry.ReadOnly(),
		tracked:  tracked,
	}

	return p.run(ctx)
}

// openWithSecrets asks ladulasd about opening a session of a server whose
// entry references secrets, and on an approval returns the entry with the
// resolved values in place of the references. A refusal is said in
// refused, in the words a call's refusal uses.
func (s *Service) openWithSecrets(
	ctx context.Context, open *ladulasv1.MCPSessionOpen, entry MCPServer,
) (MCPServer, string, error) {
	resp, err := s.Decide.RequestDecision(ctx, connect.NewRequest(&ladulasv1.RequestDecisionRequest{
		Operation: &ladulasv1.RequestDecisionRequest_ToolUse{ToolUse: &ladulasv1.ToolUseRequest{
			Agent:       open.GetAgent(),
			Server:      open.GetServer(),
			SessionOpen: true,
		}},
		Timeout: DecisionTimeout(DefaultMCPDecisionTimeout),
	}))
	if err != nil {
		return entry, "", fmt.Errorf("ask ladulasd to open %s: %w", open.GetServer(), err)
	}

	if resp.Msg.GetDecision() != ladulasv1.Decision_DECISION_APPROVE {
		d := DecisionFromWire(resp.Msg)

		return entry, fmt.Sprintf("opening %s was refused (%s): %s",
			open.GetServer(), d.Source, resp.Msg.GetReason()), nil
	}

	entry.Env = WithResolved(entry.Env, resp.Msg.GetSecretEnv())
	entry.Headers = WithResolved(entry.Headers, resp.Msg.GetSecretHeaders())

	return entry, "", nil
}

// WithResolved is configured values with the resolved ones in place of the
// values that reference secrets. A referencing value ladulasd did not
// resolve is left out rather than passed on as its reference.
func WithResolved(values map[string]string, resolved []*ladulasv1.ResolvedVariable) map[string]string {
	if len(values) == 0 && len(resolved) == 0 {
		return values
	}

	out := make(map[string]string, len(values))

	for name, value := range values {
		if len(resolve.References(value)) == 0 {
			out[name] = value
		}
	}

	for _, v := range resolved {
		if _, configured := values[v.GetName()]; configured {
			out[v.GetName()] = v.GetValue()
		}
	}

	return out
}

func (s *Service) logf() Logf {
	if s.Log == nil {
		return discardLogf
	}

	return func(format string, args ...any) {
		s.Log.Info(fmt.Sprintf(format, args...))
	}
}

func (s *Service) refuseSession(ctx context.Context, stream *mcpStream, reason string) error {
	return stream.Send(&ladulasv1.MCPSessionResponse{Frame: &ladulasv1.MCPSessionResponse_Refused{
		Refused: &ladulasv1.MCPSessionRefused{By: s.executor(ctx), Reason: reason},
	}})
}

// refuseSealed says the session cannot open because ladulasd here is sealed,
// which the shim answers its waiting calls with at once (MCPSessionRefused).
func (s *Service) refuseSealed(ctx context.Context, stream *mcpStream) error {
	return stream.Send(&ladulasv1.MCPSessionResponse{Frame: &ladulasv1.MCPSessionResponse_Refused{
		Refused: &ladulasv1.MCPSessionRefused{
			By: s.executor(ctx), Reason: localapi.ErrSealed.Error(), Sealed: true,
		},
	}})
}

// forwardSession carries the session to the executing trusted machine,
// frames passed through as they are: the inspection happens in the broker
// that runs the server.
func (s *Service) forwardSession(
	ctx context.Context, first *ladulasv1.MCPSessionRequest, stream *mcpStream,
) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	remote := s.RemoteMCP(ctx)

	if err := remote.Send(first); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("ask a trusted machine: %w", err)
	}

	up := make(chan error, 1)

	go func() {
		for {
			msg, err := stream.Receive()
			if err != nil {
				_ = remote.CloseRequest()
				up <- nil

				return
			}

			if err := remote.Send(msg); err != nil {
				up <- nil

				return
			}
		}
	}()

	started := false

	for {
		msg, err := remote.Receive()
		if err != nil {
			_ = remote.CloseResponse()

			if errors.Is(err, io.EOF) {
				return nil
			}

			// Nobody to ask is said as a refusal only before anything was
			// said: the shim then backs off and tries again, as it did
			// while docat had no HPC.
			if !started && connect.CodeOf(err) == connect.CodeFailedPrecondition {
				return connect.NewError(connect.CodeUnavailable,
					fmt.Errorf("no trusted machine could be asked: %w", err))
			}

			return fmt.Errorf("the trusted machine: %w", err)
		}

		started = true

		if err := stream.Send(msg); err != nil {
			return err
		}
	}
}

// proxied is one running session.
type proxied struct {
	service  *Service
	stream   *mcpStream
	session  *mcpSession
	open     *ladulasv1.MCPSessionOpen
	readOnly bool
	// tracked is the session in the broker's list of running ones.
	tracked *runningSession

	sendMu sync.Mutex
}

func (p *proxied) send(data []byte) error {
	p.sendMu.Lock()
	defer p.sendMu.Unlock()

	return p.stream.Send(&ladulasv1.MCPSessionResponse{
		Frame: &ladulasv1.MCPSessionResponse_Data{Data: data},
	})
}

func (p *proxied) sendLine(msg []byte) error {
	line := make([]byte, 0, len(msg)+1)
	line = append(line, msg...)
	line = append(line, '\n')

	return p.send(line)
}

func (p *proxied) run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	serverDone := make(chan error, 1)

	go func() {
		for {
			msg, err := p.session.Recv()
			if err != nil {
				serverDone <- err

				return
			}

			if err := p.sendLine(msg); err != nil {
				serverDone <- err

				return
			}
		}
	}()

	clientDone := make(chan error, 1)

	go func() {
		clientDone <- p.readClient(ctx)
	}()

	select {
	case err := <-serverDone:
		cancel()

		if errors.Is(err, io.EOF) {
			return nil
		}

		return fmt.Errorf("the %s server: %w", p.open.GetServer(), err)
	case err := <-clientDone:
		cancel()

		return err
	}
}

// readClient reads the client's JSON-RPC, forwarding what describes the
// server at once and deciding what acts on something first. The decisions
// run beside the read loop, so a call waiting for a person does not hold up
// a ping.
func (p *proxied) readClient(ctx context.Context) error {
	conn := mcpproxy.NewFrameConn(nil, func() ([]byte, error) {
		for {
			msg, err := p.stream.Receive()
			if err != nil {
				return nil, err //nolint:wrapcheck // io.EOF is compared by identity.
			}

			if data := msg.GetData(); data != nil {
				return data, nil
			}
		}
	}, func() error { return nil })

	dec := mcpproxy.NewDecoder(conn)

	for {
		line, err := dec.ReadLine()
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("read from the client: %w", err)
		}

		call, err := mcpproxy.ParseCall(bytes.Clone(line))
		if err != nil {
			// What cannot be inspected is not forwarded: an id-less
			// action method included, since it could be neither decided
			// nor answered.
			p.service.logf()("%s: dropping a message from the client: %v", p.open.GetServer(), err)

			continue
		}

		// The opening's own method, sent by a client, is no call: it
		// is refused rather than decided, so that a rule about opening
		// a server never answers anything a client says.
		if call.Method == OpenMethod {
			p.refuse(call, mcpproxy.Deny("", mcpproxy.SourceRefused, OpenMethod+" is not a method"))

			continue
		}

		// Forwarded unasked to a server holding this machine's credentials:
		// safe only for the methods that describe the server (initialize,
		// the lists, ping, notifications), which mcpproxy names one by one;
		// anything else, an unknown method included, goes to decide.
		if !call.NeedsApproval() {
			if call.Method == methodInitialize {
				p.tracked.sawInitialize(call.Params)
			}

			if err := p.session.Send(call.Raw); err != nil {
				return fmt.Errorf("write to the %s server: %w", p.open.GetServer(), err)
			}

			continue
		}

		go p.decide(ctx, call)
	}
}

// decide asks ladulasd about one call and forwards it or answers it with
// the refusal.
func (p *proxied) decide(ctx context.Context, call mcpproxy.Call) {
	tool := call.ToolUse(p.open.GetServer())
	tool.Agent = p.open.GetAgent()
	tool.ReadOnly = tool.GetReadOnly() || p.readOnly

	resp, err := p.service.Decide.RequestDecision(ctx, connect.NewRequest(&ladulasv1.RequestDecisionRequest{
		Operation: &ladulasv1.RequestDecisionRequest_ToolUse{ToolUse: tool},
		Timeout:   DecisionTimeout(DefaultMCPDecisionTimeout),
	}))

	var decision mcpproxy.Decision

	switch {
	case ctx.Err() != nil:
		return
	case err != nil:
		decision = mcpproxy.Deny("", mcpproxy.SourceNoApprover,
			fmt.Sprintf("ladulasd could not be asked: %v", err))
	case resp.Msg.GetDecision() == ladulasv1.Decision_DECISION_APPROVE:
		// The call reaches a server running with this machine's
		// credentials (its environment, or the store's OAuth token) on
		// the requester's behalf; ladulasd has just approved this call,
		// tool and arguments for this agent, which is what makes it safe.
		if err := p.session.Send(call.Raw); err != nil {
			p.service.logf()("%s: forward an approved call: %v", p.open.GetServer(), err)
		}

		return
	default:
		decision = DecisionFromWire(resp.Msg)
	}

	p.refuse(call, decision)
}

// refuse answers a call with a refusal as a JSON-RPC error.
func (p *proxied) refuse(call mcpproxy.Call, decision mcpproxy.Decision) {
	answer, err := mcpproxy.ErrorResponse(call.ID, decision)
	if err != nil {
		p.service.logf()("%s: answer a refused call: %v", p.open.GetServer(), err)

		return
	}

	if err := p.sendLine(answer); err != nil {
		p.service.logf()("%s: answer a refused call: %v", p.open.GetServer(), err)
	}
}

// DecisionFromWire renders ladulasd's refusal in the words docat's JSON-RPC
// errors used, so that an agent reads it the same way.
func DecisionFromWire(resp *ladulasv1.RequestDecisionResponse) mcpproxy.Decision {
	source := mcpproxy.SourceNoApprover

	switch resp.GetSource() {
	case ladulasv1.DecisionSource_DECISION_SOURCE_USER:
		source = mcpproxy.SourceHuman
	case ladulasv1.DecisionSource_DECISION_SOURCE_POLICY,
		ladulasv1.DecisionSource_DECISION_SOURCE_GRANT:
		source = mcpproxy.SourceRule
	case ladulasv1.DecisionSource_DECISION_SOURCE_HARD_RULE:
		source = mcpproxy.SourceRefused
	case ladulasv1.DecisionSource_DECISION_SOURCE_TIMEOUT:
		source = mcpproxy.SourceTimeout
	case ladulasv1.DecisionSource_DECISION_SOURCE_CANCELLED:
		source = mcpproxy.SourceCancelled
	case ladulasv1.DecisionSource_DECISION_SOURCE_UNSPECIFIED,
		ladulasv1.DecisionSource_DECISION_SOURCE_NO_APPROVER,
		ladulasv1.DecisionSource_DECISION_SOURCE_ERROR:
	}

	d := mcpproxy.Deny(resp.GetRequestId(), source, resp.GetReason())

	if resp.GetDecision() == ladulasv1.Decision_DECISION_APPROVE {
		d.Allowed = true
	}

	return d
}

// httpServers is the remote servers' executor, made on first use.
func (s *Service) httpServers() *httpServers {
	s.httpOnce.Do(func() {
		tokens := s.Tokens

		if tokens == nil {
			if control, ok := s.Decide.(tokenControl); ok {
				tokens = ControlTokens{Control: control}
			} else {
				tokens = noTokens{}
			}
		}

		s.http = newHTTPServers(tokens, s.logf())
	})

	return s.http
}

// noTokens is a broker with nowhere to keep tokens: every remote server
// authenticates with its static headers or not at all.
type noTokens struct{}

func (noTokens) Load(context.Context, string) ([]byte, bool, error) {
	return nil, false, nil
}

func (noTokens) Save(context.Context, string, []byte) error {
	return errors.New("this broker keeps no tokens")
}

// ControlTokens keeps the tokens in ladulasd's store, through the control
// socket's MCPToken and SaveMCPToken.
type ControlTokens struct {
	Control tokenControl
}

// tokenControl is the part of the control service that keeps the tokens.
type tokenControl interface {
	MCPToken(context.Context, *connect.Request[ladulasv1.MCPTokenRequest]) (
		*connect.Response[ladulasv1.MCPTokenResponse], error)
	SaveMCPToken(context.Context, *connect.Request[ladulasv1.SaveMCPTokenRequest]) (
		*connect.Response[ladulasv1.SaveMCPTokenResponse], error)
}

// Load implements TokenStore.
func (c ControlTokens) Load(ctx context.Context, server string) ([]byte, bool, error) {
	resp, err := c.Control.MCPToken(ctx, connect.NewRequest(&ladulasv1.MCPTokenRequest{Server: server}))
	if err != nil {
		return nil, false, fmt.Errorf("ask ladulasd for the token: %w", err)
	}

	return resp.Msg.GetTokenJson(), resp.Msg.GetFound(), nil
}

// Save implements TokenStore.
func (c ControlTokens) Save(ctx context.Context, server string, token []byte) error {
	_, err := c.Control.SaveMCPToken(ctx, connect.NewRequest(&ladulasv1.SaveMCPTokenRequest{
		Server: server, TokenJson: token,
	}))
	if err != nil {
		return fmt.Errorf("keep the token in ladulasd: %w", err)
	}

	return nil
}
