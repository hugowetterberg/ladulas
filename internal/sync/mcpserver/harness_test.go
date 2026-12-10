package mcpserver_test

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/config"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	folderID = "shared"
	project  = "proj"
	// largeLimit stands in for the 100 MB limit.
	largeLimit = 1024
)

// peer is a daemon with one parent folder holding one project, shared
// with the other peers of a test by its folder ID, and an MCP client
// connected to it.
type peer struct {
	*daemontest.Instance

	t       *testing.T
	name    string
	root    string
	folder  index.Folder
	session *mcp.ClientSession
	// opts are added to the daemon's options.
	opts []daemontest.Option
	// noWait: start does not wait for the first scan of the folder.
	noWait bool
}

func startPeer(t *testing.T, name string) *peer {
	t.Helper()

	return startPeerWith(t, name, false)
}

// startPeerWith starts a peer with extra daemon options. Unless noWait is
// set, it waits for the first scan of the folder.
func startPeerWith(t *testing.T, name string, noWait bool, opts ...daemontest.Option) *peer {
	t.Helper()

	p := peer{
		t: t, name: name, root: filepath.Join(t.TempDir(), "tree-"+name),
		opts: opts, noWait: noWait,
	}

	must(t, os.MkdirAll(filepath.Join(p.root, project), 0o755))

	p.start(daemontest.NewConfig(t))

	return &p
}

func logLevel() slog.Level {
	if os.Getenv("PSYNC_TEST_DEBUG") != "" {
		return slog.LevelDebug
	}

	return slog.LevelWarn
}

func (p *peer) start(cfg config.Config) {
	p.t.Helper()

	p.Instance = daemontest.Start(p.t, p.name, append([]daemontest.Option{
		daemontest.WithConfig(cfg),
		daemontest.WithLargeFileLimit(largeLimit),
		daemontest.WithLogLevel(logLevel()),
	}, p.opts...)...)

	// The other peers know this one by its address.
	p.Config.PeerAddr = p.PeerAddr()

	must(p.t, scanner.PrepareFolder(p.root))

	ctx := p.t.Context()

	folders, err := p.Daemon.Index().Folders(ctx)
	must(p.t, err)

	if len(folders) == 1 {
		p.folder = folders[0]
	} else {
		p.folder, err = p.Daemon.Index().AddFolder(ctx, folderID, p.root)
		must(p.t, err)
	}

	must(p.t, p.Daemon.Activity().SyncFolders(ctx))

	// The folder takes part in sync only after the engine's first complete
	// scan of it (docs/first-sync.md). Wake the engine so it runs that scan
	// now, and wait for it, so the scan cannot land in the middle of a test
	// and pick up changes the test means a tool to find.
	p.Daemon.Sync().Wake()

	if !p.noWait {
		eventually(p.t, p.name+"'s folder is ready", func() bool {
			ready, err := p.Daemon.Sync().FolderReady(ctx, folderID)
			must(p.t, err)

			return ready
		})
	}

	p.session = connect(p.t, p.MCPURL())
}

func (p *peer) stop() {
	p.t.Helper()

	_ = p.session.Close()
	must(p.t, p.Stop())
}

func (p *peer) resume() {
	p.t.Helper()

	p.start(p.Config)
}

// connect opens an MCP session the way Claude Code does: with the URL and
// nothing else.
func connect(t *testing.T, url string) *mcp.ClientSession {
	t.Helper()

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)

	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: url}, nil)
	if err != nil {
		t.Fatalf("connect to %s: %v", url, err)
	}

	t.Cleanup(func() { _ = session.Close() })

	return session
}

// path is the absolute path of a slash-separated path in the project.
func (p *peer) path(rel string) string {
	return filepath.Join(p.root, project, filepath.FromSlash(rel))
}

func (p *peer) write(rel, content string) {
	p.t.Helper()

	must(p.t, os.MkdirAll(filepath.Dir(p.path(rel)), 0o755))
	must(p.t, os.WriteFile(p.path(rel), []byte(content), 0o644))
}

func (p *peer) read(rel string) (string, bool) {
	data, err := os.ReadFile(p.path(rel))
	if err != nil {
		return "", false
	}

	return string(data), true
}

// call calls a tool and decodes its structured result into out. It fails
// the test if the tool reports an error.
func call[T any](p *peer, tool string, args map[string]any) T {
	p.t.Helper()

	out, err := tryCall[T](p, tool, args)
	if err != "" {
		p.t.Fatalf("%s: %s(%v): %s", p.name, tool, args, err)
	}

	return out
}

// tryCall calls a tool, returning the error text a failing tool reports.
func tryCall[T any](p *peer, tool string, args map[string]any) (T, string) {
	p.t.Helper()

	var out T

	res, err := p.session.CallTool(p.t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		p.t.Fatalf("%s: %s: %v", p.name, tool, err)
	}

	if res.IsError {
		var msg []string

		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				msg = append(msg, tc.Text)
			}
		}

		return out, strings.Join(msg, "; ")
	}

	data, err := json.Marshal(res.StructuredContent)
	must(p.t, err)
	must(p.t, json.Unmarshal(data, &out))

	return out, ""
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(20 * time.Second)

	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}

		time.Sleep(50 * time.Millisecond)
	}
}

func hasContent(p *peer, rel, want string) func() bool {
	return func() bool {
		got, ok := p.read(rel)

		return ok && got == want
	}
}

func must(tb testing.TB, err error) {
	tb.Helper()

	if err != nil {
		tb.Fatal(err)
	}
}

func pair(t *testing.T) (*peer, *peer) {
	t.Helper()

	a := startPeer(t, "a")
	b := startPeer(t, "b")

	daemontest.Pair(t, a.Instance, b.Instance)
	connected(t, a, b)

	return a, b
}

// connected waits until the peers have their sync streams open: until
// then each reports the other as unknown.
func connected(t *testing.T, a, b *peer) {
	t.Helper()

	eventually(t, "the peers connect", func() bool {
		return a.Daemon.Sync().Connected(b.ID()) && b.Daemon.Sync().Connected(a.ID())
	})
}
