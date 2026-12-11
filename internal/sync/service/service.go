// Package service is ladulas-sync's command line: the daemon and the
// migration step. Everything that talks to a running daemon is `ladulas
// sync`, in internal/sync/cli, which is why this is a package of its own: the
// `ladulas` binary links the client commands and none of the daemon.
//
// Flags that locate an instance (--state-dir, --config-dir, --socket) are
// global, and every flag has a LADULAS_SYNC_* environment variable, so that a
// test or a second instance can be pointed elsewhere wholesale.
package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/urfave/cli/v3"

	"github.com/hugowetterberg/ladulas/internal/sync/config"
	"github.com/hugowetterberg/ladulas/internal/sync/daemon"
	"github.com/hugowetterberg/ladulas/internal/sync/db"
	"github.com/hugowetterberg/ladulas/internal/sync/gitsync"
	"github.com/hugowetterberg/ladulas/internal/sync/logging"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/internal/sync/psyncimport"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
	"github.com/hugowetterberg/ladulas/internal/sync/systemd"
	"github.com/hugowetterberg/ladulas/internal/sync/version"
)

// Main runs ladulas-sync's command line and returns the process exit status.
func Main(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	cmd := Command()
	cmd.Reader = os.Stdin
	cmd.Writer = stdout
	cmd.ErrWriter = stderr

	err := cmd.Run(ctx, args)
	if err == nil {
		return 0
	}

	_, _ = fmt.Fprintf(stderr, "%s: %v\n", cmd.Name, err)

	// The unit does not restart on these: each needs a person to act, and
	// a restart loop would only fill the journal.
	if errors.Is(err, db.ErrSchemaTooNew) || errors.Is(err, db.ErrMigrationsPending) ||
		errors.Is(err, daemon.ErrPsyncRunning) {
		return systemd.ExitIncompatibleState
	}

	return 1
}

// Command builds ladulas-sync's command tree.
func Command() *cli.Command {
	return &cli.Command{
		Name:    "ladulas-sync",
		Usage:   "Ladulås's sync process: parent folders of projects, kept in sync between paired machines",
		Version: version.Get(),
		Flags:   locationFlags(),
		ExitErrHandler: func(context.Context, *cli.Command, error) {
			// Main reports errors and picks the exit status.
		},
		Commands: []*cli.Command{runCommand(), migrateCommand()},
	}
}

// locationFlags are the flags that locate an instance.
func locationFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:    "state-dir",
			Usage:   "state directory (default $XDG_STATE_HOME/ladulas/sync)",
			Sources: cli.EnvVars(config.EnvStateDir),
		},
		&cli.StringFlag{
			Name:    "config-dir",
			Usage:   "configuration directory (default ~/.config/ladulas/sync)",
			Sources: cli.EnvVars(config.EnvConfigDir),
		},
		&cli.StringFlag{
			Name:    "psync-state-dir",
			Usage:   "psync's state directory, locked while the daemon runs (default $XDG_STATE_HOME/psync)",
			Sources: cli.EnvVars("LADULAS_SYNC_PSYNC_STATE_DIR"),
		},
		&cli.StringFlag{
			Name:    "socket",
			Usage:   "local API socket (default $XDG_RUNTIME_DIR/ladulas/sync.sock)",
			Sources: cli.EnvVars(config.EnvSocket),
		},
	}
}

// resolveConfig reads the global location flags.
func resolveConfig(cmd *cli.Command) (config.Config, error) {
	cfg := config.Config{
		StateDir:      cmd.String("state-dir"),
		ConfigDir:     cmd.String("config-dir"),
		SocketPath:    cmd.String("socket"),
		PsyncStateDir: cmd.String("psync-state-dir"),
	}

	cfg, err := cfg.Resolve()
	if err != nil {
		return config.Config{}, fmt.Errorf("resolve locations: %w", err)
	}

	return cfg, nil
}

func runCommand() *cli.Command {
	return &cli.Command{
		Name:  "run",
		Usage: "run the sync daemon",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:    "peer-socket",
				Usage:   "unix socket ladulasd hands peers' calls to",
				Sources: cli.EnvVars(config.EnvPeerSocket),
			},
			&cli.StringFlag{
				Name:  "route-socket",
				Usage: "ladulasd's sync route socket (default beside its control socket)",
			},
			&cli.StringFlag{
				Name:    "mcp-socket",
				Usage:   "unix socket the MCP tools are served on (default beside the local API's)",
				Sources: cli.EnvVars(config.EnvMCPSocket),
			},
			&cli.StringFlag{
				Name:    "git",
				Usage:   "git binary used for syncing repositories",
				Value:   "git",
				Sources: cli.EnvVars("LADULAS_SYNC_GIT"),
			},
			&cli.StringFlag{
				Name:    "log-format",
				Usage:   "auto, journal, text or json; auto uses the journal under systemd",
				Value:   string(logging.FormatAuto),
				Sources: cli.EnvVars("LADULAS_SYNC_LOG_FORMAT"),
			},
			&cli.StringFlag{
				Name:    "log-level",
				Usage:   "debug, info, warn or error",
				Value:   "info",
				Sources: cli.EnvVars("LADULAS_SYNC_LOG_LEVEL"),
			},
		},
		Action: runDaemon,
	}
}

func runDaemon(ctx context.Context, cmd *cli.Command) (outErr error) {
	level, err := logging.ParseLevel(cmd.String("log-level"))
	if err != nil {
		return fmt.Errorf("parse --log-level: %w", err)
	}

	logger, closeLog, err := logging.New(logging.Options{
		Format: logging.Format(cmd.String("log-format")),
		Level:  level,
		Stderr: cmd.Root().ErrWriter,
	})
	if err != nil {
		return fmt.Errorf("set up logging: %w", err)
	}

	defer func() { _ = closeLog() }()

	defer func() {
		if outErr != nil {
			logger.Error("daemon failed", "err", outErr)
		}
	}()

	cfg, err := resolveConfig(cmd)
	if err != nil {
		return err
	}

	if socket := cmd.String("peer-socket"); socket != "" {
		cfg.PeerSocket = socket
	}

	if socket := cmd.String("mcp-socket"); socket != "" {
		cfg.MCPSocket = socket
	}

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Sync is this machine's Ladulås identity to its peers, which ladulasd
	// holds and reports only while the store is unlocked: a sealed machine
	// does not sync (decision BI), and sync waits here until it is not.
	route := peering.NewLadulasdRoute(cmd.String("route-socket"))

	view, err := peering.FirstView(ctx, route, func() {
		logger.Info("waiting for ladulasd: sync starts once the store is unlocked")

		_ = systemd.Notify("STATUS=waiting for the store to be unlocked")
	})
	if err != nil {
		return err
	}

	d, err := daemon.Open(ctx, daemon.Options{
		Config:  cfg,
		Logger:  logger,
		Route:   route,
		Self:    view.Self,
		Protect: route,
		Git:     gitsync.Options{Git: cmd.String("git")},
	})
	if err != nil {
		return fmt.Errorf("open daemon: %w", err)
	}

	err = systemd.Notify("READY=1")
	if err != nil {
		logger.Warn("could not notify systemd of readiness", "err", err)
	}

	err = d.Serve(ctx)

	_ = systemd.Notify("STOPPING=1")

	if err != nil {
		return fmt.Errorf("serve: %w", err)
	}

	return nil
}

func migrateCommand() *cli.Command {
	return &cli.Command{
		Name:  "migrate",
		Usage: "bring the sync database's schema up to this version, with the daemon stopped",
		Description: "The daemon never migrates its own schema: a migration can take a while, and\n" +
			"one at start-up turns every restart into a schema change. Run this after\n" +
			"installing a new version, and before the first start, with the daemon\n" +
			"stopped; it takes the daemon's locks, so it refuses while one is serving.\n" +
			"An existing database is backed up first.\n\n" +
			"The first time, it also brings psync's configuration across from\n" +
			"psync's state directory — parent folders, rules, opt-outs and pauses,\n" +
			"not history — lists the machines psync was paired with so they can be\n" +
			"re-paired, and stops and disables psync.service and docat.service.\n" +
			"psync's own files are read and never changed.\n\n" +
			"Every time, it renames each parent folder's .psync directory to\n" +
			".ladulas-sync, where that has not been done.",
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  "no-import",
				Usage: "do not import psync's configuration or disable the old units",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			cfg, err := resolveConfig(cmd)
			if err != nil {
				return err
			}

			opts := daemon.Options{Config: cfg}
			if !cmd.Bool("no-import") {
				opts.Import = &psyncimport.Options{
					PsyncStateDir: cfg.PsyncStateDir,
					Units:         psyncimport.Systemctl{},
				}
			}

			res, err := daemon.Migrate(ctx, opts)
			if err != nil {
				return err //nolint:wrapcheck // already says what it was doing
			}

			w := cmd.Root().Writer

			if len(res.Applied) == 0 {
				_, err = fmt.Fprintf(w, "The sync database is current (%s).\n", res.SchemaVersion)
			} else {
				_, err = fmt.Fprintf(w, "Applied %d migrations; the schema is now %s.\n",
					len(res.Applied), res.SchemaVersion)
			}

			if err == nil && res.BackupPath != "" {
				_, err = fmt.Fprintf(w, "The database before migrating is in %s.\n", res.BackupPath)
			}

			if err == nil && res.Import != nil {
				err = writeImport(w, res.Import)
			}

			if err == nil {
				err = writeStateDirs(w, res.StateDirs)
			}

			if err != nil {
				return fmt.Errorf("write output: %w", err)
			}

			return nil
		},
	}
}

// writeStateDirs says which parent folders' state directories took
// Ladulås's name, and which could not.
func writeStateDirs(w io.Writer, dirs []daemon.StateDirResult) error {
	var b strings.Builder

	for _, d := range dirs {
		switch {
		case d.Err != nil:
			fmt.Fprintf(&b, "%s: %s was not renamed, and is used as it is: %v\n",
				d.Path, pathsafe.LegacyStateDir, d.Err)
		case d.Move == scanner.StateDirMoved:
			fmt.Fprintf(&b, "%s: renamed %s to %s.\n", d.Path, pathsafe.LegacyStateDir, pathsafe.StateDir)
		case d.Move == scanner.StateDirAbsent:
			fmt.Fprintf(&b, "%s: has neither %s nor %s; is its disk mounted? "+
				"Run migrate again once it is.\n",
				d.Path, pathsafe.StateDir, pathsafe.LegacyStateDir)
		case d.Move == scanner.StateDirBoth:
			fmt.Fprintf(&b, "%s: has both %s and %s; %s is used, and what is in %s "+
				"is no longer managed.\n",
				d.Path, pathsafe.StateDir, pathsafe.LegacyStateDir, pathsafe.StateDir, pathsafe.LegacyStateDir)
		}
	}

	_, err := io.WriteString(w, b.String())

	return err //nolint:wrapcheck // the caller says what it was writing
}

// writeImport says what the psync import did, and what is left to a person.
func writeImport(w io.Writer, res *psyncimport.Result) error {
	var b strings.Builder

	switch res.Outcome {
	case psyncimport.AlreadyDone, psyncimport.NoPsync:
		return nil
	case psyncimport.NotEmpty:
		b.WriteString("psync's configuration was not imported: this database already has parent folders.\n")
	case psyncimport.Imported:
		fmt.Fprintf(&b, "Imported from psync: %d parent folders, %d rules, %d opted-out and %d paused projects.\n",
			len(res.Folders), res.Rules, len(res.OptedOut), len(res.Paused))

		for _, f := range res.Folders {
			fmt.Fprintf(&b, "  folder %s\n", f)
		}
	}

	if len(res.OldPeers) > 0 {
		b.WriteString("psync's pairings do not carry over; pair these machines with `ladulas pair`:\n")

		for _, p := range res.OldPeers {
			fmt.Fprintf(&b, "  %s (%s)\n", p.Name, p.ID)
		}
	}

	for _, u := range res.Disabled {
		fmt.Fprintf(&b, "Stopped and disabled %s.\n", u)
	}

	_, err := io.WriteString(w, b.String())

	return err //nolint:wrapcheck // the caller says it was writing output
}
