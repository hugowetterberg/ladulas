// Package cli is `ladulas sync`: the commands that talk to a running
// ladulas-sync. The daemon and its migration step are ladulas-sync's own
// command line, in internal/sync/service, so that the `ladulas` binary links
// none of the daemon.
//
// `ladulas --on <machine> sync …` runs a command on a paired trusted machine's
// sync instead of this one's, carried by this machine's ladulas-sync and
// ladulasd (decision BF's remote administration, as psync's --remote was).
package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/urfave/cli/v3"

	ladulasapi "github.com/hugowetterberg/ladulas/internal/localapi"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/identity"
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
	// socketFlag locates the sync daemon's local API. It is not --socket,
	// which is the root's agent socket in `ladulas`.
	socketFlag = "sync-socket"
	// onFlag is the root's --on: the machine to run the command on.
	onFlag = "on"
)

// Main runs `ladulas sync` as the tests do: args is a whole command line,
// with the program name first and the root's --on before `sync`.
func Main(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return MainWithInput(ctx, args, os.Stdin, stdout, stderr)
}

// MainWithInput is Main with standard input given explicitly.
func MainWithInput(
	ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer,
) int {
	root := &cli.Command{
		Name: "ladulas",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: onFlag},
		},
		Reader:    stdin,
		Writer:    stdout,
		ErrWriter: stderr,
		ExitErrHandler: func(context.Context, *cli.Command, error) {
			// Reported below.
		},
		Commands: []*cli.Command{Command()},
	}

	err := root.Run(ctx, args)
	if err == nil {
		return 0
	}

	_, _ = fmt.Fprintf(stderr, "ladulas sync: %v\n", err)

	return 1
}

// Command builds the `ladulas sync` command tree. It expects a root with an
// --on flag, as `ladulas` has; without one, every command runs here.
func Command() *cli.Command {
	return &cli.Command{
		Name:  "sync",
		Usage: "parent folders of projects, kept in sync between paired machines",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:    socketFlag,
				Usage:   "ladulas-sync's local API socket (default $XDG_RUNTIME_DIR/ladulas/sync.sock)",
				Sources: cli.EnvVars(ladulasapi.SyncSocketEnv),
			},
		},
		Commands: []*cli.Command{
			auditCommand(),
			conflictCommand(),
			folderCommand(),
			historyCommand(),
			infoCommand(),
			mcpCommand(),
			peerCommand(),
			projectCommand(),
			rulesCommand(),
			statusCommand(),
		},
	}
}

// socketPath is the local API socket the flags name, or the default.
func socketPath(cmd *cli.Command) string {
	if p := cmd.String(socketFlag); p != "" {
		return p
	}

	return ladulasapi.DefaultSyncSocketPath()
}

// onMachine is the root's --on, or "" where the root has none.
func onMachine(cmd *cli.Command) string {
	for _, f := range cmd.Root().Flags {
		if f.Names()[0] == onFlag {
			return cmd.Root().String(onFlag)
		}
	}

	return ""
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
