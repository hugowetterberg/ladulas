// Package cli is the psync command line: the daemon itself and the commands
// that talk to it.
//
// Flags that locate an instance (--state-dir, --config-dir, --socket) are
// global, and every flag has a PSYNC_* environment variable, so that a test
// or a second instance can be pointed elsewhere wholesale.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/config"
	"github.com/hugowetterberg/ladulas/internal/sync/daemon"
	"github.com/hugowetterberg/ladulas/internal/sync/db"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/gitsync"
	"github.com/hugowetterberg/ladulas/internal/sync/identity"
	"github.com/hugowetterberg/ladulas/internal/sync/logging"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/internal/sync/systemd"
	"github.com/hugowetterberg/ladulas/internal/sync/version"
	"github.com/urfave/cli/v3"
)

// Names shared by several commands.
const (
	// addCommand and listCommand name the subcommands that add to and
	// list a command group.
	addCommand  = "add"
	listCommand = "list"
	// idArgs is the usage of a command that takes one ID.
	idArgs = "<id>"
	// limitFlag caps how many entries a listing shows.
	limitFlag = "limit"
	// projectFlag names a project within --folder.
	projectFlag = "project"
)

// Main runs the command line and returns the process exit status.
func Main(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return MainWithInput(ctx, args, os.Stdin, stdout, stderr)
}

// MainWithInput is Main with standard input given explicitly. Commands
// that approve a peer confirm on stdin, and only if it is a terminal.
func MainWithInput(
	ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer,
) int {
	return run(ctx, Command(), args, stdin, stdout, stderr)
}

// ServiceMain is ladulas-sync's command line: the daemon and the migration
// step, and nothing that talks to a running daemon, which is `ladulas sync`'s.
func ServiceMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return run(ctx, ServiceCommand(), args, os.Stdin, stdout, stderr)
}

// ServiceCommand builds ladulas-sync's command tree.
func ServiceCommand() *cli.Command {
	daemon := daemonCommand()
	daemon.Name = "run"
	daemon.Aliases = []string{"daemon"}

	return &cli.Command{
		Name:    "ladulas-sync",
		Usage:   "Ladulås's sync process: parent folders of projects, kept in sync between paired machines",
		Version: version.Get(),
		Flags:   locationFlags(),
		ExitErrHandler: func(context.Context, *cli.Command, error) {
			// run reports errors and picks the exit status.
		},
		Commands: []*cli.Command{daemon, migrateCommand()},
	}
}

func run(
	ctx context.Context, cmd *cli.Command, args []string, stdin io.Reader, stdout, stderr io.Writer,
) int {
	cmd.Reader = stdin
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

// Command builds the psync command tree.
func Command() *cli.Command {
	return &cli.Command{
		Name:    "psync",
		Usage:   "sync parent folders of projects between machines",
		Version: version.Get(),
		Flags: append(locationFlags(),
			&cli.StringFlag{
				Name: "remote",
				Usage: "run the command on this peer (an ID prefix, as 'psync peer list' shows it) " +
					"instead of this machine; the peer must have granted this machine admin",
				Sources: cli.EnvVars("LADULAS_SYNC_REMOTE"),
			}),
		ExitErrHandler: func(context.Context, *cli.Command, error) {
			// Main reports errors and picks the exit status.
		},
		Commands: []*cli.Command{
			auditCommand(),
			conflictCommand(),
			daemonCommand(),
			migrateCommand(),
			folderCommand(),
			historyCommand(),
			infoCommand(),
			peerCommand(),
			projectCommand(),
			rulesCommand(),
			statusCommand(),
			systemdCommand(),
		},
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

func daemonCommand() *cli.Command {
	return &cli.Command{
		Name:  "daemon",
		Usage: "run the psync daemon",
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
				Name:    "mcp-addr",
				Usage:   "loopback address the MCP server binds",
				Value:   config.DefaultMCPAddr,
				Sources: cli.EnvVars(config.EnvMCPAddr),
			},
			&cli.StringFlag{
				Name:    "git",
				Usage:   "git binary used for syncing repositories",
				Value:   "git",
				Sources: cli.EnvVars("PSYNC_GIT"),
			},
			&cli.StringFlag{
				Name:    "log-format",
				Usage:   "auto, journal, text or json; auto uses the journal under systemd",
				Value:   string(logging.FormatAuto),
				Sources: cli.EnvVars("PSYNC_LOG_FORMAT"),
			},
			&cli.StringFlag{
				Name:    "log-level",
				Usage:   "debug, info, warn or error",
				Value:   "info",
				Sources: cli.EnvVars("PSYNC_LOG_LEVEL"),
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

	cfg.MCPAddr = cmd.String("mcp-addr")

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
		Config: cfg,
		Logger: logger,
		Route:  route,
		Self:   view.Self,
		Git:    gitsync.Options{Git: cmd.String("git")},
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
			"An existing database is backed up first.",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			cfg, err := resolveConfig(cmd)
			if err != nil {
				return err
			}

			res, err := daemon.Migrate(ctx, daemon.Options{Config: cfg})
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

			if err != nil {
				return fmt.Errorf("write output: %w", err)
			}

			return nil
		},
	}
}

func infoCommand() *cli.Command {
	return &cli.Command{
		Name:  "info",
		Usage: "show what the running daemon reports about itself",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			client, err := clients(cmd)
			if err != nil {
				return err
			}

			info, err := client.Daemon.GetInfo(ctx, &localv1.GetInfoRequest{})
			if err != nil {
				return fmt.Errorf("ask the daemon: %w", err)
			}

			w := cmd.Root().Writer

			_, err = fmt.Fprintf(w,
				"version:        %s\npid:            %d\nstate dir:      %s\nconfig dir:     %s\n"+
					"schema version: %s\nstarted:        %s\n"+
					"name:           %s\nfingerprint:    %s\npeer socket:    %s\nprotocol:       %s\n",
				info.GetVersion(), info.GetPid(), info.GetStateDir(),
				info.GetConfigDir(), info.GetSchemaVersion(),
				info.GetStarted().AsTime().Local().Format(time.RFC3339),
				info.GetName(), identity.Format(info.GetId()), info.GetPeerAddress(),
				protocolRange(info.GetProtocolMin(), info.GetProtocolMax()))
			if err != nil {
				return fmt.Errorf("write output: %w", err)
			}

			return nil
		},
	}
}

func systemdCommand() *cli.Command {
	return &cli.Command{
		Name:  "systemd",
		Usage: "systemd integration",
		Commands: []*cli.Command{
			{
				Name:  "unit",
				Usage: "print the systemd user unit for the daemon",
				Description: "Install it with:\n\n" +
					"   psync systemd unit > ~/.config/systemd/user/psync.service\n" +
					"   systemctl --user daemon-reload\n" +
					"   systemctl --user enable --now psync\n\n" +
					"Global location flags given to this command are written into the unit.\n" +
					"On a headless machine, run 'loginctl enable-linger' so the unit runs\n" +
					"without a login session.",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:  "exec",
						Usage: "path of the psync binary (default: this binary)",
					},
				},
				Action: func(_ context.Context, cmd *cli.Command) error {
					exe := cmd.String("exec")
					if exe == "" {
						p, err := os.Executable()
						if err != nil {
							return fmt.Errorf("find own executable: %w", err)
						}

						exe = p
					}

					cfg, err := resolveConfig(cmd)
					if err != nil {
						return err
					}

					var args []string

					for name, value := range map[string]string{
						"state-dir":  cfg.StateDir,
						"config-dir": cfg.ConfigDir,
						"socket":     cfg.SocketPath,
					} {
						if cmd.IsSet(name) {
							args = append(args, fmt.Sprintf("--%s=%s", name, value))
						}
					}

					slices.Sort(args)

					// Location flags are global, so they go before
					// the subcommand.
					return systemd.WriteUnit(cmd.Root().Writer, systemd.UnitOptions{
						Exec:       exe,
						GlobalArgs: args,
					})
				},
			},
		},
	}
}
