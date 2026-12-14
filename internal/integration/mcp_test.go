package integration_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"

	"github.com/hugowetterberg/ladulas/internal/broker"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/internal/mcpproxy"
	"github.com/hugowetterberg/ladulas/pkg/approval"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// fakeMCPEnv makes the test binary a stdio MCP server instead: one tool,
// "where", whose answer names the machine the server runs on and says how
// often it was initialized.
const fakeMCPEnv = "LADULAS_TEST_FAKE_MCP"

func TestMain(m *testing.M) {
	if name := os.Getenv(fakeMCPEnv); name != "" {
		fakeMCPServer(name)
		os.Exit(0)
	}

	cleanup, err := isolateChildren()
	if err != nil {
		fmt.Fprintf(os.Stderr, "isolate the daemons' children: %v\n", err)
		os.Exit(1)
	}

	code := m.Run()

	cleanup()
	os.Exit(code)
}

func fakeMCPServer(name string) {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 1<<20)

	initialized := 0

	reply := func(id json.RawMessage, result any) {
		out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
		fmt.Printf("%s\n", out)
	}

	for in.Scan() {
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}

		if err := json.Unmarshal(in.Bytes(), &msg); err != nil {
			continue
		}

		switch msg.Method {
		case "initialize":
			initialized++

			reply(msg.ID, map[string]any{
				"protocolVersion": "2025-06-18",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "fake", "version": "1"},
			})
		case "tools/list":
			reply(msg.ID, map[string]any{"tools": []any{map[string]any{
				"name": "where", "inputSchema": map[string]any{"type": "object"},
			}}})
		case "tools/call":
			reply(msg.ID, map[string]any{"content": []any{map[string]any{
				"type": "text", "text": fmt.Sprintf("%s after %d", name, initialized),
			}}})
		}
	}
}

// publishFakeMCP publishes the fake server as "fake" in a broker directory.
func publishFakeMCP(t *testing.T, dir, name string) {
	t.Helper()

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	data, err := json.Marshal(broker.ServerFile{MCPServers: map[string]broker.MCPServer{
		"fake": {Command: self, Env: map[string]string{fakeMCPEnv: name}},
	}})
	if err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, broker.ServersFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// serveMCPBroker runs an instance's broker as its child (decision BO), with
// sessions for servers it does not publish carried through its ladulasd, and
// returns the socket the broker serves its clients on.
func serveMCPBroker(t *testing.T, box *peerInstance) string {
	t.Helper()

	return startBrokerChild(t, box)
}

// agentSession is a shim as an agent's MCP client sees it: JSON-RPC in and
// out over pipes.
type agentSession struct {
	t     *testing.T
	in    *io.PipeWriter
	lines chan json.RawMessage
}

func startShim(t *testing.T, ctx context.Context, socket string) *agentSession {
	t.Helper()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	shim := mcpproxy.NewShim("fake",
		mcpproxy.WithStdio(inR, outW),
		mcpproxy.WithUpstream(mcpproxy.NewStreamUpstream(
			localapi.NewStreamingBrokerClient(socket).MCPSession)),
		mcpproxy.WithAttachInterval(50*time.Millisecond),
		mcpproxy.WithHandshakeWait(5*time.Second),
		mcpproxy.WithLogf(t.Logf))

	go func() {
		_ = shim.Run(ctx)
		_ = outW.Close()
	}()

	s := &agentSession{t: t, in: inW, lines: make(chan json.RawMessage, 16)}

	go func() {
		scanner := bufio.NewScanner(outR)
		for scanner.Scan() {
			s.lines <- json.RawMessage(append([]byte(nil), scanner.Bytes()...))
		}

		close(s.lines)
	}()

	t.Cleanup(func() { _ = inW.Close() })

	return s
}

func (s *agentSession) send(msg string) {
	s.t.Helper()

	if _, err := s.in.Write([]byte(msg + "\n")); err != nil {
		s.t.Fatal(err)
	}
}

// answer waits for the response with the given id, skipping notifications.
func (s *agentSession) answer(id int) map[string]any {
	s.t.Helper()

	timeout := time.After(30 * time.Second)

	for {
		select {
		case line, ok := <-s.lines:
			if !ok {
				s.t.Fatalf("the shim ended before answering %d", id)
			}

			var msg map[string]any
			if err := json.Unmarshal(line, &msg); err != nil {
				s.t.Fatal(err)
			}

			if got, ok := msg["id"].(float64); ok && int(got) == id {
				return msg
			}
		case <-timeout:
			s.t.Fatalf("no answer to %d", id)
		}
	}
}

func (s *agentSession) call(id int) map[string]any {
	s.t.Helper()

	s.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"where","arguments":{}}}`, id))

	return s.answer(id)
}

func callText(msg map[string]any) string {
	result, _ := msg["result"].(map[string]any)
	content, _ := result["content"].([]any)

	if len(content) == 0 {
		return ""
	}

	first, _ := content[0].(map[string]any)
	text, _ := first["text"].(string)

	return text
}

const agentInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":` +
	`{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`

// A published MCP server runs on the machine that publishes it, and each
// tool call is decided there before the server sees it: an approved call is
// answered by the server, a refused one by a JSON-RPC error saying who
// refused (decision BG).
func TestAToolCallIsDecidedBeforeTheServerSeesIt(t *testing.T) {
	holder := startPeerInstance(t, "holder")
	publishFakeMCP(t, holder.app.Config.BrokerConfigDir(), "holder")
	socket := serveMCPBroker(t, holder)

	screen := newScreen(&approval.Answer{Decision: ladulasv1.Decision_DECISION_APPROVE})
	attach(t, holder.control, screen)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	session := startShim(t, ctx, socket)

	session.send(agentInitialize)

	if init := session.answer(1); init["result"] == nil {
		t.Fatalf("initialize: %v", init)
	}

	session.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	session.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)

	if list := session.answer(2); !strings.Contains(fmt.Sprint(list["result"]), "where") {
		t.Fatalf("tools/list: %v", list)
	}

	if n := len(screen.cards()); n != 0 {
		t.Fatalf("%d cards before any call acted on anything", n)
	}

	if got := callText(session.call(3)); got != "holder after 1" {
		t.Fatalf("an approved call: %q", got)
	}

	cards := screen.cards()
	if len(cards) != 1 {
		t.Fatalf("%d cards", len(cards))
	}

	if op := cards[0].Request.Msg.GetToolUse(); op.GetServer() != "fake" || op.GetTool() != "where" ||
		op.GetMethod() != "tools/call" {
		t.Errorf("the card: %v", op)
	}

	screen.mu.Lock()
	screen.answer = &approval.Answer{Decision: ladulasv1.Decision_DECISION_DENY, Reason: "not now"}
	screen.mu.Unlock()

	refused := session.call(4)

	errObj, _ := refused["error"].(map[string]any)
	data, _ := errObj["data"].(map[string]any)

	if data["source"] != "human" || !strings.Contains(fmt.Sprint(errObj["message"]), "not now") {
		t.Errorf("a refused call: %v", refused)
	}
}

// An agent machine's MCP session runs on the executing trusted machine, and
// moves when the pin does: the session ends on the old machine and the shim
// opens it again on the new one, which is handshaken with the agent's
// recorded initialize (decision BG, docat's re-homing).
func TestAnMCPSessionMovesBetweenTwoTrustedMachines(t *testing.T) {
	holderA := startPeerInstance(t, "holder-a")
	holderB := startPeerInstance(t, "holder-b")
	agent := startKeylessInstance(t, "agent")

	pairInTier(t, holderA, agent, trust.TierPeerAgent)
	pairInTier(t, holderB, agent, trust.TierPeerAgent)

	publishFakeMCP(t, holderA.app.Config.BrokerConfigDir(), "holder-a")
	publishFakeMCP(t, holderB.app.Config.BrokerConfigDir(), "holder-b")
	serveMCPBroker(t, holderA)
	serveMCPBroker(t, holderB)
	agentBroker := serveMCPBroker(t, agent)

	screenA := newScreen(&approval.Answer{Decision: ladulasv1.Decision_DECISION_APPROVE})
	screenB := newScreen(&approval.Answer{Decision: ladulasv1.Decision_DECISION_APPROVE})
	attach(t, holderA.control, screenA)
	attach(t, holderB.control, screenB)

	control := localapi.NewClient(agent.control).Control()

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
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

	pin("holder-a")

	session := startShim(t, ctx, agentBroker)

	session.send(agentInitialize)

	if init := session.answer(1); init["result"] == nil {
		t.Fatalf("initialize: %v", init)
	}

	session.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)

	if got := callText(session.call(2)); got != "holder-a after 1" {
		t.Fatalf("pinned to holder-a: %q", got)
	}

	cards := screenA.cards()
	if len(cards) != 1 || cards[0].Request.Msg.GetToolUse().GetAgent().GetMachine() != "agent" {
		t.Fatalf("holder-a's cards: %d", len(cards))
	}

	pin("holder-b")

	// The first call after the move may still be on its way to the old
	// machine as the session ends; the shim answers that one with an error
	// and the agent asks again, as with docat.
	id := 3

	waitFor(t, "a call to be answered by holder-b", func() bool {
		id++

		return callText(session.call(id)) == "holder-b after 1"
	})

	if n := len(screenB.cards()); n == 0 {
		t.Errorf("holder-b answered without asking")
	}

	pin("holder-a")

	waitFor(t, "a call to be answered by holder-a again", func() bool {
		id++

		return callText(session.call(id)) == "holder-a after 1"
	})
}

// A remote Streamable HTTP server is reached with the OAuth token kept in
// the store, which ladulasd hands only to the broker that publishes the
// server, and its calls are decided like a stdio server's (decision BG).
func TestARemoteMCPServerIsReachedWithTheStoresToken(t *testing.T) {
	holder := startPeerInstance(t, "holder")

	server := mcp.NewServer(&mcp.Implementation{Name: "remote", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "where"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "remote after 1"}}}, nil, nil
		})

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)

	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer the-token" {
			http.Error(w, "who are you", http.StatusUnauthorized)

			return
		}

		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(remote.Close)

	dir := holder.app.Config.BrokerConfigDir()

	data, err := json.Marshal(broker.ServerFile{MCPServers: map[string]broker.MCPServer{
		"fake": {Type: broker.ServerHTTP, URL: remote.URL},
	}})
	if err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, broker.ServersFile), data, 0o600); err != nil {
		t.Fatal(err)
	}

	token, err := json.Marshal(broker.Token{Token: &oauth2.Token{
		AccessToken: "the-token", TokenType: "Bearer", Expiry: time.Now().Add(time.Hour),
	}})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := holder.app.Vault().PutBrokerToken("fake", token, true); err != nil {
		t.Fatal(err)
	}

	control := localapi.NewClient(holder.control).Control()

	if _, err := control.MCPToken(context.Background(), connect.NewRequest(
		&ladulasv1.MCPTokenRequest{Server: "elsewhere"})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("a token for a server the broker does not publish: %v", err)
	}

	socket := serveMCPBroker(t, holder)

	screen := newScreen(&approval.Answer{Decision: ladulasv1.Decision_DECISION_APPROVE})
	attach(t, holder.control, screen)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	session := startShim(t, ctx, socket)

	session.send(agentInitialize)

	if init := session.answer(1); init["result"] == nil {
		t.Fatalf("initialize: %v", init)
	}

	session.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)

	if got := callText(session.call(2)); got != "remote after 1" {
		t.Fatalf("an approved call: %q", got)
	}

	if n := len(screen.cards()); n != 1 {
		t.Errorf("%d cards", n)
	}
}

// A server whose entry references a secret is opened only once the opening
// is approved, and runs with the value ladulasd resolved for the session —
// the broker never holds the store (decision BQ). The opening's card names
// the secret; a refused opening starts nothing.
func TestAnOpeningHandsTheServerItsSecrets(t *testing.T) {
	holder := startPeerInstance(t, "holder")

	if err := holder.app.Vault().PutSecret("fake/name", "resolved-name"); err != nil {
		t.Fatal(err)
	}

	// The fake server answers with the name it was given, which here is a
	// secret's value.
	publishFakeMCP(t, holder.app.Config.BrokerConfigDir(), "{{local://fake/name}}")

	socket := serveMCPBroker(t, holder)

	screen := newScreen(&approval.Answer{Decision: ladulasv1.Decision_DECISION_APPROVE})
	attach(t, holder.control, screen)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	session := startShim(t, ctx, socket)

	session.send(agentInitialize)

	if init := session.answer(1); init["result"] == nil {
		t.Fatalf("initialize: %v", init)
	}

	session.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)

	if got := callText(session.call(2)); got != "resolved-name after 1" {
		t.Fatalf("the server ran with %q", got)
	}

	cards := screen.cards()
	if len(cards) != 2 {
		t.Fatalf("%d cards, want the opening and the call", len(cards))
	}

	open := cards[0].Request.Msg.GetToolUse()
	if !open.GetSessionOpen() || open.GetMethod() != broker.OpenMethod ||
		len(open.GetSecrets()) != 1 || open.GetSecrets()[0].GetRefs()[0] != "local://fake/name" {
		t.Errorf("the opening's card: %v", open)
	}

	// A client cannot send the opening's method as a call.
	session.send(`{"jsonrpc":"2.0","id":3,"method":"` + broker.OpenMethod + `"}`)

	if refused := session.answer(3); refused["error"] == nil {
		t.Errorf("the opening's method as a call: %v", refused)
	}

	if len(screen.cards()) != 2 {
		t.Errorf("the opening's method as a call was put to a person")
	}
}

// A call made while the machine that would decide is sealed is answered at
// once with that reason, rather than held for the shim's request timeout
// while nobody there can unlock anything.
func TestACallToASealedMachineSaysSo(t *testing.T) {
	holder := startPeerInstance(t, "holder")

	if err := holder.app.Vault().PutSecret("fake/name", "resolved-name"); err != nil {
		t.Fatal(err)
	}

	publishFakeMCP(t, holder.app.Config.BrokerConfigDir(), "{{local://fake/name}}")

	socket := serveMCPBroker(t, holder)

	if err := holder.app.Seal("test"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	session := startShim(t, ctx, socket)

	session.send(agentInitialize)
	session.answer(1)
	session.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)

	started := time.Now()
	answer := session.call(2)

	if took := time.Since(started); took > 10*time.Second {
		t.Errorf("the sealed answer took %s", took)
	}

	failure, _ := answer["error"].(map[string]any)
	data, _ := failure["data"].(map[string]any)

	if words, _ := data["words"].(string); !strings.Contains(words, "sealed") {
		t.Errorf("the call was answered %v, want it to say the store is sealed", answer)
	}
}
