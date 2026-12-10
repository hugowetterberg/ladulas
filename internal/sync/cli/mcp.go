package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/urfave/cli/v3"

	ladulasapi "github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/internal/sync/mcpserver"
)

// mcpServerName is what the shim is registered as with Claude Code. psync's
// was "psync"; there is no alias, so an installation re-registers.
const mcpServerName = "ladulas-sync"

func mcpCommand() *cli.Command {
	return &cli.Command{
		Name:  "mcp",
		Usage: "serve sync's MCP tools on standard input and output, for an agent",
		Description: "The tools are ladulas-sync's, served on its MCP socket, which only this\n" +
			"user can open; this is the stdio shim an agent runs to reach them, as\n" +
			"`ladulas mcp serve` is for published servers. Register it once with\n" +
			"`ladulas sync mcp install`.",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:    "sync-mcp-socket",
				Usage:   "ladulas-sync's MCP socket (default beside its local API socket)",
				Sources: cli.EnvVars(ladulasapi.SyncMCPSocketEnv),
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if onMachine(cmd) != "" {
				return errors.New("the MCP tools are this machine's; --on does not apply")
			}

			socket := cmd.String("sync-mcp-socket")
			if socket == "" {
				socket = ladulasapi.DefaultSyncMCPSocketPath()
			}

			var in io.ReadCloser = os.Stdin

			if r, ok := cmd.Root().Reader.(io.ReadCloser); ok && cmd.Root().Reader != nil {
				in = r
			}

			return mcpserver.Shim(ctx, socket, in, nopCloser{cmd.Root().Writer}) //nolint:wrapcheck // says what failed
		},
		Commands: []*cli.Command{
			{
				Name:  "install",
				Usage: "register the shim with Claude Code, through `claude mcp add-json`",
				Description: "psync's tools were an HTTP server on loopback; registering this\n" +
					"replaces that entry, which can be removed with `claude mcp remove psync`.",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "scope", Value: "user", Usage: "Claude Code's scope: user, project or local"},
					&cli.BoolFlag{Name: "print", Usage: "print the claude command rather than running it"},
				},
				Action: runMCPInstall,
			},
		},
	}
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error {
	return nil
}

func runMCPInstall(ctx context.Context, cmd *cli.Command) error {
	entry, err := json.Marshal(map[string]any{
		"type":    "stdio",
		"command": "ladulas",
		"args":    []string{"sync", "mcp"},
	})
	if err != nil {
		return fmt.Errorf("describe the shim: %w", err)
	}

	scope := cmd.String("scope")

	if cmd.Bool("print") {
		_, err := fmt.Fprintf(cmd.Root().Writer, "claude mcp add-json %s '%s' --scope %s\n",
			mcpServerName, entry, scope)
		if err != nil {
			return fmt.Errorf("write output: %w", err)
		}

		return nil
	}

	claude := exec.CommandContext(ctx, "claude", "mcp", "add-json", mcpServerName, string(entry),
		"--scope", scope)
	claude.Stdout = cmd.Root().Writer
	claude.Stderr = cmd.Root().ErrWriter

	err = claude.Run()
	if err != nil {
		return fmt.Errorf("register %s with claude: %w", mcpServerName, err)
	}

	return nil
}
