package mcpserver_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/mcpserver"
)

// TestServedOnASocket: the tools are on the instance's MCP socket, which
// only its user can open, and nowhere on the network.
func TestServedOnASocket(t *testing.T) {
	inst := daemontest.Start(t, "a", daemontest.WithLogLevel(logLevel()))

	info, err := os.Stat(inst.Config.MCPSocket)
	must(t, err)

	if info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0o600 {
		t.Fatalf("%s: mode %v, want a 0600 socket", inst.Config.MCPSocket, info.Mode())
	}

	dir, err := os.Stat(filepath.Dir(inst.Config.MCPSocket))
	must(t, err)

	if dir.Mode().Perm() != 0o700 {
		t.Errorf("socket directory mode %v, want 0700", dir.Mode().Perm())
	}

	session := connect(t, inst.MCPTransport())

	tools, err := session.ListTools(t.Context(), nil)
	must(t, err)

	if !hasTool(tools, "sync_status") {
		t.Errorf("no sync_status among %d tools", len(tools.Tools))
	}
}

func hasTool(res *mcp.ListToolsResult, name string) bool {
	for _, tool := range res.Tools {
		if tool.Name == name {
			return true
		}
	}

	return false
}

// TestShim: the stdio shim carries a whole session, initialize to tool
// call, between an agent's standard input and output and the socket.
func TestShim(t *testing.T) {
	inst := daemontest.Start(t, "a", daemontest.WithLogLevel(logLevel()))

	agentOut, shimIn := io.Pipe()
	shimOut, agentIn := io.Pipe()

	ctx, cancel := context.WithCancel(t.Context())

	done := make(chan error, 1)

	go func() {
		done <- mcpserver.Shim(ctx, inst.Config.MCPSocket, agentOut, agentIn)
	}()

	session := connect(t, &mcp.IOTransport{Reader: shimOut, Writer: shimIn})

	tools, err := session.ListTools(t.Context(), nil)
	must(t, err)

	if !hasTool(tools, "status") {
		t.Errorf("no status tool through the shim")
	}

	_, err = session.CallTool(t.Context(), &mcp.CallToolParams{Name: "status"})
	must(t, err)

	_ = session.Close()
	cancel()

	if err := <-done; err != nil {
		t.Errorf("shim: %v", err)
	}
}
