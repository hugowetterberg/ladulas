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
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/activity"
	"github.com/hugowetterberg/ladulas/internal/sync/config"
	"github.com/hugowetterberg/ladulas/internal/sync/daemon"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/gitsync"
	"github.com/hugowetterberg/ladulas/internal/sync/localapi"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/internal/sync/rulesync"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
	"github.com/hugowetterberg/ladulas/internal/sync/status"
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

// NewConfig returns a configuration with fresh temporary directories, and
// the peer listener on a free loopback port. The socket lives under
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
		PeerAddr:   "127.0.0.1:0",
		MCPAddr:    "127.0.0.1:0",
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

	if cfg.PeerAddr == "" {
		cfg.PeerAddr = fresh.PeerAddr
	}

	if cfg.MCPAddr == "" {
		cfg.MCPAddr = fresh.MCPAddr
	}

	peerOpts := s.peering
	if peerOpts.Name == "" {
		peerOpts.Name = name
	}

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

	d, err := daemon.Open(tb.Context(), daemon.Options{
		Config:         cfg,
		Logger:         logger,
		Migrations:     s.migrations,
		Peering:        peerOpts,
		Activity:       s.activity,
		Sync:           syncOpts,
		RuleSync:       ruleOpts,
		LargeFileLimit: s.largeFile,
		Git:            gitOpts,
		Status:         s.status,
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

// PeerAddr is the address the instance's peer listener is bound to.
func (inst *Instance) PeerAddr() string {
	return inst.Daemon.Peers().Addr().String()
}

// MCPURL is the URL of the instance's MCP endpoint.
func (inst *Instance) MCPURL() string {
	return "http://" + inst.Daemon.MCPAddr().String() + "/mcp"
}

// ID is the instance's peer identity.
func (inst *Instance) ID() string {
	return inst.Daemon.Peers().ID()
}

// Pair pairs a and b the way a user would: a probes b's address and pins
// the fingerprint found there, then b accepts a's pending request. It
// fails the test unless both end up paired.
func Pair(tb testing.TB, a, b *Instance) {
	tb.Helper()

	ctx := tb.Context()

	probe, err := a.Client.Peers.ProbePeer(ctx, &localv1.ProbePeerRequest{
		Addresses: []string{b.PeerAddr()},
	})
	if err != nil {
		tb.Fatalf("%s probes %s: %v", a.Name, b.Name, err)
	}

	if probe.GetId() != b.ID() {
		tb.Fatalf("%s found %s at %s, want %s", a.Name, probe.GetId(), b.PeerAddr(), b.ID())
	}

	_, err = a.Client.Peers.AddPeer(ctx, &localv1.AddPeerRequest{
		Addresses: []string{b.PeerAddr()},
		Id:        probe.GetId(),
	})
	if err != nil {
		tb.Fatalf("%s adds %s: %v", a.Name, b.Name, err)
	}

	res, err := b.Client.Peers.AcceptPeer(ctx, &localv1.AcceptPeerRequest{Id: a.ID()})
	if err != nil {
		tb.Fatalf("%s accepts %s: %v", b.Name, a.Name, err)
	}

	if res.GetPeer().GetState() != localv1.PeerState_PEER_STATE_PAIRED {
		tb.Fatalf("%s sees %s as %v after accepting: %s", b.Name, a.Name,
			res.GetPeer().GetState(), res.GetPeer().GetLastError())
	}
}
