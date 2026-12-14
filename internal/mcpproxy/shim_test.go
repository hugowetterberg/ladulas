package mcpproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeUpstream stands in for the daemon: every Open hands the shim one end
// of an in-memory pipe and runs a fake MCP server on the other, so a whole
// proxied session runs in the test process. allow is how many homes it will
// serve; beyond that an Open fails the way it does when no executing machine is attached.
type fakeUpstream struct {
	mu    sync.Mutex
	serve func(home int, header Stream, conn net.Conn)
	allow int

	headersSeen  []Stream
	sessionsSeen []string
	conns        []net.Conn
}

func (u *fakeUpstream) Open(
	_ context.Context, session string, s Stream,
) (io.ReadWriteCloser, error) {
	u.mu.Lock()
	defer u.mu.Unlock()

	if u.allow <= 0 {
		return nil, errors.New("no executing machine is attached")
	}

	u.allow--

	home := len(u.headersSeen)
	u.headersSeen = append(u.headersSeen, s)
	u.sessionsSeen = append(u.sessionsSeen, session)

	client, server := net.Pipe()
	u.conns = append(u.conns, server)

	go u.serve(home, s, server)

	return client, nil
}

func (u *fakeUpstream) headers() []Stream {
	u.mu.Lock()
	defer u.mu.Unlock()

	return append([]Stream(nil), u.headersSeen...)
}

func (u *fakeUpstream) sessions() []string {
	u.mu.Lock()
	defer u.mu.Unlock()

	return append([]string(nil), u.sessionsSeen...)
}

// closeHome detaches one home, which is what the shim sees when its executing machine
// goes away or another takes over.
func (u *fakeUpstream) closeHome(home int) {
	u.mu.Lock()
	defer u.mu.Unlock()

	_ = u.conns[home].Close()
}

// fakeServer is the MCP server the executing machine would have spawned.
type fakeServer struct {
	initialize json.RawMessage
	tools      func(home int) json.RawMessage
	call       json.RawMessage
	// hang names the methods the server reads and never answers, for the
	// requests that are in flight when a home goes away.
	hang map[string]bool
	// seen carries every method the server was sent, so a test can wait
	// for a message to have arrived.
	seen chan string
}

func (f *fakeServer) serve(home int, _ Stream, conn net.Conn) {
	defer func() {
		_ = conn.Close()
	}()

	dec := NewDecoder(conn)

	for {
		line, err := dec.ReadLine()
		if err != nil {
			return
		}

		c, err := ParseCall(line)
		if err != nil {
			return
		}

		select {
		case f.seen <- c.Method:
		default:
		}

		if c.Response || c.Notification || f.hang[c.Method] {
			continue
		}

		var result json.RawMessage

		switch c.Method {
		case MethodInitialize:
			result = f.initialize
		case MethodToolsList:
			result = f.tools(home)
		case MethodToolsCall:
			result = f.call
		default:
			result = json.RawMessage(`{}`)
		}

		raw, err := resultResponse(c.ID, result)
		if err != nil {
			return
		}

		if err := writeLine(conn, raw); err != nil {
			return
		}
	}
}

// drainSeen returns every method the fake server has been sent so far and
// has not already been reported, without blocking.
func (f *fakeServer) drainSeen() []string {
	var seen []string

	for {
		select {
		case method := <-f.seen:
			seen = append(seen, method)
		default:
			return seen
		}
	}
}

// waitFor blocks until the fake server has been sent the method.
func (f *fakeServer) waitFor(t *testing.T, method string) {
	t.Helper()

	deadline := time.After(3 * time.Second)

	for {
		select {
		case got := <-f.seen:
			if got == method {
				return
			}
		case <-deadline:
			t.Fatalf("the fake server was never sent %s", method)
		}
	}
}

// harness runs a shim against the client-facing pipes a test drives.
type harness struct {
	t     *testing.T
	stdin *io.PipeWriter
	lines chan []byte
	shim  *Shim
	done  chan error
}

func newHarness(t *testing.T, up Upstream, opts ...ShimOption) *harness {
	t.Helper()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	base := []ShimOption{
		WithStdio(inR, outW),
		WithUpstream(up),
		WithSession("session-1"),
		WithAttachInterval(10 * time.Millisecond),
		WithLogf(testLogf(t)),
	}

	shim := NewShim("grafana", append(base, opts...)...)

	ctx, cancel := context.WithCancel(context.Background())

	h := &harness{
		t:     t,
		stdin: inW,
		lines: make(chan []byte, 64),
		shim:  shim,
		done:  make(chan error, 1),
	}

	go func() {
		h.done <- shim.Run(ctx)

		_ = outW.Close()
	}()

	go func() {
		dec := NewDecoder(outR)

		for {
			line, err := dec.ReadLine()
			if err != nil {
				close(h.lines)

				return
			}

			h.lines <- bytes.Clone(line)
		}
	}()

	t.Cleanup(func() {
		_ = inW.Close()

		select {
		case err := <-h.done:
			if err != nil {
				t.Logf("the shim stopped: %v", err)
			}
		case <-time.After(3 * time.Second):
			cancel()
			t.Error("the shim did not stop when its stdin closed")
		}

		cancel()
	})

	return h
}

// testLogf is t.Logf that falls silent once the test is over, so that a
// goroutine outliving it cannot panic on a finished test.
func testLogf(t *testing.T) func(format string, args ...any) {
	var (
		mu   sync.Mutex
		over bool
	)

	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()

		over = true
	})

	return func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()

		if over {
			return
		}

		t.Logf(format, args...)
	}
}

func (h *harness) send(raw string) {
	h.t.Helper()

	if err := writeLine(h.stdin, []byte(raw)); err != nil {
		h.t.Fatalf("write to the shim: %v", err)
	}
}

func (h *harness) recv() Call {
	h.t.Helper()

	select {
	case line, ok := <-h.lines:
		if !ok {
			h.t.Fatal("the shim closed its output")
		}

		c, err := ParseCall(line)
		if err != nil {
			h.t.Fatalf("parse %s: %v", line, err)
		}

		return c
	case <-time.After(5 * time.Second):
		h.t.Fatal("timed out waiting for the shim to answer")

		return Call{}
	}
}

// recvResponse reads the next message and insists it answers the given id.
func (h *harness) recvResponse(id int64) Call {
	h.t.Helper()

	c := h.recv()

	if !c.Response {
		h.t.Fatalf("got %s, want a response to %d", c.Method, id)
	}

	if c.ID != id {
		h.t.Fatalf("got a response to %#v, want one to %d", c.ID, id)
	}

	return c
}

// jsonrpcError digs the error out of a response, which [ParseCall] keeps
// only the result of.
func jsonrpcError(t *testing.T, raw json.RawMessage) (int, ErrorData) {
	t.Helper()

	var msg struct {
		Error *struct {
			Code int       `json:"code"`
			Data ErrorData `json:"data"`
		} `json:"error"`
	}

	if err := json.Unmarshal(raw, &msg); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}

	if msg.Error == nil {
		t.Fatalf("%s carries no error", raw)
	}

	return msg.Error.Code, msg.Error.Data
}

const clientInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize",` +
	`"params":{"protocolVersion":"2025-06-18","capabilities":{},` +
	`"clientInfo":{"name":"claude-code","version":"1"}}}`

func newFakeServer(tools func(home int) json.RawMessage) *fakeServer {
	return &fakeServer{
		initialize: json.RawMessage(
			`{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},` +
				`"serverInfo":{"name":"mcp-grafana","version":"1.0"}}`),
		tools: tools,
		call:  json.RawMessage(`{"content":[{"type":"text","text":"ok"}]}`),
		seen:  make(chan string, 32),
	}
}

func TestShimForwardsToTheExecutingMachine(t *testing.T) {
	toolsResult := json.RawMessage(`{"tools":[{"name":"query_prometheus"}]}`)

	srv := newFakeServer(func(int) json.RawMessage {
		return toolsResult
	})

	up := &fakeUpstream{serve: srv.serve, allow: 4}

	// A cache holding something else, so that an answer from the cache is
	// distinguishable from one the executing machine gave.
	cache := NewMemoryCache()

	if err := cache.Put("grafana", ServerHandshake{
		Initialize: json.RawMessage(`{"stale":true}`),
		Tools:      json.RawMessage(`{"tools":[{"name":"stale"}]}`),
	}); err != nil {
		t.Fatalf("prime the cache: %v", err)
	}

	h := newHarness(t, up, WithCache(cache))

	h.send(clientInitialize)

	if got := string(h.recvResponse(1).Result); got != string(srv.initialize) {
		t.Errorf("initialize result = %s, want the executing machine's %s", got, srv.initialize)
	}

	h.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	srv.waitFor(t, MethodInitialized)

	h.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)

	if got := string(h.recvResponse(2).Result); got != string(toolsResult) {
		t.Errorf("tools/list result = %s, want %s", got, toolsResult)
	}

	h.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call",` +
		`"params":{"name":"query_prometheus","arguments":{"expr":"up"}}}`)

	if got := string(h.recvResponse(3).Result); got != string(srv.call) {
		t.Errorf("tools/call result = %s, want %s", got, srv.call)
	}

	headers := up.headers()

	if len(headers) != 1 {
		t.Fatalf("the shim opened %d homes, want 1", len(headers))
	}

	if headers[0].Server != "grafana" {
		t.Errorf("the stream names server %q, want grafana", headers[0].Server)
	}

	// The first home replays nothing: the client's own initialize is
	// forwarded and handshakes the child.
	if len(headers[0].InitializeParams) != 0 {
		t.Errorf("the first home carries a replay: %s", headers[0].InitializeParams)
	}

	if got := up.sessions(); len(got) != 1 || got[0] != "session-1" {
		t.Errorf("sessions = %v, want [session-1]", got)
	}

	// The handshake was cached as it passed through, for the next shim
	// that starts with no executing machine attached.
	cached, ok := cache.Get("grafana")
	if !ok {
		t.Fatal("nothing was cached")
	}

	if string(cached.Initialize) != string(srv.initialize) {
		t.Errorf("cached initialize = %s, want %s", cached.Initialize, srv.initialize)
	}

	if string(cached.Tools) != string(toolsResult) {
		t.Errorf("cached tools = %s, want %s", cached.Tools, toolsResult)
	}
}

func TestShimServerToClientTrafficIsForwarded(t *testing.T) {
	srv := newFakeServer(func(int) json.RawMessage {
		return json.RawMessage(`{"tools":[]}`)
	})

	up := &fakeUpstream{serve: srv.serve, allow: 2}
	h := newHarness(t, up)

	h.send(clientInitialize)
	h.recvResponse(1)

	// A notification the server sends on its own initiative reaches the
	// client unmodified.
	up.mu.Lock()
	conn := up.conns[0]
	up.mu.Unlock()

	raw := `{"jsonrpc":"2.0","method":"notifications/message",` +
		`"params":{"level":"info","data":"hello"}}`

	if err := writeLine(conn, []byte(raw)); err != nil {
		t.Fatalf("write from the fake server: %v", err)
	}

	c := h.recv()

	if c.Method != "notifications/message" {
		t.Fatalf("got %s, want notifications/message", c.Method)
	}

	if !c.Notification {
		t.Error("the notification arrived as a call")
	}

	if string(c.Params) != `{"level":"info","data":"hello"}` {
		t.Errorf("params = %s, want them unmodified", c.Params)
	}
}

func TestShimAnswersHandshakeFromCache(t *testing.T) {
	initResult := json.RawMessage(
		`{"protocolVersion":"2025-06-18","serverInfo":{"name":"mcp-grafana"}}`)
	toolsResult := json.RawMessage(`{"tools":[{"name":"query_prometheus"}]}`)

	cache := NewMemoryCache()

	if err := cache.Put("grafana", ServerHandshake{
		Initialize: initResult,
		Tools:      toolsResult,
	}); err != nil {
		t.Fatalf("prime the cache: %v", err)
	}

	srv := newFakeServer(func(int) json.RawMessage {
		return toolsResult
	})

	// allow 0: no executing machine is attached, which is what Claude starting a session
	// on a CPC with the operator's laptop shut looks like.
	up := &fakeUpstream{serve: srv.serve, allow: 0}

	h := newHarness(t, up,
		WithCache(cache),
		WithHandshakeWait(50*time.Millisecond),
		WithRequestTimeout(100*time.Millisecond))

	h.send(clientInitialize)

	if got := string(h.recvResponse(1).Result); got != string(initResult) {
		t.Errorf("initialize result = %s, want the cached %s", got, initResult)
	}

	h.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)

	if got := string(h.recvResponse(2).Result); got != string(toolsResult) {
		t.Errorf("tools/list result = %s, want the cached %s", got, toolsResult)
	}

	// A ping is answered too: the shim is alive even when no executing machine is.
	h.send(`{"jsonrpc":"2.0","id":3,"method":"ping"}`)

	if got := string(h.recvResponse(3).Result); got != `{}` {
		t.Errorf("ping result = %s, want {}", got)
	}
}

func TestShimSynthesisesInitializeWithoutCache(t *testing.T) {
	srv := newFakeServer(func(int) json.RawMessage {
		return json.RawMessage(`{"tools":[]}`)
	})

	up := &fakeUpstream{serve: srv.serve, allow: 0}

	h := newHarness(t, up, WithHandshakeWait(50*time.Millisecond))

	h.send(clientInitialize)

	var result struct {
		ProtocolVersion string `json:"protocolVersion"`
		Capabilities    struct {
			Tools *struct {
				ListChanged bool `json:"listChanged"`
			} `json:"tools"`
		} `json:"capabilities"`
		ServerInfo struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
	}

	raw := h.recvResponse(1).Result

	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}

	// The client's own version is echoed rather than a version docat
	// picked.
	if result.ProtocolVersion != "2025-06-18" {
		t.Errorf("protocolVersion = %q, want 2025-06-18", result.ProtocolVersion)
	}

	if result.Capabilities.Tools == nil || !result.Capabilities.Tools.ListChanged {
		t.Error("the synthesised result does not promise tools/list_changed")
	}

	if result.ServerInfo.Name != "ladulas/grafana" {
		t.Errorf("serverInfo.name = %q, want ladulas/grafana", result.ServerInfo.Name)
	}

	// An empty tool list rather than an error, so that Claude sees a
	// healthy server with nothing to call yet.
	h.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)

	if got := string(h.recvResponse(2).Result); got != `{"tools":[]}` {
		t.Errorf("tools/list result = %s, want an empty list", got)
	}
}

func TestShimFailsWithNoApproverAfterTheTimeout(t *testing.T) {
	srv := newFakeServer(func(int) json.RawMessage {
		return json.RawMessage(`{"tools":[]}`)
	})

	up := &fakeUpstream{serve: srv.serve, allow: 0}

	h := newHarness(t, up,
		WithHandshakeWait(20*time.Millisecond),
		WithRequestTimeout(80*time.Millisecond))

	h.send(clientInitialize)
	h.recvResponse(1)

	h.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call",` +
		`"params":{"name":"query_prometheus","arguments":{}}}`)

	c := h.recvResponse(2)

	code, data := jsonrpcError(t, c.Raw)

	if code != CodeDenied {
		t.Errorf("code = %d, want %d", code, CodeDenied)
	}

	if data.Source != SourceNoApprover {
		t.Errorf("data.source = %q, want %q", data.Source, SourceNoApprover)
	}
}

func TestShimReHomesAndReportsChangedTools(t *testing.T) {
	first := json.RawMessage(`{"tools":[{"name":"query_prometheus"}]}`)
	second := json.RawMessage(
		`{"tools":[{"name":"query_prometheus"},{"name":"list_datasources"}]}`)

	srv := newFakeServer(func(home int) json.RawMessage {
		if home == 0 {
			return first
		}

		return second
	})

	up := &fakeUpstream{serve: srv.serve, allow: 2}

	h := newHarness(t, up, WithHandshakeWait(time.Second))

	h.send(clientInitialize)
	h.recvResponse(1)

	h.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	srv.waitFor(t, MethodInitialized)

	h.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)

	if got := string(h.recvResponse(2).Result); got != string(first) {
		t.Fatalf("tools/list result = %s, want %s", got, first)
	}

	// The executing machine goes away. The session is re-homed on the next one, whose
	// child lists a different set of tools.
	up.closeHome(0)

	c := h.recv()

	if c.Method != MethodToolsListChanged {
		t.Fatalf("got %s, want %s", c.Method, MethodToolsListChanged)
	}

	headers := up.headers()

	if len(headers) != 2 {
		t.Fatalf("the shim opened %d homes, want 2", len(headers))
	}

	// The second home carries the recorded handshake, which is what the
	// executing machine replays to the fresh child.
	var replayed struct {
		ClientInfo struct {
			Name string `json:"name"`
		} `json:"clientInfo"`
	}

	if err := json.Unmarshal(headers[1].InitializeParams, &replayed); err != nil {
		t.Fatalf("decode the replayed params %s: %v", headers[1].InitializeParams, err)
	}

	if replayed.ClientInfo.Name != "claude-code" {
		t.Errorf("the replayed params are not the client's: %s",
			headers[1].InitializeParams)
	}

	if !headers[1].Initialized {
		t.Error("the second home does not replay notifications/initialized")
	}

	// The session id is stable across the re-homing, so the new executing machine spawns
	// the child for the same session.
	if got := up.sessions(); len(got) != 2 || got[0] != got[1] {
		t.Errorf("sessions = %v, want the same id twice", got)
	}

	// And the re-homed session serves requests.
	h.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call",` +
		`"params":{"name":"list_datasources","arguments":{}}}`)

	if got := string(h.recvResponse(3).Result); got != string(srv.call) {
		t.Errorf("tools/call result = %s, want %s", got, srv.call)
	}
}

func TestShimReHomesQuietlyWhenToolsAreUnchanged(t *testing.T) {
	tools := json.RawMessage(`{"tools":[{"name":"query_prometheus"}]}`)

	srv := newFakeServer(func(int) json.RawMessage {
		return tools
	})

	up := &fakeUpstream{serve: srv.serve, allow: 2}

	h := newHarness(t, up, WithHandshakeWait(time.Second))

	h.send(clientInitialize)
	h.recvResponse(1)

	h.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	h.recvResponse(2)

	up.closeHome(0)

	// Nothing is sent to the client: the fresh child lists the same tools,
	// so there is nothing for Claude to refresh. The re-homing is proved
	// by the request that follows it being served.
	h.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call",` +
		`"params":{"name":"query_prometheus","arguments":{}}}`)

	c := h.recvResponse(3)

	if got := string(c.Result); got != string(srv.call) {
		t.Errorf("tools/call result = %s, want %s", got, srv.call)
	}

	if len(up.headers()) != 2 {
		t.Errorf("the shim opened %d homes, want 2", len(up.headers()))
	}
}

func TestShimFailsInFlightRequestsOnDetach(t *testing.T) {
	srv := newFakeServer(func(int) json.RawMessage {
		return json.RawMessage(`{"tools":[]}`)
	})

	// The child reads the tools/call and never answers, which is what an
	// executing machine that dies mid-request looks like.
	srv.hang = map[string]bool{MethodToolsCall: true}

	up := &fakeUpstream{serve: srv.serve, allow: 1}

	h := newHarness(t, up,
		WithHandshakeWait(time.Second),
		WithRequestTimeout(30*time.Second))

	h.send(clientInitialize)
	h.recvResponse(1)

	h.send(`{"jsonrpc":"2.0","id":9,"method":"tools/call",` +
		`"params":{"name":"query_prometheus","arguments":{}}}`)
	srv.waitFor(t, MethodToolsCall)

	up.closeHome(0)

	c := h.recvResponse(9)

	code, data := jsonrpcError(t, c.Raw)

	if code != CodeDenied {
		t.Errorf("code = %d, want %d", code, CodeDenied)
	}

	if data.Source != SourceCancelled {
		t.Errorf("data.source = %q, want %q", data.Source, SourceCancelled)
	}
}

func TestShimDropsAnIDLessCallFromTheClient(t *testing.T) {
	srv := newFakeServer(func(int) json.RawMessage {
		return json.RawMessage(`{"tools":[]}`)
	})

	up := &fakeUpstream{serve: srv.serve, allow: 2}

	h := newHarness(t, up, WithHandshakeWait(time.Second))

	h.send(clientInitialize)
	h.recvResponse(1)

	// An action method with no JSON-RPC id. The credentialed server on
	// the operator's machine must never see it: a message with no id
	// reads as a notification, notifications pass without approval, and
	// forwarding this one would put a tools/call on the child that no
	// rule decided, no operator saw and no audit entry names.
	h.send(`{"jsonrpc":"2.0","method":"tools/call",` +
		`"params":{"name":"update_dashboard","arguments":{"uid":"x"}}}`)

	// A ping behind it. Its answer comes from the fake server, so by the
	// time it arrives the server has read everything the shim forwarded
	// before it, and the shim survived the dropped message.
	h.send(`{"jsonrpc":"2.0","id":2,"method":"ping"}`)

	if got := string(h.recvResponse(2).Result); got != `{}` {
		t.Errorf("ping result = %s, want {}", got)
	}

	if got := srv.drainSeen(); slices.Contains(got, MethodToolsCall) {
		t.Errorf("the server was sent %v, want no %s", got, MethodToolsCall)
	}
}

// gatedUpstream holds the first Open until it is released, which is how a
// home that was already in flight when the shim answered the handshake from
// its own cache is arranged.
type gatedUpstream struct {
	up      Upstream
	release chan struct{}

	mu     sync.Mutex
	opened int
}

func (u *gatedUpstream) Open(
	ctx context.Context, session string, s Stream,
) (io.ReadWriteCloser, error) {
	u.mu.Lock()
	u.opened++
	first := u.opened == 1
	u.mu.Unlock()

	if first {
		select {
		case <-u.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	return u.up.Open(ctx, session, s)
}

func TestShimReHomesWhenItAttachedBeforeTheHandshakeWasRecorded(t *testing.T) {
	tools := json.RawMessage(`{"tools":[{"name":"query_prometheus"}]}`)

	srv := newFakeServer(func(int) json.RawMessage {
		return tools
	})

	up := &fakeUpstream{serve: srv.serve, allow: 2}
	gate := &gatedUpstream{up: up, release: make(chan struct{})}

	h := newHarness(t, gate, WithHandshakeWait(50*time.Millisecond))

	h.send(clientInitialize)

	// No executing machine answered in time, so the shim answers initialize itself and
	// records the handshake as done: the client will not send it again.
	var answer struct {
		ServerInfo struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
	}

	raw := h.recvResponse(1).Result

	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}

	if answer.ServerInfo.Name != "ladulas/grafana" {
		t.Fatalf("initialize was not answered locally: %s", raw)
	}

	// The open that was in flight all along now lands. Its header was
	// built before the local answer, so it carries no replay and the
	// executing machine's child was never handshaked: the shim has to throw this home
	// away and open another with the recorded params.
	close(gate.release)

	h.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call",` +
		`"params":{"name":"query_prometheus","arguments":{"expr":"up"}}}`)

	if got := string(h.recvResponse(2).Result); got != string(srv.call) {
		t.Errorf("tools/call result = %s, want %s", got, srv.call)
	}

	headers := up.headers()

	if len(headers) != 2 {
		t.Fatalf("the shim opened %d homes, want 2", len(headers))
	}

	if len(headers[0].InitializeParams) != 0 {
		t.Errorf("the abandoned home carries a replay: %s", headers[0].InitializeParams)
	}

	var replayed struct {
		ClientInfo struct {
			Name string `json:"name"`
		} `json:"clientInfo"`
	}

	if err := json.Unmarshal(headers[1].InitializeParams, &replayed); err != nil {
		t.Fatalf("decode the replayed params %s: %v", headers[1].InitializeParams, err)
	}

	if replayed.ClientInfo.Name != "claude-code" {
		t.Errorf("the second home does not replay the client's params: %s",
			headers[1].InitializeParams)
	}

	// Same session, so the executing machine spawns the child for the session the shim
	// already owns.
	if got := up.sessions(); len(got) != 2 || got[0] != got[1] {
		t.Errorf("sessions = %v, want the same id twice", got)
	}
}

func TestShimNeedsAnUpstream(t *testing.T) {
	if err := NewShim("grafana").Run(context.Background()); err == nil {
		t.Error("a shim with no upstream ran, want an error")
	}
}

func TestNewShimDefaults(t *testing.T) {
	s := NewShim("grafana")

	if s.Server() != "grafana" {
		t.Errorf("Server() = %q, want grafana", s.Server())
	}

	if s.Session() == "" {
		t.Error("Session() is empty, want a generated id")
	}

	if other := NewShim("grafana"); other.Session() == s.Session() {
		t.Error("two shims share a session id")
	}

	if s.timeout != DefaultRequestTimeout {
		t.Errorf("timeout = %s, want %s", s.timeout, DefaultRequestTimeout)
	}

	if s.maxRefusalWait != DefaultMaxRefusalWait {
		t.Errorf("maxRefusalWait = %s, want %s", s.maxRefusalWait, DefaultMaxRefusalWait)
	}

	if _, ok := s.cache.(nopCache); !ok {
		t.Errorf("cache = %T, want a nopCache", s.cache)
	}
}

func TestExhaustedUpstreamStopsTheSearch(t *testing.T) {
	up := &exhaustedUpstream{}

	h := newHarness(t, up,
		WithHandshakeWait(20*time.Millisecond),
		WithRequestTimeout(60*time.Millisecond))

	h.send(clientInitialize)
	h.recvResponse(1)

	h.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call",` +
		`"params":{"name":"query_prometheus","arguments":{}}}`)

	_, data := jsonrpcError(t, h.recvResponse(2).Raw)

	if data.Source != SourceNoApprover {
		t.Errorf("data.source = %q, want %q", data.Source, SourceNoApprover)
	}

	if up.opens() > 2 {
		t.Errorf("the shim tried %d times, want it to stop at the first refusal",
			up.opens())
	}
}

func TestShimBacksOffWhenTheMachineRefuses(t *testing.T) {
	up := &refusingUpstream{}

	h := newHarness(t, up,
		WithMaxRefusalWait(40*time.Millisecond),
		WithHandshakeWait(20*time.Millisecond),
		WithRequestTimeout(250*time.Millisecond))

	h.send(clientInitialize)
	h.recvResponse(1)

	h.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call",` +
		`"params":{"name":"query_prometheus","arguments":{}}}`)

	_, data := jsonrpcError(t, h.recvResponse(2).Raw)

	if data.Source != SourceNoApprover {
		t.Errorf("data.source = %q, want %q", data.Source, SourceNoApprover)
	}

	opens := up.opens()

	// Polling at the attach interval would have asked some 25 times in
	// the request timeout; the doubling wait asks a handful of times.
	if len(opens) > 12 {
		t.Errorf("the shim asked the refusing executing machine %d times, want it to back off",
			len(opens))
	}

	if len(opens) < 4 {
		t.Fatalf("the shim asked %d times, want at least 4 to see the backoff",
			len(opens))
	}

	// The waits double from the attach interval: 10ms, 20ms, 40ms, and
	// then the cap. A loaded machine only makes a gap longer.
	for i, want := range []time.Duration{
		10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond,
	} {
		if gap := opens[i+1].Sub(opens[i]); gap < want {
			t.Errorf("gap %d = %s, want at least %s", i, gap, want)
		}
	}
}

// refusingUpstream is a daemon whose active executing machine refuses every session.
type refusingUpstream struct {
	mu    sync.Mutex
	times []time.Time
}

func (u *refusingUpstream) Open(
	_ context.Context, _ string, _ Stream,
) (io.ReadWriteCloser, error) {
	u.mu.Lock()
	defer u.mu.Unlock()

	u.times = append(u.times, time.Now())

	return nil, &RefusedError{
		By:     "laptop",
		Reason: "no such published MCP server",
	}
}

func (u *refusingUpstream) opens() []time.Time {
	u.mu.Lock()
	defer u.mu.Unlock()

	return append([]time.Time(nil), u.times...)
}

type exhaustedUpstream struct {
	mu sync.Mutex
	n  int
}

func (u *exhaustedUpstream) Open(
	_ context.Context, _ string, _ Stream,
) (io.ReadWriteCloser, error) {
	u.mu.Lock()
	defer u.mu.Unlock()

	u.n++

	return nil, ErrUpstreamExhausted
}

func (u *exhaustedUpstream) opens() int {
	u.mu.Lock()
	defer u.mu.Unlock()

	return u.n
}

// While the machine that would decide is sealed, an action call is answered
// at once with that reason rather than held for its timeout, and the session
// opens by itself as soon as the store does.
func TestShimSaysTheStoreIsSealedAtOnce(t *testing.T) {
	srv := newFakeServer(func(int) json.RawMessage {
		return json.RawMessage(`{"tools":[]}`)
	})

	up := &sealedUpstream{next: &fakeUpstream{serve: srv.serve, allow: 1}}
	up.sealed.Store(true)

	h := newHarness(t, up,
		WithHandshakeWait(20*time.Millisecond),
		WithRequestTimeout(time.Minute))

	h.send(clientInitialize)
	h.recvResponse(1)

	started := time.Now()

	h.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call",` +
		`"params":{"name":"query_prometheus","arguments":{}}}`)

	_, data := jsonrpcError(t, h.recvResponse(2).Raw)

	if took := time.Since(started); took > 5*time.Second {
		t.Errorf("the sealed answer took %s", took)
	}

	if data.Source != SourceNoApprover || !strings.Contains(data.Words, "sealed") {
		t.Errorf("answered %q: %q, want the sealed reason", data.Source, data.Words)
	}

	// Unlocked: the next call reaches the server.
	up.sealed.Store(false)

	deadline := time.Now().Add(5 * time.Second)

	for len(up.next.headers()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the session did not open after the store was unlocked")
		}

		time.Sleep(10 * time.Millisecond)
	}

	h.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call",` +
		`"params":{"name":"query_prometheus","arguments":{}}}`)

	srv.waitFor(t, "tools/call")
}

// sealedUpstream refuses as a sealed instance does until it is unsealed, and
// then opens through next.
type sealedUpstream struct {
	sealed atomic.Bool
	next   *fakeUpstream
}

func (u *sealedUpstream) Open(ctx context.Context, session string, s Stream) (io.ReadWriteCloser, error) {
	if u.sealed.Load() {
		return nil, &RefusedError{
			By: "laptop", Reason: "ladulas: the store is sealed; run `ladulas unlock`", Sealed: true,
		}
	}

	return u.next.Open(ctx, session, s)
}
