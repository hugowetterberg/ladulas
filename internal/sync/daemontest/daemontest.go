// Package daemontest runs psync daemons inside a test, each with its own
// temporary state directory, config directory and socket, so that tests can
// put several peers on one machine.
package daemontest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/activity"
	"github.com/hugowetterberg/ladulas/internal/sync/config"
	"github.com/hugowetterberg/ladulas/internal/sync/daemon"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	"github.com/hugowetterberg/ladulas/internal/sync/githold"
	"github.com/hugowetterberg/ladulas/internal/sync/gitsync"
	"github.com/hugowetterberg/ladulas/internal/sync/localapi"
	"github.com/hugowetterberg/ladulas/internal/sync/mcpserver"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/internal/sync/rulesync"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
	"github.com/hugowetterberg/ladulas/internal/sync/status"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Instance is a daemon running in the test process.
type Instance struct {
	Name   string
	Config config.Config
	Daemon *daemon.Daemon
	// Client talks to the instance's local API over its socket, the way
	// the CLI and the desktop app do.
	Client localapi.Clients

	cancel context.CancelFunc
	done   chan error
}

// Option changes how Start sets an instance up.
type Option func(*setup)

type setup struct {
	cfg        config.Config
	migrations fs.FS
	level      slog.Level
	logger     *slog.Logger
	peering    peering.Options
	activity   activity.Options
	scanner    []scanner.Option
	sync       filesync.Options
	ruleSync   rulesync.Options
	largeFile  int64
	git        gitsync.Options
	status     status.Options
	holds      githold.Decider
	protect    rulesync.ProtectDecider
}

// WithConfig sets locations explicitly. Fields left empty get fresh
// temporary directories. Passing another instance's StateDir is how a test
// restarts a daemon on existing state.
func WithConfig(cfg config.Config) Option {
	return func(s *setup) { s.cfg = cfg }
}

// WithMigrations replaces the embedded schema migrations.
func WithMigrations(fsys fs.FS) Option {
	return func(s *setup) { s.migrations = fsys }
}

// WithPeering tunes the peer service (see daemon.Options.Peering). The
// instance's name is used as the peer name unless opts sets one.
func WithPeering(opts peering.Options) Option {
	return func(s *setup) { s.peering = opts }
}

// WithActivity tunes the activity manager (see daemon.Options.Activity),
// such as a fake clock and short intervals.
func WithActivity(opts activity.Options) Option {
	return func(s *setup) { s.activity = opts }
}

// WithScanner passes scanner options, such as scanner.WithByteRate(0).
func WithScanner(opts ...scanner.Option) Option {
	return func(s *setup) { s.scanner = append(s.scanner, opts...) }
}

// WithSync tunes file sync (see daemon.Options.Sync). Intervals left at
// zero get short test values, so that peers find each other and notice
// changes quickly.
func WithSync(opts filesync.Options) Option {
	return func(s *setup) { s.sync = opts }
}

// WithHolds answers the instance's git holds (decision BJ) with d, as
// ladulasd's engine would. Without it, holds are recorded and never asked
// about.
func WithHolds(d githold.Decider) Option {
	return func(s *setup) { s.holds = d }
}

// WithProtect answers agent machines' requests to make a rule a person's
// (decision BM) with d, as ladulasd's engine would. Without it they are
// refused.
func WithProtect(d rulesync.ProtectDecider) Option {
	return func(s *setup) { s.protect = d }
}

// WithRuleSync tunes rule replication (see daemon.Options.RuleSync).
// Intervals left at zero get short test values.
func WithRuleSync(opts rulesync.Options) Option {
	return func(s *setup) { s.ruleSync = opts }
}

// WithLargeFileLimit sets the size above which a file needs an approval,
// so that tests need not write 100 MB files.
func WithLargeFileLimit(n int64) Option {
	return func(s *setup) { s.largeFile = n }
}

// WithGit tunes git-aware sync (see daemon.Options.Git). Intervals left
// at zero get short test values.
func WithGit(opts gitsync.Options) Option {
	return func(s *setup) { s.git = opts }
}

// WithStatus tunes what status reports (see daemon.Options.Status), such as
// how old a lock file has to be to count as stale.
func WithStatus(opts status.Options) Option {
	return func(s *setup) { s.status = opts }
}

// WithLogLevel sets the level of the test log output. Defaults to debug.
func WithLogLevel(l slog.Level) Option {
	return func(s *setup) { s.level = l }
}

// WithLogger sends the daemon's log to l rather than through the test,
// for tests that look at what is logged.
func WithLogger(l *slog.Logger) Option {
	return func(s *setup) { s.logger = l }
}

// NewConfig returns a configuration with fresh temporary directories. The socket lives under
// os.TempDir rather than t.TempDir, because unix socket paths are limited
// to 107 bytes and test names make t.TempDir long.
func NewConfig(tb testing.TB) config.Config {
	tb.Helper()

	base := tb.TempDir()

	sockDir, err := os.MkdirTemp("", "psync-sock-") //nolint:usetesting // A unix socket path must fit in 107 bytes.
	if err != nil {
		tb.Fatalf("create socket directory: %v", err)
	}

	tb.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	return config.Config{
		StateDir:   filepath.Join(base, "state"),
		ConfigDir:  filepath.Join(base, "config"),
		SocketPath: filepath.Join(sockDir, config.SocketName),
		// Start passes a loopback listener instead; a test that opens a
		// daemon itself gets this, never the user's runtime directory.
		PeerSocket: filepath.Join(sockDir, "peer.sock"),
		// Never the user's own: a test must not lock or read the psync
		// state of the machine it runs on.
		PsyncStateDir: filepath.Join(base, "psync-state"),
		MCPSocket:     filepath.Join(sockDir, "mcp.sock"),
	}
}

// Logger returns a logger that writes through t, tagged with the instance
// name so that output from several daemons can be told apart.
func Logger(tb testing.TB, name string, level slog.Level) *slog.Logger {
	tb.Helper()

	return slog.New(slog.NewTextHandler(tb.Output(), &slog.HandlerOptions{
		Level: level,
	})).With("instance", name)
}

// Open opens a daemon without starting it, for tests that expect Open to
// fail. A daemon it does open is closed when the test ends.
func Open(tb testing.TB, name string, opts ...Option) (*daemon.Daemon, config.Config, error) {
	tb.Helper()

	s := setup{level: slog.LevelDebug}
	for _, o := range opts {
		o(&s)
	}

	fresh := NewConfig(tb)

	cfg := s.cfg
	if cfg.StateDir == "" {
		cfg.StateDir = fresh.StateDir
	}

	if cfg.ConfigDir == "" {
		cfg.ConfigDir = fresh.ConfigDir
	}

	if cfg.SocketPath == "" {
		cfg.SocketPath = fresh.SocketPath
	}

	if cfg.MCPSocket == "" {
		cfg.MCPSocket = fresh.MCPSocket
	}

	if cfg.PsyncStateDir == "" {
		cfg.PsyncStateDir = fresh.PsyncStateDir
	}

	if cfg.PeerSocket == "" {
		cfg.PeerSocket = fresh.PeerSocket
	}

	peerOpts := s.peering

	cfg, err := cfg.Resolve()
	if err != nil {
		tb.Fatalf("resolve config: %v", err)
	}

	syncOpts := s.sync
	if syncOpts.DialInterval == 0 {
		syncOpts.DialInterval = 200 * time.Millisecond
	}

	if syncOpts.PollInterval == 0 {
		syncOpts.PollInterval = 100 * time.Millisecond
	}

	ruleOpts := s.ruleSync
	if ruleOpts.DialInterval == 0 {
		ruleOpts.DialInterval = 200 * time.Millisecond
	}

	gitOpts := s.git
	if gitOpts.DialInterval == 0 {
		gitOpts.DialInterval = 200 * time.Millisecond
	}

	if gitOpts.PollInterval == 0 {
		gitOpts.PollInterval = 100 * time.Millisecond
	}

	if gitOpts.RetryInterval == 0 {
		gitOpts.RetryInterval = 200 * time.Millisecond
	}

	logger := s.logger
	if logger == nil {
		logger = Logger(tb, name, s.level)
	}

	// The peer socket is a loopback port the mesh carries calls to, in
	// place of the unix socket ladulasd would.
	var lc net.ListenConfig

	peerListener, err := lc.Listen(tb.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatalf("listen for peers: %v", err)
	}

	id := idFor(cfg.StateDir)
	mesh.register(id, name, peerListener.Addr().String())

	// Migrating is a deliberate step, never the daemon's at start-up; a
	// test takes it as the operator would.
	_, err = daemon.Migrate(tb.Context(), daemon.Options{
		Config: cfg, Logger: logger, Migrations: s.migrations,
	})
	if err != nil {
		_ = peerListener.Close()

		return nil, cfg, fmt.Errorf("migrate: %w", err)
	}

	d, err := daemon.Open(tb.Context(), daemon.Options{
		Config:         cfg,
		Logger:         logger,
		Route:          route{self: id},
		Self:           peering.Machine{ID: id, Name: name},
		PeerListener:   peerListener,
		Migrations:     s.migrations,
		Peering:        peerOpts,
		Activity:       s.activity,
		Sync:           syncOpts,
		RuleSync:       ruleOpts,
		LargeFileLimit: s.largeFile,
		Git:            gitOpts,
		Status:         s.status,
		Holds:          s.holds,
		Protect:        s.protect,
		// Tests are not throttled; WithScanner options apply on top.
		ScannerOptions: append([]scanner.Option{
			scanner.WithByteRate(0), scanner.WithFileRate(0), scanner.WithIdleIO(false),
		}, s.scanner...),
	})
	if err != nil {
		return nil, cfg, fmt.Errorf("open daemon: %w", err)
	}

	tb.Cleanup(func() { _ = d.Close() })

	return d, cfg, nil
}

// Start opens a daemon and serves it until the test ends. It fails the
// test if the daemon cannot start.
func Start(tb testing.TB, name string, opts ...Option) *Instance {
	tb.Helper()

	d, cfg, err := Open(tb, name, opts...)
	if err != nil {
		tb.Fatalf("start daemon %q: %v", name, err)
	}

	// Not tb.Context: that is cancelled before cleanups run, and Stop
	// should be what ends the daemon.
	ctx, cancel := context.WithCancel(context.Background())

	inst := Instance{
		Name:   name,
		Config: cfg,
		Daemon: d,
		Client: localapi.NewClients(cfg.SocketPath),
		cancel: cancel,
		done:   make(chan error, 1),
	}

	go func() {
		inst.done <- d.Serve(ctx)
	}()

	tb.Cleanup(func() {
		err := inst.Stop()
		if err != nil {
			tb.Errorf("stop daemon %q: %v", name, err)
		}
	})

	return &inst
}

// Stop shuts the daemon down and waits for it. Calling it again returns
// nil.
func (inst *Instance) Stop() error {
	if inst.done == nil {
		return nil
	}

	inst.cancel()

	err := <-inst.done
	inst.done = nil

	if errors.Is(err, context.Canceled) {
		return nil
	}

	return err
}

// PeerAddr is where the instance's peer calls arrive, for a test that calls
// a peer service directly.
func (inst *Instance) PeerAddr() string {
	return inst.Daemon.Peers().Addr().String()
}

// MCPTransport reaches the instance's MCP endpoint over its socket, as
// `ladulas sync mcp` does.
func (inst *Instance) MCPTransport() *mcp.StreamableClientTransport {
	return mcpserver.ClientTransport(inst.Config.MCPSocket)
}

// ID is the instance's peer identity.
func (inst *Instance) ID() string {
	return inst.Daemon.Peers().ID()
}
