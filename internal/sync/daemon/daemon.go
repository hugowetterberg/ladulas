// Package daemon runs the sync daemon, ladulas-sync: it owns the state directory, the
// database and the listeners.
//
// A daemon has no global state, so several can run in one process, each with
// its own directories and socket; internal/daemontest builds on that.
package daemon

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/hugowetterberg/ladulas/internal/sync/activity"
	"github.com/hugowetterberg/ladulas/internal/sync/chat"
	"github.com/hugowetterberg/ladulas/internal/sync/config"
	"github.com/hugowetterberg/ladulas/internal/sync/db"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	"github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1/localv1connect"
	"github.com/hugowetterberg/ladulas/internal/sync/githold"
	"github.com/hugowetterberg/ladulas/internal/sync/gitsync"
	"github.com/hugowetterberg/ladulas/internal/sync/history"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/localapi"
	"github.com/hugowetterberg/ladulas/internal/sync/mcpserver"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/internal/sync/psyncimport"
	"github.com/hugowetterberg/ladulas/internal/sync/remoteadmin"
	"github.com/hugowetterberg/ladulas/internal/sync/rules"
	"github.com/hugowetterberg/ladulas/internal/sync/rulesync"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
	"github.com/hugowetterberg/ladulas/internal/sync/sharing"
	"github.com/hugowetterberg/ladulas/internal/sync/status"
	"github.com/hugowetterberg/ladulas/internal/sync/version"
	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1/peerv1connect"
	"golang.org/x/sys/unix"
)

// ErrAlreadyRunning is returned by Open when another daemon holds the state
// directory or serves the socket.
var ErrAlreadyRunning = errors.New("another sync daemon is running")

// ErrPsyncRunning is returned when psync's own daemon holds its lock: two
// syncers on one parent folder is the way to lose data, so ladulas-sync does
// not start beside it.
var ErrPsyncRunning = errors.New(
	"psync is still running: stop and disable psync.service (systemctl --user disable --now psync) " +
		"before ladulas-sync starts")

// Options controls Open.
type Options struct {
	// Config must be resolved (see config.Config.Resolve).
	Config config.Config
	Logger *slog.Logger
	// Migrations replaces the embedded schema migrations, for tests.
	Migrations fs.FS
	// Holds asks the approval engine about held updates to git
	// configuration from agent machines (decision BJ): ladulasd's route in
	// the daemon. Nil leaves them held.
	Holds githold.Decider
	// Protect asks the approval engine whether to make a rule a person's
	// when an agent machine asks (decision BM): ladulasd's route in the
	// daemon. Nil refuses such requests.
	Protect rulesync.ProtectDecider
	// Import, for Migrate, brings psync's configuration in once the schema
	// is current (see psyncimport). Nil imports nothing.
	Import *psyncimport.Options
	// ScannerOptions configure the scanner, such as its rate limits.
	ScannerOptions []scanner.Option
	// Peering tunes the peer service: protocol range and intervals. DB,
	// Logger, Route, Self and Listener are filled in by Open.
	Peering peering.Options
	// Route is how sync reaches its peers: ladulasd's (decision BI), or a
	// test's. Required.
	Route peering.Route
	// Self is this machine as the route described it. Required: rule
	// changes are versioned under its ID.
	Self peering.Machine
	// PeerListener is where ladulasd hands in peers' calls: the sync
	// process's channel (decision BO), or a test's. Required.
	PeerListener net.Listener
	// Activity tunes the activity states and the watcher: the state
	// timeouts, scan intervals and watch budget. Logger is filled in by
	// Open.
	Activity activity.Options
	// Sync tunes file sync: intervals, the size from which files are
	// chunked, the durability primitive and test failpoints. DB, Index,
	// Rules, Peers, Scanner and Logger are filled in by Open.
	Sync filesync.Options
	// RuleSync tunes rule replication. DB, Rules, Peers and Logger are
	// filled in by Open.
	RuleSync rulesync.Options
	// LargeFileLimit is the size above which a file needs an approval to
	// be synced; 0 means rules.DefaultLargeFileLimit.
	LargeFileLimit int64
	// Git tunes git-aware sync: the git binary and intervals. DB, Index,
	// Peers and Logger are filled in by Open.
	Git gitsync.Options
	// Status tunes what status reports, such as how old a lock file
	// has to be to count as stale.
	Status status.Options
	// Opened, when set, is handed the daemon once it is open and before it
	// serves, by whatever runs it: a test that runs the daemon as
	// ladulasd's child (decision BO) reaches it this way.
	Opened func(*Daemon)
}

// Daemon is an opened sync daemon, ready to serve.
type Daemon struct {
	cfg    config.Config
	logger *slog.Logger

	locks    []*os.File
	db       *sql.DB
	listener net.Listener
	server   *http.Server
	info     localapi.DaemonInfo
	peers    *peering.Service

	index    *index.Index
	rules    *rules.Store
	scanner  *scanner.Scanner
	sync     *filesync.Engine
	ruleSync *rulesync.Engine
	sharing  *sharing.Service
	// git is nil when the git binary is missing.
	git *gitsync.Engine
	// holds asks about agent machines' updates to git configuration; nil
	// when the options name no decider, and the holds then wait.
	holds *githold.Manager
	// chat is the projects' chat rooms (decision BK).
	chat *chat.Engine

	activity *activity.Manager

	statusOpts status.Options
	folders    *localapi.FolderService
	audit      *remoteadmin.Audit

	// mcpListener and mcpServer serve MCP on its socket.
	mcpListener net.Listener
	mcpServer   *http.Server
	// stopMCP cancels the context of every MCP request, so that a call
	// waiting for peers does not hold up shutdown.
	stopMCP context.CancelFunc

	closeOnce sync.Once
	closeErr  error
}

// Open prepares the daemon: it creates the directories, takes the state
// lock, opens and migrates the database and binds the local API socket.
// When Open returns, the daemon is ready, and the caller may report
// readiness to systemd.
//
// A database written by a newer ladulas-sync fails with db.ErrSchemaTooNew.
func Open(ctx context.Context, opts Options) (_ *Daemon, outErr error) {
	cfg := opts.Config

	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	d := Daemon{
		cfg:        cfg,
		logger:     logger,
		statusOpts: opts.Status,
	}

	defer func() {
		if outErr != nil {
			_ = d.Close()
		}
	}()

	for _, dir := range []string{cfg.StateDir, cfg.ConfigDir} {
		tightened, err := config.EnsurePrivateDir(dir)
		if err != nil {
			return nil, fmt.Errorf("make directory private: %w", err)
		}

		if tightened {
			logger.WarnContext(ctx, "restricted directory mode to 0700",
				"dir", dir)
		}
	}

	err := d.takeLock()
	if err != nil {
		return nil, err
	}

	// The schema is brought up to this build's at every start, after a
	// backup (decision BI, amended 2026-12-13): this process is the only
	// one that ever opens the database, so there is no other reader to
	// keep in step and nothing a deploy step adds.
	conn, res, err := db.Open(ctx, cfg.DatabasePath(), db.OpenOptions{
		Migrations: opts.Migrations,
		MigrateOptions: db.MigrateOptions{
			BackupDir: cfg.BackupDir(),
			Logger:    logger,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("open state database: %w", err)
	}

	d.db = conn

	if len(res.Applied) > 0 {
		logger.InfoContext(ctx, "migrated the sync database",
			"applied", len(res.Applied), "schema_version", res.SchemaVersion, "backup", res.BackupPath)
	}

	// psync's per-folder directory takes Ladulås's name (decision BN),
	// under this daemon's locks and before anything scans or writes into
	// the folders.
	moved, err := moveStateDirs(ctx, conn)
	if err != nil {
		return nil, err
	}

	logStateDirs(ctx, logger, moved)
	d.index = index.New(conn)
	d.audit = remoteadmin.NewAudit(conn)

	// Rule changes are versioned under this machine's ID: its Ladulås
	// fingerprint, which the route said.
	if opts.Route == nil || opts.Self.ID == "" {
		return nil, errors.New("open sync: a route and this machine's identity are required")
	}

	// Whether the CLI is a person follows this machine's tier, which
	// ladulasd reads from the pairings and the peer service keeps
	// (decision BM). d.peers is set below, before anything can change a
	// rule.
	d.rules = rules.NewStore(conn,
		rules.WithSelf(opts.Self.ID),
		rules.WithLargeFileLimit(opts.LargeFileLimit),
		rules.WithLogger(logger),
		rules.WithMachineTrusted(func() bool {
			return d.peers != nil && d.peers.SelfTrusted()
		}))
	d.scanner = scanner.New(d.index, d.rules,
		append([]scanner.Option{scanner.WithLogger(logger)}, opts.ScannerOptions...)...)

	actOpts := opts.Activity
	actOpts.Logger = logger

	d.activity, err = activity.New(conn, d.index, d.scanner, d.rules, actOpts)
	if err != nil {
		return nil, fmt.Errorf("start activity manager: %w", err)
	}

	peerListener := opts.PeerListener
	if peerListener == nil {
		return nil, errors.New("open the daemon: no listener for peers' calls")
	}

	peerOpts := opts.Peering
	peerOpts.DB = conn
	peerOpts.Logger = logger
	peerOpts.Route = opts.Route
	peerOpts.Self = opts.Self
	peerOpts.Listener = peerListener

	d.peers, err = peering.New(ctx, peerOpts)
	if err != nil {
		return nil, fmt.Errorf("start peering: %w", err)
	}

	syncOpts := opts.Sync
	syncOpts.DB = conn
	syncOpts.Index = d.index
	syncOpts.Rules = d.rules
	syncOpts.Peers = d.peers
	syncOpts.Scanner = d.scanner
	syncOpts.Logger = logger

	// What file sync writes into a tree is the daemon's own, not the user's:
	// the watcher drops its events. A project a peer changed is active,
	// and that is also how a project directory created for a peer is
	// registered, since its creation is an echo.
	if syncOpts.ExpectWrite == nil {
		syncOpts.ExpectWrite = d.activity.ExpectWrite
	}

	// Pausing a project stops git sync for its repositories as well. Git
	// sync opens after file sync, and before anything can pause a
	// project.
	onPause := syncOpts.OnPauseChanged
	syncOpts.OnPauseChanged = func(folderID, project string) {
		if d.git != nil {
			d.git.ProjectChanged(folderID, project)
		}

		if onPause != nil {
			onPause(folderID, project)
		}
	}

	onApplied := syncOpts.OnApplied
	syncOpts.OnApplied = func(folder index.Folder, project string) {
		actx := context.WithoutCancel(ctx)

		err := d.activity.MarkActive(actx, folder.ID, project, activity.ReasonPeer)
		if errors.Is(err, index.ErrNotFound) {
			// A parent folder registered since the manager last looked.
			err = d.activity.SyncFolders(actx)
			if err == nil {
				err = d.activity.MarkActive(actx, folder.ID, project, activity.ReasonPeer)
			}
		}

		if err != nil {
			logger.Warn("mark project active after a peer's change",
				"folder_id", folder.FolderID, "project", project, "err", err)
		}

		if onApplied != nil {
			onApplied(folder, project)
		}
	}

	if opts.Holds != nil {
		d.holds = githold.New(githold.Options{
			DB:          conn,
			Decider:     opts.Holds,
			Logger:      logger,
			ExpectWrite: d.activity.ExpectWrite,
			Settled: func(ctx context.Context, peer string, req *peerv1.SettledRequest) error {
				client := peerv1connect.NewGitHoldServiceClient(
					d.peers.StreamClient(peer), peering.BaseURL(peering.RouteAddress))

				_, err := client.Settled(ctx, req)

				return err //nolint:wrapcheck // the manager logs it with the hold
			},
		})

		onHeld := syncOpts.OnHeld
		syncOpts.OnHeld = func() {
			d.holds.Wake()

			if onHeld != nil {
				onHeld()
			}
		}
	}

	// A seed's mirror pass waits until this machine has the rules of the
	// machine it seeds from. Rule sync is set up below; these are called
	// only once streams are open, which is after Serve starts.
	syncOpts.RulePosition = func(ctx context.Context) (string, int64, error) {
		return d.ruleSync.Position(ctx)
	}
	syncOpts.RulesReached = func(ctx context.Context, peer, indexID string, seq int64) (bool, error) {
		return d.ruleSync.Reached(ctx, peer, indexID, seq)
	}

	d.sync, err = filesync.New(ctx, syncOpts)
	if err != nil {
		return nil, fmt.Errorf("set up file sync: %w", err)
	}

	d.peers.HandleApproved(d.sync.Handler())

	// A project's chat: its members are the machines file sync says take
	// part in the project (decision BK).
	d.chat = chat.New(chat.Options{
		DB: conn, Members: d.sync, Peers: d.peers, Logger: logger,
		Names: func(ctx context.Context, id string) string {
			p, err := d.peers.Store().Get(ctx, id)
			if err != nil {
				return ""
			}

			return p.Name
		},
	})
	d.peers.HandleApproved(d.chat.Handler())

	// A trusted machine's word on an update of this machine's that it held
	// (decision BJ).
	d.peers.HandleApproved(githold.Handler(conn, d.sync, logger))

	ruleOpts := opts.RuleSync
	ruleOpts.DB = conn
	ruleOpts.Rules = d.rules
	ruleOpts.Peers = d.peers
	ruleOpts.Logger = logger

	if opts.Protect != nil {
		ruleOpts.Protect = opts.Protect
	}

	d.ruleSync, err = rulesync.New(ctx, ruleOpts)
	if err != nil {
		return nil, fmt.Errorf("set up rule sync: %w", err)
	}

	d.peers.HandleApproved(d.ruleSync.Handler())

	// Invitations to share a parent folder, between trusted machines.
	d.sharing = sharing.New(conn, d.peers, logger)
	d.peers.HandleApproved(d.sharing.Handler())

	// A rule that changed, here or on a peer, takes effect at once: the
	// projects it covers are rescanned and watched by the new rules, and
	// file sync sends what an approval released.
	d.rules.OnChange(func(ev rules.ChangeEvent) {
		actx := context.WithoutCancel(ctx)

		for _, c := range ev.Changes {
			if c.Kind == rules.Ignore || c.Kind == rules.Demote {
				d.activity.RulesChanged(actx, c.Scope)
			}
		}

		d.sync.Notify()
	})
	d.openGit(ctx, opts.Git)

	// Before anything is scanned or synced: what a crash left between a
	// rename and its index row must not be taken for a local edit.
	err = d.sync.Recover(ctx)
	if err != nil {
		return nil, fmt.Errorf("recover interrupted applies: %w", err)
	}

	d.info = localapi.DaemonInfo{
		Version:       version.Get(),
		PID:           os.Getpid(),
		StateDir:      cfg.StateDir,
		ConfigDir:     cfg.ConfigDir,
		SchemaVersion: res.SchemaVersion,
		Started:       time.Now(),
		ID:            opts.Self.ID,
		Name:          d.peers.Name(),
		PeerAddress:   d.peers.Addr().String(),
		ProtocolMin:   d.peers.Protocols().Min,
		ProtocolMax:   d.peers.Protocols().Max,
	}

	err = d.listen(ctx)
	if err != nil {
		return nil, err
	}

	err = d.listenMCP(ctx)
	if err != nil {
		return nil, err
	}

	logger.InfoContext(ctx, "daemon ready",
		"version", d.info.Version,
		"state_dir", cfg.StateDir,
		"config_dir", cfg.ConfigDir,
		"socket", cfg.SocketPath,
		"peer_addr", d.peers.Addr().String(),
		"mcp_socket", d.cfg.MCPSocket,
		"id", opts.Self.ID,
		"schema_version", res.SchemaVersion,
		"migrations_applied", len(res.Applied))

	return &d, nil
}

// openGit sets up git-aware sync. git is a runtime dependency of it, not
// of the daemon: without the binary, repositories are left alone, apart
// from the files file sync carries.
func (d *Daemon) openGit(ctx context.Context, gitOpts gitsync.Options) {
	gitOpts.DB = d.db
	gitOpts.Index = d.index
	gitOpts.Peers = d.peers
	gitOpts.Logger = d.logger

	// A checked-out branch moves only once the files of its new commit
	// are in place.
	if gitOpts.WaitWorktree == nil {
		gitOpts.WaitWorktree = d.sync.WaitReceived
	}

	// A repository a peer changed belongs to an active project, like a
	// file a peer changed.
	onApplied := gitOpts.OnApplied
	gitOpts.OnApplied = func(folderID, project string) {
		actx := context.WithoutCancel(ctx)

		folders, err := d.index.Folders(actx)

		for _, f := range folders {
			if f.FolderID == folderID {
				err = d.activity.MarkActive(actx, f.ID, project, activity.ReasonPeer)
			}
		}

		if err != nil {
			d.logger.Warn("mark project active after a peer's git change",
				"folder_id", folderID, "project", project, "err", err)
		}

		if onApplied != nil {
			onApplied(folderID, project)
		}
	}

	git, err := gitsync.New(gitOpts)
	if err != nil {
		d.logger.WarnContext(ctx, "git-aware sync is off", "err", err)

		return
	}

	d.git = git
	d.peers.HandleApproved(git.Handler())
}

// takeLock holds an exclusive flock on the state directory's lock file for
// the life of the daemon, so that two daemons never share a database.
func (d *Daemon) takeLock() error {
	locks, err := takeLocks(d.cfg)
	if err != nil {
		return err
	}

	d.locks = locks

	return nil
}

// takeLocks takes the flock on the state directory's lock file, so two
// daemons never share a database, and the one on psync's, so an old psync
// daemon cannot start against the same parent folders (decision BI).
//
// psync's lock is taken only where psync has left a state directory: a
// machine that never ran psync has nothing to keep out. Where it has, the
// lock file is created if psync had not, since a psync that starts later
// creates the same file and finds it locked.
func takeLocks(cfg config.Config) ([]*os.File, error) {
	own, err := flockFile(filepath.Join(cfg.StateDir, config.LockName))
	if err != nil {
		return nil, fmt.Errorf("lock state directory %q: %w", cfg.StateDir, err)
	}

	if cfg.PsyncStateDir == "" {
		return []*os.File{own}, nil
	}

	info, err := os.Stat(cfg.PsyncStateDir)
	if errors.Is(err, os.ErrNotExist) {
		return []*os.File{own}, nil
	}

	if err != nil {
		_ = own.Close()

		return nil, fmt.Errorf("look for psync's state: %w", err)
	}

	if !info.IsDir() {
		return []*os.File{own}, nil
	}

	psync, err := flockFile(cfg.PsyncLockPath())
	if errors.Is(err, ErrAlreadyRunning) {
		_ = own.Close()

		return nil, ErrPsyncRunning
	}

	if err != nil {
		_ = own.Close()

		return nil, fmt.Errorf("take psync's lock: %w", err)
	}

	return []*os.File{own, psync}, nil
}

// lockPatience is how long a held lock is waited for before it counts as
// another daemon's. A lock just released can still be held for a moment by a
// child the process forked to run git, which shares the open file until it
// execs; Migrate followed by Open, or a quick restart, would otherwise trip
// over that.
const lockPatience = time.Second

// flockFile takes an exclusive flock on path, creating the file; a lock
// somebody else holds for longer than lockPatience is ErrAlreadyRunning.
func flockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}

	deadline := time.Now().Add(lockPatience)

	for {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if !errors.Is(err, unix.EWOULDBLOCK) || time.Now().After(deadline) {
			break
		}

		time.Sleep(20 * time.Millisecond)
	}

	if errors.Is(err, unix.EWOULDBLOCK) {
		_ = f.Close()

		return nil, fmt.Errorf("%w: %s is locked", ErrAlreadyRunning, path)
	}

	if err != nil {
		_ = f.Close()

		return nil, fmt.Errorf("lock %s: %w", path, err)
	}

	return f, nil
}

// Migrate does what Open does to the database and the folders — the schema
// migrations and the rename of psync's per-folder directories — under the
// same locks, so it cannot run under a daemon that is serving, and imports
// psync's configuration when opts.Import asks for it. The import is the one
// thing Open never does: it copies parent folders that then start syncing,
// and stops and disables psync's and docat's units.
func Migrate(ctx context.Context, opts Options) (*MigrateResult, error) {
	cfg := opts.Config

	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	for _, dir := range []string{cfg.StateDir, cfg.ConfigDir} {
		_, err := config.EnsurePrivateDir(dir)
		if err != nil {
			return nil, fmt.Errorf("make directory private: %w", err)
		}
	}

	locks, err := takeLocks(cfg)
	if err != nil {
		return nil, err
	}

	defer func() {
		for _, f := range locks {
			_ = f.Close()
		}
	}()

	conn, res, err := db.Open(ctx, cfg.DatabasePath(), db.OpenOptions{
		Migrations: opts.Migrations,
		MigrateOptions: db.MigrateOptions{
			BackupDir: cfg.BackupDir(),
			Logger:    logger,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("migrate the sync database: %w", err)
	}

	out := &MigrateResult{MigrateResult: res}

	// The import runs under the same locks, so psync cannot be running
	// while its database is read, and nothing else is writing this one.
	if opts.Import != nil {
		imp, err := psyncimport.Import(ctx, conn, *opts.Import)
		if err != nil {
			_ = conn.Close()

			return nil, fmt.Errorf("import psync's configuration: %w", err)
		}

		out.Import = &imp
	}

	// Under the same locks, so no daemon is writing into the folders:
	// psync's per-folder directory takes Ladulås's name (decision BN).
	out.StateDirs, err = moveStateDirs(ctx, conn)
	if err != nil {
		_ = conn.Close()

		return nil, err
	}

	err = conn.Close()
	if err != nil {
		return nil, fmt.Errorf("close the sync database: %w", err)
	}

	return out, nil
}

// MigrateResult is what Migrate did: the schema migration, and the import
// of psync's configuration when it was asked for.
type MigrateResult struct {
	*db.MigrateResult

	Import *psyncimport.Result
	// StateDirs is what was found of psync's per-folder directory, one
	// entry for each parent folder that had it or had no state directory
	// at all; a folder already on Ladulås's name is left out.
	StateDirs []StateDirResult
}

// logStateDirs logs what moveStateDirs found: a rename, or a folder that
// is left on the name it has, which is logged at every start until it is
// settled.
func logStateDirs(ctx context.Context, logger *slog.Logger, moved []StateDirResult) {
	for _, r := range moved {
		switch {
		case r.Err != nil:
			logger.WarnContext(ctx, "could not rename the parent folder's .psync directory; it goes on using it",
				"path", r.Path, "err", r.Err)
		case r.Move == scanner.StateDirMoved:
			logger.InfoContext(ctx, "renamed the parent folder's state directory",
				"path", r.Path, "from", pathsafe.LegacyStateDir, "to", pathsafe.StateDir)
		case r.Move == scanner.StateDirBoth:
			logger.WarnContext(ctx, "parent folder has both state directories; the old one is no longer managed",
				"path", r.Path, "used", pathsafe.StateDir, "left", pathsafe.LegacyStateDir)
		case r.Move == scanner.StateDirAbsent:
			logger.WarnContext(ctx, "parent folder has no state directory; is its disk mounted?",
				"path", r.Path)
		case r.Move == scanner.StateDirCurrent:
		}
	}
}

// StateDirResult is the rename of one parent folder's state directory
// from psync's name to pathsafe.StateDir.
type StateDirResult struct {
	Path string
	Move scanner.StateDirMove
	// Err is why the folder's directory could not be renamed or looked
	// at. The folder keeps working from whichever name it has.
	Err error
}

// moveStateDirs renames psync's state directory in every parent folder
// that has it. A folder that cannot be renamed — its disk is not mounted,
// or the new name is in the way — goes on using the old name, so a failure
// is reported rather than returned.
func moveStateDirs(ctx context.Context, conn *sql.DB) ([]StateDirResult, error) {
	folders, err := index.New(conn).Folders(ctx)
	if err != nil {
		return nil, fmt.Errorf("list parent folders: %w", err)
	}

	var out []StateDirResult

	for _, f := range folders {
		move, err := scanner.MoveLegacyStateDir(f.Path)
		if err == nil && move == scanner.StateDirCurrent {
			continue
		}

		out = append(out, StateDirResult{Path: f.Path, Move: move, Err: err})
	}

	return out, nil
}

func (d *Daemon) listen(ctx context.Context) error {
	path := d.cfg.SocketPath

	err := config.CheckSocketPath(path)
	if err != nil {
		return fmt.Errorf("check socket path: %w", err)
	}

	l, err := listenUnix(ctx, path)
	if err != nil {
		return err
	}

	d.listener = l

	handlerOpts := []connect.HandlerOption{
		connect.WithReadMaxBytes(localapi.MaxMessageBytes),
	}

	daemonSvc := localapi.NewDaemonService(d.info)
	peerSvc := localapi.NewPeerService(d.peers)
	ruleSvc := localapi.NewRuleService(d.rules, d.index)
	ruleSvc.SetProtector(d.ruleSync.AskProtect)
	statusSvc := localapi.NewStatusService(d.info,
		status.New(d.index, d.activity, d.sync, d.peers, d.statusOpts),
		history.NewStore(d.db), d.peers, d.rules)
	statusSvc.SetActivity(d.sync)
	statusSvc.SetChanges(func() []<-chan struct{} {
		return []<-chan struct{}{
			d.sync.Changed(), d.rules.Changed(), d.peers.Store().Changed(), d.sharing.Changed(),
		}
	})

	d.folders = localapi.NewFolderService(d.index, d.scanner, d.activity, d.sync, d.sharing, d.peers, d.logger)
	adminSvc := localapi.NewAdminService(d.peers, d.audit)
	conflictSvc := localapi.NewConflictService(d.sync, d.index, d.db)
	trashSvc := localapi.NewTrashService(d.sync, d.index)
	chatSvc := localapi.NewChatService(d.chat, d.peers.ID())

	// The local API is mounted twice: on the socket, and as the admin
	// mount on the peer listener, where peers this machine granted admin
	// reach it (see internal/remoteadmin).
	localMux := func(opts ...connect.HandlerOption) *http.ServeMux {
		mux := http.NewServeMux()

		mux.Handle(localv1connect.NewDaemonServiceHandler(daemonSvc, opts...))
		mux.Handle(localv1connect.NewPeerServiceHandler(peerSvc, opts...))
		mux.Handle(localv1connect.NewRuleServiceHandler(ruleSvc, opts...))
		mux.Handle(localv1connect.NewStatusServiceHandler(statusSvc, opts...))
		mux.Handle(localv1connect.NewFolderServiceHandler(d.folders, opts...))
		mux.Handle(localv1connect.NewAdminServiceHandler(adminSvc, opts...))
		mux.Handle(localv1connect.NewConflictServiceHandler(conflictSvc, opts...))
		mux.Handle(localv1connect.NewTrashServiceHandler(trashSvc, opts...))
		mux.Handle(localv1connect.NewChatServiceHandler(chatSvc, opts...))

		return mux
	}

	adminServer := remoteadmin.NewServer(d.peers, d.audit, d.logger)
	d.peers.HandleApproved(adminServer.Handler(localMux(slices.Concat(handlerOpts,
		[]connect.HandlerOption{connect.WithInterceptors(adminServer.Interceptor())})...)))

	// Only the socket forwards: a call that came from a peer is never
	// forwarded again.
	forwarder := remoteadmin.NewForwarder(d.peers, d.logger)

	d.server = &http.Server{
		Handler:           forwarder.Wrap(localMux(handlerOpts...)),
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          slog.NewLogLogger(d.logger.Handler(), slog.LevelWarn),
	}

	// Shutdown waits for every request, and a watch never ends by
	// itself.
	d.server.RegisterOnShutdown(statusSvc.StopWatches)

	return nil
}

// listenMCP binds the MCP socket, with the local API's access control, and
// sets up the server that Serve runs on it.
func (d *Daemon) listenMCP(ctx context.Context) error {
	l, err := listenUnix(ctx, d.cfg.MCPSocket)
	if err != nil {
		return fmt.Errorf("listen for MCP: %w", err)
	}

	d.mcpListener = l

	srv := mcpserver.New(mcpserver.Options{
		Logger:   d.logger.With("listener", "mcp"),
		Index:    d.index,
		Activity: d.activity,
		Scanner:  d.scanner,
		Sync:     d.sync,
		Rules:    d.rules,
		Peers:    d.peers,
		Status:   status.New(d.index, d.activity, d.sync, d.peers, d.statusOpts),
		Git:      d.git,
		Version:  d.info.Version,
	})

	baseCtx, stop := context.WithCancel(context.Background())
	d.stopMCP = stop

	d.mcpServer = &http.Server{
		Handler:           srv.Handler(),
		BaseContext:       func(net.Listener) context.Context { return baseCtx },
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          slog.NewLogLogger(d.logger.Handler(), slog.LevelWarn),
	}

	return nil
}

// Chat is the projects' chat rooms (decision BK).
func (d *Daemon) Chat() *chat.Engine {
	return d.chat
}

// DB is the state database.
func (d *Daemon) DB() *sql.DB {
	return d.db
}

// Index is the local index of parent folders, projects and their entries.
func (d *Daemon) Index() *index.Index {
	return d.index
}

// Rules is the store of ignore and demotion rules.
func (d *Daemon) Rules() *rules.Store {
	return d.rules
}

// RuleSync replicates rules to and from peers.
func (d *Daemon) RuleSync() *rulesync.Engine {
	return d.ruleSync
}

// Scanner runs the cheap scan that keeps the index up to date.
func (d *Daemon) Scanner() *scanner.Scanner {
	return d.scanner
}

// Activity tracks which projects are active, inactive or dormant, and
// watches or schedules scans of them accordingly.
func (d *Daemon) Activity() *activity.Manager {
	return d.activity
}

// Sync is the file sync engine.
func (d *Daemon) Sync() *filesync.Engine {
	return d.sync
}

// Git is the git-aware sync engine, or nil when git is not installed.
func (d *Daemon) Git() *gitsync.Engine {
	return d.git
}

// Config is the daemon's resolved configuration.
func (d *Daemon) Config() config.Config {
	return d.cfg
}

// Peers is the daemon's peer service.
func (d *Daemon) Peers() *peering.Service {
	return d.peers
}

// Audit is the audit log of remote admin calls peers made here.
func (d *Daemon) Audit() *remoteadmin.Audit {
	return d.audit
}

// Info describes the daemon as the local API reports it.
func (d *Daemon) Info() localapi.DaemonInfo {
	return d.info
}

// Serve serves the local API and the peer listener until ctx is
// cancelled, then shuts down and closes the daemon.
func (d *Daemon) Serve(ctx context.Context) error {
	errc := make(chan error, 1)

	go func() {
		errc <- d.server.Serve(d.listener)
	}()

	mcpErr := make(chan error, 1)

	go func() {
		mcpErr <- d.mcpServer.Serve(d.mcpListener)
	}()

	peerCtx, stopPeers := context.WithCancel(ctx)
	defer stopPeers()

	peerErr := make(chan error, 1)

	go func() {
		peerErr <- d.peers.Serve(peerCtx)
	}()

	activityDone := make(chan struct{})

	go func() {
		defer close(activityDone)

		err := d.activity.Run(peerCtx)
		if err != nil {
			d.logger.Error("activity manager stopped", "err", err)
		}
	}()

	syncErr := make(chan error, 1)

	go func() {
		syncErr <- d.sync.Run(peerCtx)
	}()

	ruleErr := make(chan error, 1)

	go func() {
		ruleErr <- d.ruleSync.Run(peerCtx)
	}()

	gitDone := make(chan struct{})

	go func() {
		defer close(gitDone)

		if d.git == nil {
			return
		}

		err := d.git.Run(peerCtx)
		if err != nil {
			d.logger.Error("git sync stopped", "err", err)
		}
	}()

	chatDone := make(chan struct{})

	go func() {
		defer close(chatDone)

		err := d.chat.Run(peerCtx)
		if err != nil {
			d.logger.Error("chat delivery stopped", "err", err)
		}
	}()

	holdsDone := make(chan struct{})

	go func() {
		defer close(holdsDone)

		if d.holds == nil {
			return
		}

		err := d.holds.Run(peerCtx)
		if err != nil {
			d.logger.Error("git holds stopped", "err", err)
		}
	}()

	var serveErr error

	select {
	case <-ctx.Done():
	case serveErr = <-errc:
	case serveErr = <-mcpErr:
	case serveErr = <-peerErr:
		peerErr <- nil
	case serveErr = <-syncErr:
		syncErr <- nil
	case serveErr = <-ruleErr:
		ruleErr <- nil
	}

	d.logger.Info("daemon stopping")

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()

	err := d.server.Shutdown(shutdownCtx)
	if err != nil {
		d.logger.Warn("local API did not shut down cleanly", "err", err)
	}

	// A call waiting for peers would hold Shutdown for as long as it
	// waits; its context ends first.
	d.stopMCP()

	err = d.mcpServer.Shutdown(shutdownCtx)
	if err != nil {
		d.logger.Warn("MCP server did not shut down cleanly", "err", err)
	}

	// Sync streams are long-lived requests on the peer listener; they
	// end when the engine stops, which lets the listener shut down.
	stopPeers()

	err = <-syncErr
	if err != nil {
		d.logger.Warn("file sync did not stop cleanly", "err", err)
	}

	err = <-ruleErr
	if err != nil {
		d.logger.Warn("rule sync did not stop cleanly", "err", err)
	}

	// Git's watch streams are requests on the peer listener too.
	<-gitDone
	<-holdsDone
	<-chatDone

	if d.git != nil {
		_ = d.git.Close()
	}

	err = <-peerErr
	if err != nil {
		d.logger.Warn("peer listener did not shut down cleanly", "err", err)
	}

	<-activityDone

	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		_ = d.Close()

		return fmt.Errorf("serve: %w", serveErr)
	}

	return d.Close()
}

// Close releases everything Open acquired. It is safe to call more than
// once, and Serve calls it on the way out.
func (d *Daemon) Close() error {
	d.closeOnce.Do(func() {
		var errs []error

		if d.server != nil {
			errs = append(errs, ignoreClosed(d.server.Close()))
		}

		if d.listener != nil {
			errs = append(errs, ignoreClosed(d.listener.Close()))
			_ = os.Remove(d.cfg.SocketPath)
		}

		if d.mcpServer != nil {
			d.stopMCP()
			errs = append(errs, ignoreClosed(d.mcpServer.Close()))
		}

		if d.mcpListener != nil {
			errs = append(errs, ignoreClosed(d.mcpListener.Close()))
		}

		if d.folders != nil {
			d.folders.Close()
		}

		if d.peers != nil {
			errs = append(errs, d.peers.Close())
		}

		if d.activity != nil {
			errs = append(errs, d.activity.Close())
		}

		if d.sync != nil {
			errs = append(errs, d.sync.Close())
		}

		if d.ruleSync != nil {
			errs = append(errs, d.ruleSync.Close())
		}

		if d.git != nil {
			errs = append(errs, d.git.Close())
		}

		if d.db != nil {
			errs = append(errs, d.db.Close())
		}

		for _, f := range d.locks {
			errs = append(errs, f.Close())
		}

		d.closeErr = errors.Join(errs...)
	})

	return d.closeErr
}

func ignoreClosed(err error) error {
	if errors.Is(err, net.ErrClosed) || errors.Is(err, http.ErrServerClosed) {
		return nil
	}

	return err
}

// listenUnix listens on a unix socket for this user alone: a 0700 directory
// and a 0600 socket. A socket file left behind by a daemon that died is
// removed, but one that answers belongs to a daemon using another state
// directory.
func listenUnix(ctx context.Context, path string) (net.Listener, error) {
	err := config.CheckSocketPath(path)
	if err != nil {
		return nil, fmt.Errorf("check socket path: %w", err)
	}

	_, err = config.EnsurePrivateDir(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("socket directory: %w", err)
	}

	if _, err := os.Lstat(path); err == nil {
		var dialer net.Dialer

		c, err := dialer.DialContext(ctx, "unix", path)
		if err == nil {
			_ = c.Close()

			return nil, fmt.Errorf("%w: socket %q is in use",
				ErrAlreadyRunning, path)
		}

		err = os.Remove(path)
		if err != nil {
			return nil, fmt.Errorf("remove stale socket: %w", err)
		}
	}

	var lc net.ListenConfig

	l, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen on %q: %w", path, err)
	}

	err = os.Chmod(path, 0o600)
	if err != nil {
		_ = l.Close()

		return nil, fmt.Errorf("restrict socket mode: %w", err)
	}

	return l, nil
}
