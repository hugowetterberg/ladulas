// Package mcpserver is psync's MCP server: the tools an agent uses to
// have its changes picked up and confirm that every peer has them, to wake
// projects, to sync a demoted directory right away, and to handle
// conflicts, rules, the trash and large-file approvals.
//
// It is served on loopback only, over plain HTTP, at /mcp. Every request
// passes three checks before it reaches the MCP handler: the Host header
// must name the loopback address the server is bound to (DNS rebinding),
// http.CrossOriginProtection refuses cross-origin browser requests, and
// the SDK's own localhost protection stays on. The server is stateless,
// so GET is refused outright and has no side effects.
//
// There are no peer or admin tools: approving peers and granting admin
// need a person, and remote admin is reachable only through the local
// API.
package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/activity"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	"github.com/hugowetterberg/ladulas/internal/sync/gitsync"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/internal/sync/rules"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
	"github.com/hugowetterberg/ladulas/internal/sync/status"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Path is where the MCP endpoint is served.
const Path = "/mcp"

// Actor is how changes made over MCP are recorded in the rule history.
const Actor rules.Actor = "mcp"

const (
	// DefaultMaxWait caps how long a tool waits for peers to catch up.
	DefaultMaxWait = 10 * time.Minute
	// DefaultMaxDiffBytes is how much of each version of a conflicting
	// file show_conflict reads to build a diff.
	DefaultMaxDiffBytes = 1 << 20
	// maxRequestBytes bounds a request body; tool arguments are small.
	maxRequestBytes = 1 << 20
)

// ErrNotLoopback is returned by Listen for an address that is not on
// loopback.
var ErrNotLoopback = errors.New("the MCP server listens on loopback only")

// Options configures a Server. Everything but Git, Logger and the limits
// is required.
type Options struct {
	Logger   *slog.Logger
	Index    *index.Index
	Activity *activity.Manager
	Scanner  *scanner.Scanner
	Sync     *filesync.Engine
	Rules    *rules.Store
	Peers    *peering.Service
	Status   *status.Collector
	// Git is nil when git-aware sync is off.
	Git *gitsync.Engine
	// Version is reported to clients.
	Version string
	// Instructions replaces the default server instructions, for tests.
	Instructions string

	// MaxWait caps wait_seconds; 0 means DefaultMaxWait.
	MaxWait time.Duration
	// MaxDiffBytes caps how much of a file is diffed; 0 means
	// DefaultMaxDiffBytes.
	MaxDiffBytes int64
}

// Server is the MCP server. It holds no state of its own beyond the
// subsystems it calls, so one can be shared by every request.
type Server struct {
	opts   Options
	logger *slog.Logger
	mcp    *mcp.Server
}

const instructions = "psync keeps the projects in its parent folders in sync between machines.\n\n" +
	"When you have finished changing files in a project, call sync_status with your working " +
	"directory as path. It scans the project for your changes and reports, for every peer, whether " +
	"that peer has them in place; pass wait_seconds to wait until every online peer has caught up. " +
	"Offline peers are reported as unknown.\n\n" +
	"If you changed files inside a demoted directory (one psync polls rather than watches, such as " +
	"vendor or a directory of generated data), call sync_directory for it. Use activate_project " +
	"before working in a project psync has let rest.\n\n" +
	"Conflicts, ignore and demotion rules, the trash and large-file approvals can be listed and " +
	"changed here. Rule changes and approvals are recorded in a history the user can undo."

// New creates a server and registers its tools.
func New(opts Options) *Server {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}

	if opts.MaxWait <= 0 {
		opts.MaxWait = DefaultMaxWait
	}

	if opts.MaxDiffBytes <= 0 {
		opts.MaxDiffBytes = DefaultMaxDiffBytes
	}

	if opts.Instructions == "" {
		opts.Instructions = instructions
	}

	s := Server{opts: opts, logger: opts.Logger}

	s.mcp = mcp.NewServer(&mcp.Implementation{
		Name:    "psync",
		Title:   "psync project sync",
		Version: opts.Version,
	}, &mcp.ServerOptions{
		Instructions: opts.Instructions,
		Logger:       opts.Logger,
	})

	s.addSyncTools()
	s.addConflictTools()
	s.addRuleTools()
	s.addTrashTools()
	s.addStatusTools()

	return &s
}

// MCP is the underlying SDK server, for tests that connect in memory.
func (s *Server) MCP() *mcp.Server {
	return s.mcp
}

// Handler serves the MCP endpoint for a listener bound to addr, which
// must be a loopback address with a port. The Host header of every
// request must name that port on a loopback name or address.
func (s *Server) Handler(addr net.Addr) (http.Handler, error) {
	tcp, ok := addr.(*net.TCPAddr)
	if !ok || !tcp.IP.IsLoopback() {
		return nil, fmt.Errorf("%w: %v", ErrNotLoopback, addr)
	}

	port := strconv.Itoa(tcp.Port)

	mcpHandler := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return s.mcp },
		&mcp.StreamableHTTPOptions{
			// Stateless: no sessions, so GET (the standalone event
			// stream) and DELETE (ending a session) are refused, and
			// every request stands alone.
			Stateless:                    true,
			Logger:                       s.logger,
			MaxRequestBodyBytes:          maxRequestBytes,
			PropagateRequestCancellation: true,
			// DisableLocalhostProtection stays false: the SDK's DNS
			// rebinding check runs as well as ours.
		})

	mux := http.NewServeMux()
	mux.Handle(Path, mcpHandler)

	// CrossOriginProtection refuses non-safe requests that a browser
	// marks as cross-site (Sec-Fetch-Site) or whose Origin does not
	// match Host. Safe methods pass it, which is why nothing served here
	// acts on a GET.
	protected := http.NewCrossOriginProtection().Handler(mux)

	return checkHost(port, protected), nil
}

// checkHost refuses requests whose Host header is not a loopback name with
// the listener's port: a page on a DNS name that was rebound to 127.0.0.1
// sends its own name as Host.
func checkHost(port string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowedHost(r.Host, port) {
			http.Error(w, "Forbidden: unexpected Host header", http.StatusForbidden)

			return
		}

		next.ServeHTTP(w, r)
	})
}

func allowedHost(hostport, port string) bool {
	host, p, err := net.SplitHostPort(hostport)
	if err != nil || p != port {
		return false
	}

	if strings.EqualFold(host, "localhost") {
		return true
	}

	ip := net.ParseIP(host)

	return ip != nil && ip.IsLoopback()
}

// Listen binds addr, which must be a loopback address: the MCP server is
// never reachable from the network.
func Listen(ctx context.Context, addr string) (net.Listener, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("MCP address %q: %w", addr, err)
	}

	ip := net.ParseIP(host)
	if !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback()) {
		return nil, fmt.Errorf("%w: %q", ErrNotLoopback, addr)
	}

	var lc net.ListenConfig

	l, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen on %q: %w", addr, err)
	}

	return l, nil
}
