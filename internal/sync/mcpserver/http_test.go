package mcpserver_test

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/mcpserver"
)

const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{` +
	`"protocolVersion":"2025-06-18","capabilities":{},` +
	`"clientInfo":{"name":"claude-code","version":"2.0.0"}}}`

// post sends a JSON-RPC message the way an MCP client does, with extra
// headers on top.
func post(t *testing.T, url, body string, header map[string]string) (int, string) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	must(t, err)

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")

	for k, v := range header {
		if k == "Host" {
			req.Host = v

			continue
		}

		req.Header.Set(k, v)
	}

	return do(t, req)
}

func do(t *testing.T, req *http.Request) (int, string) {
	t.Helper()

	res, err := http.DefaultClient.Do(req)
	must(t, err)

	defer func() { _ = res.Body.Close() }()

	data, err := io.ReadAll(res.Body)
	must(t, err)

	return res.StatusCode, string(data)
}

// TestPlainClientConnects: a client that knows only the URL, as Claude
// Code does, initializes and lists the tools with no session, no
// certificate and no authorization, and finds no OAuth metadata to chase.
func TestPlainClientConnects(t *testing.T) {
	inst := daemontest.Start(t, "a", daemontest.WithLogLevel(logLevel()))
	url := inst.MCPURL()

	code, body := post(t, url, initialize, nil)
	if code != http.StatusOK || !strings.Contains(body, `"serverInfo"`) ||
		!strings.Contains(body, `"name":"psync"`) {
		t.Fatalf("initialize: %d %s", code, body)
	}

	code, body = post(t, url, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, nil)
	if code != http.StatusAccepted {
		t.Errorf("initialized: %d %s", code, body)
	}

	code, body = post(t, url, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, nil)
	if code != http.StatusOK || !strings.Contains(body, `"sync_status"`) {
		t.Errorf("tools/list: %d %s", code, body)
	}

	// Claude Code looks for OAuth metadata first; there is none.
	base := strings.TrimSuffix(url, mcpserver.Path)

	for _, p := range []string{
		"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp",
		"/.well-known/oauth-authorization-server",
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+p, nil)
		must(t, err)

		if code, _ := do(t, req); code != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", p, code)
		}
	}

	// The same through localhost.
	_, port, err := net.SplitHostPort(inst.Daemon.MCPAddr().String())
	must(t, err)

	code, body = post(t, "http://localhost:"+port+mcpserver.Path, initialize, nil)
	if code != http.StatusOK {
		t.Errorf("initialize through localhost: %d %s", code, body)
	}
}

// TestCrossOriginRefused: a browser page cannot call a tool, whether it
// sends an Origin, only Sec-Fetch-Site, or reaches the server through a
// rebound DNS name; and GET does nothing.
func TestCrossOriginRefused(t *testing.T) {
	inst := daemontest.Start(t, "a", daemontest.WithLogLevel(logLevel()))
	url := inst.MCPURL()
	addr := inst.Daemon.MCPAddr().String()

	callBody := `{"jsonrpc":"2.0","id":3,"method":"tools/call",` +
		`"params":{"name":"add_rule","arguments":{"kind":"ignore","tier":"global","pattern":"*"}}}`

	cases := map[string]map[string]string{
		"cross-site fetch":   {"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"},
		"origin only":        {"Origin": "https://evil.example"},
		"sec-fetch-site":     {"Sec-Fetch-Site": "cross-site"},
		"same-site page":     {"Origin": "http://localhost:1", "Sec-Fetch-Site": "same-site"},
		"dns rebinding":      {"Host": "evil.example:" + port(addr)},
		"rebinding, no port": {"Host": "evil.example"},
		"wrong port":         {"Host": "127.0.0.1:1"},
	}

	for name, header := range cases {
		t.Run(name, func(t *testing.T) {
			for _, body := range []string{initialize, callBody} {
				code, resp := post(t, url, body, header)
				if code != http.StatusForbidden {
					t.Errorf("%d %s", code, resp)
				}
			}
		})
	}

	// GET is refused: no session stream, no side effects.
	for _, header := range []map[string]string{nil, {"Origin": "https://evil.example"}} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url+"?name=add_rule", nil)
		must(t, err)

		req.Header.Set("Accept", "text/event-stream")

		for k, v := range header {
			req.Header.Set(k, v)
		}

		if code, body := do(t, req); code != http.StatusMethodNotAllowed {
			t.Errorf("GET: %d %s", code, body)
		}
	}

	rules, err := inst.Daemon.Rules().ListAll(t.Context(), "")
	must(t, err)

	if len(rules) != 0 {
		t.Errorf("a refused request changed the rules: %+v", rules)
	}

	// A same-origin request, as a non-browser client makes, still works.
	code, body := post(t, url, callBody, map[string]string{"Origin": "http://" + addr})
	if code != http.StatusOK || !bytes.Contains([]byte(body), []byte(`"pattern":"*"`)) {
		t.Errorf("same-origin call: %d %s", code, body)
	}
}

func port(addr string) string {
	_, p, _ := net.SplitHostPort(addr)

	return p
}

// TestLoopbackOnly: the MCP listener refuses to bind anything but
// loopback.
func TestLoopbackOnly(t *testing.T) {
	for _, addr := range []string{":0", "0.0.0.0:0", "[::]:0"} {
		_, err := mcpserver.Listen(t.Context(), addr)
		if !errors.Is(err, mcpserver.ErrNotLoopback) {
			t.Errorf("Listen(%q) = %v", addr, err)
		}
	}

	cfg := daemontest.NewConfig(t)
	cfg.MCPAddr = "0.0.0.0:0"

	_, _, err := daemontest.Open(t, "a", daemontest.WithConfig(cfg))
	if !errors.Is(err, mcpserver.ErrNotLoopback) {
		t.Errorf("daemon with MCP on every interface: %v", err)
	}
}
