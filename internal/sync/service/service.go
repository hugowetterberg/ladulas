// Package service is the sync process's command line, which is ladulasd's:
// `ladulasd child sync`, the daemon as ladulasd's child (decision BO), and
// `ladulasd sync migrate`, the migration step run by hand. Everything that
// talks to a running daemon is `ladulas sync`, in internal/sync/cli, which
// is why this is a package of its own: the `ladulas` binary links the client
// commands and none of the daemon.
//
// Every flag has a LADULAS_SYNC_* environment variable, so that a test or a
// second instance can be pointed elsewhere wholesale.
package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/hugowetterberg/ladulas/internal/child"
	"github.com/hugowetterberg/ladulas/internal/sync/config"
	"github.com/hugowetterberg/ladulas/internal/sync/daemon"
	"github.com/hugowetterberg/ladulas/internal/sync/db"
	"github.com/hugowetterberg/ladulas/internal/sync/gitsync"
	"github.com/hugowetterberg/ladulas/internal/sync/logging"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/internal/sync/psyncimport"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
	ladulasversion "github.com/hugowetterberg/ladulas/internal/version"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// Command is `ladulasd sync`: what there is of the sync process to run by
// hand. The daemon itself is ladulasd's child (decision BO), started by
// ladulasd as `ladulasd child sync` and never by a person.
func Command() *cli.Command {
	return &cli.Command{
		Name:     "sync",
		Usage:    "the sync process's own steps, run by hand: migrate",
		Commands: []*cli.Command{migrateCommand()},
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
			Name:    "sync-config-dir",
			Usage:   "sync's configuration directory (default ~/.config/ladulas/sync)",
			Sources: cli.EnvVars(config.EnvConfigDir),
		},
		&cli.StringFlag{
			Name:    "psync-state-dir",
			Usage:   "psync's state directory, locked while the daemon runs (default $XDG_STATE_HOME/psync)",
			Sources: cli.EnvVars("LADULAS_SYNC_PSYNC_STATE_DIR"),
		},
		&cli.StringFlag{
			Name:    "sync-socket",
			Usage:   "local API socket (default $XDG_RUNTIME_DIR/ladulas/sync.sock)",
			Sources: cli.EnvVars(config.EnvSocket),
		},
	}
}

// resolveConfig reads the location flags.
func resolveConfig(cmd *cli.Command) (config.Config, error) {
	cfg := config.Config{
		StateDir:      cmd.String("state-dir"),
		ConfigDir:     cmd.String("sync-config-dir"),
		SocketPath:    cmd.String("sync-socket"),
		PsyncStateDir: cmd.String("psync-state-dir"),
	}

	cfg, err := cfg.Resolve()
	if err != nil {
		return config.Config{}, fmt.Errorf("resolve locations: %w", err)
	}

	return cfg, nil
}

// ChildCommand is `ladulasd child sync`: the sync daemon, on the channel
// to the ladulasd that started it.
func ChildCommand() *cli.Command {
	return &cli.Command{
		Name:  child.Sync,
		Usage: "the sync daemon, as ladulasd's child",
		Flags: append(locationFlags(),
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
				Name:    "log-level",
				Usage:   "debug, info, warn or error",
				Value:   "info",
				Sources: cli.EnvVars("LADULAS_SYNC_LOG_LEVEL"),
			},
		),
		Action: func(ctx context.Context, cmd *cli.Command) error {
			ctx, stop := child.SignalContext(ctx)
			defer stop()

			level, err := logging.ParseLevel(cmd.String("log-level"))
			if err != nil {
				return fmt.Errorf("parse --log-level: %w", err)
			}

			logger := child.NewChildLogger(os.Stderr, level)

			cfg, err := resolveConfig(cmd)
			if err != nil {
				return err
			}

			if socket := cmd.String("mcp-socket"); socket != "" {
				cfg.MCPSocket = socket
			}

			link, err := child.AttachStdio(child.LinkOptions{
				Name: child.Sync, Version: ladulasversion.String(), Logger: logger,
			})
			if err != nil {
				return err //nolint:wrapcheck // says what it was doing
			}

			defer func() { _ = link.Close() }()

			return RunChild(ctx, link, logger, daemon.Options{
				Config: cfg,
				Git:    gitsync.Options{Git: cmd.String("git")},
			})
		},
	}
}

// RunChild runs the sync daemon on link until ladulasd stops it. opts is
// the daemon's, less what the link provides: the route, the identity it
// reports and the listener for peers' calls.
//
// A state restarting cannot fix — a database that needs migrating or is
// newer than this build, psync still running — is reported as blocked, with
// what to run, and the child waits to be stopped: ladulasd does not start
// it again until somebody asks it to.
func RunChild(ctx context.Context, link *child.Link, logger *slog.Logger, opts daemon.Options) (outErr error) {
	ctx, stop := link.Context(ctx)
	defer stop()

	defer func() {
		if outErr != nil {
			logger.Error("daemon failed", "err", outErr)
		}
	}()

	// Sync is this machine's Ladulås identity to its peers, which ladulasd
	// holds and reports only while the store is unlocked: a sealed machine
	// does not sync (decision BI), and sync waits here until it is not.
	route := peering.NewLadulasdRoute(link.Transport())

	view, err := peering.FirstView(ctx, route, func() {
		logger.Info("waiting for ladulasd: sync starts once the store is unlocked")

		link.Report(ladulasv1.ChildState_CHILD_WAITING, "waiting for the store to be unlocked")
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}

		return err //nolint:wrapcheck // says what it was waiting for
	}

	link.Report(ladulasv1.ChildState_CHILD_STARTING, "opening the sync database")

	opts.Logger = logger
	opts.Route = route
	opts.Self = view.Self
	opts.Protect = route
	opts.PeerListener = link.Listener()

	d, err := daemon.Open(ctx, opts)
	if reason := blockedReason(err); reason != "" {
		return link.Block(ctx, err, reason)
	}

	if err != nil {
		return fmt.Errorf("open daemon: %w", err)
	}

	if opts.Opened != nil {
		opts.Opened(d)
	}

	link.Report(ladulasv1.ChildState_CHILD_READY, "")

	err = d.Serve(ctx)
	if err != nil {
		return fmt.Errorf("serve: %w", err)
	}

	return nil
}

// blockedReason is what a person has to do about an error restarting the
// sync process cannot fix, or empty for one it might.
func blockedReason(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, db.ErrMigrationsPending):
		return "the sync database needs migrating: run `ladulasd sync migrate`, " +
			"then `ladulas child start sync`"
	case errors.Is(err, db.ErrSchemaTooNew):
		return "the sync database was written by a newer Ladulås than this one: " +
			"install that version or a later one"
	case errors.Is(err, daemon.ErrPsyncRunning):
		return "psync is running, and two syncers on one parent folder lose data: " +
			"run `systemctl --user disable --now psync.service`, then `ladulas child start sync`"
	}

	return ""
}

func migrateCommand() *cli.Command {
	return &cli.Command{
		Name:  "migrate",
		Usage: "bring the sync database's schema up to this version, with the sync process stopped",
		Description: "The daemon never migrates its own schema: a migration can take a while, and\n" +
			"one at start-up turns every restart into a schema change. Run this when\n" +
			"`ladulas status` says the sync process is blocked on a migration, and then\n" +
			"`ladulas child start sync`. It takes the daemon's locks, so it refuses while\n" +
			"the sync process is running; `ladulas child stop sync` stops it without\n" +
			"stopping ladulasd, which would seal the store.\n" +
			"An existing database is backed up first.\n\n" +
			"The first time, it also brings psync's configuration across from\n" +
			"psync's state directory — parent folders, rules, opt-outs and pauses,\n" +
			"not history — lists the machines psync was paired with so they can be\n" +
			"re-paired, and stops and disables psync.service and docat.service.\n" +
			"psync's own files are read and never changed.\n\n" +
			"Every time, it renames each parent folder's .psync directory to\n" +
			".ladulas-sync, where that has not been done.",
		Flags: append(locationFlags(), &cli.BoolFlag{
			Name:  "no-import",
			Usage: "do not import psync's configuration or disable the old units",
		}),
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
