package command

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"text/tabwriter"

	"connectrpc.com/connect"
	"github.com/urfave/cli/v3"

	"github.com/hugowetterberg/ladulas/internal/broker"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/internal/mcpproxy"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// `ladulas mcp` (decision BG): docat's mcpserver and install. The shim is a
// stdio MCP server to the agent and forwards to the local broker, which runs
// the server or carries the session to the executing trusted machine.

// handshakeCacheFile is where the shims keep each server's last handshake,
// to answer the agent while no machine that runs the server can be reached.
const handshakeCacheFile = "mcp-handshake.json"

func mcpCommand() *cli.Command {
	return &cli.Command{
		Name:  "mcp",
		Usage: "proxy published MCP servers to an agent, deciding every call",
		Commands: []*cli.Command{
			mcpServeCommand("serve"),
			{
				Name:   "list",
				Usage:  "the MCP servers this machine's broker publishes",
				Action: runMCPList,
			},
			mcpInstallCommand("install"),
			{
				Name:      "login",
				Usage:     "authorize this machine against a published remote MCP server, in the browser here",
				ArgsUsage: "<server>",
				Description: "Runs the MCP authorization flow — dynamic client registration and " +
					"an authorization code with PKCE — for a \"type\": \"http\" server in this " +
					"machine's mcp.json, and keeps the token in the Ladulås store. The broker " +
					"refreshes it from there.",
				Action: runMCPLogin,
			},
		},
		Action: Usage,
	}
}

func mcpServeCommand(name string) *cli.Command {
	return &cli.Command{
		Name:      name,
		Usage:     "be a stdio MCP server for a published server, as an agent's MCP configuration starts it",
		ArgsUsage: "<server>",
		Description: "The server runs where it is published: on this machine when " +
			"its broker publishes it, otherwise on the executing trusted machine. " +
			"Every call that acts on something is decided there first. While no " +
			"such machine can be reached the handshake is answered from the last " +
			"one seen, and calls wait.",
		Action: runMCPServe,
	}
}

func runMCPServe(ctx context.Context, cmd *cli.Command) error {
	if cmd.Args().Len() != 1 {
		return errors.New("name one published server: ladulas mcp serve <server>")
	}

	server := cmd.Args().First()

	// Nothing but JSON-RPC may go to standard output, which is the agent's
	// end of the session.
	logger := log.New(os.Stderr, "ladulas mcp "+server+": ", 0)

	opts := []mcpproxy.ShimOption{
		mcpproxy.WithUpstream(mcpproxy.NewStreamUpstream(
			localapi.NewStreamingBrokerClient(cmd.String("broker-socket")).MCPSession)),
		mcpproxy.WithLogf(logger.Printf),
	}

	if dir, err := os.UserCacheDir(); err == nil {
		opts = append(opts, mcpproxy.WithCache(mcpproxy.NewFileCache(
			filepath.Join(dir, "ladulas", handshakeCacheFile))))
	}

	if err := mcpproxy.NewShim(server, opts...).Run(ctx); err != nil {
		return fmt.Errorf("serve %s: %w", server, err)
	}

	return nil
}

func publishedServers(ctx context.Context, cmd *cli.Command) ([]*ladulasv1.PublishedServer, string, error) {
	resp, err := localapi.NewBrokerClient(cmd.String("broker-socket")).PublishedCommands(ctx,
		connect.NewRequest(&ladulasv1.PublishedCommandsRequest{}))
	if err != nil {
		return nil, "", fmt.Errorf("list the published servers: %w", err)
	}

	return resp.Msg.GetServers(), filepath.Join(filepath.Dir(resp.Msg.GetPath()), "mcp.json"), nil
}

func runMCPList(ctx context.Context, cmd *cli.Command) error {
	servers, path, err := publishedServers(ctx, cmd)
	if err != nil {
		return err
	}

	if len(servers) == 0 {
		fmt.Printf("no MCP server is published here (%s)\n", path)

		return nil
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)

	_, _ = fmt.Fprintln(w, "NAME\tTYPE\tREAD-ONLY")

	for _, s := range servers {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%v\n", s.GetName(), s.GetType(), s.GetReadOnly())
	}

	return w.Flush()
}

func mcpInstallCommand(name string) *cli.Command {
	return &cli.Command{
		Name:      name,
		Usage:     "register the shims with Claude Code, through `claude mcp add-json`",
		ArgsUsage: "[server...]",
		Description: "Without names, every server this machine's broker publishes. " +
			"An agent machine publishes nothing itself, so there the servers are " +
			"named: the ones the trusted machine publishes.",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "scope", Value: "user", Usage: "Claude Code's scope: user, project or local"},
			&cli.BoolFlag{Name: "print", Usage: "print the claude commands rather than running them"},
		},
		Action: runMCPInstall,
	}
}

func runMCPInstall(ctx context.Context, cmd *cli.Command) error {
	names := cmd.Args().Slice()

	if len(names) == 0 {
		servers, path, err := publishedServers(ctx, cmd)
		if err != nil {
			return err
		}

		for _, s := range servers {
			names = append(names, s.GetName())
		}

		if len(names) == 0 {
			return fmt.Errorf("no MCP server is published here (%s): name the ones to install", path)
		}
	}

	for _, server := range names {
		entry, err := json.Marshal(map[string]any{
			"type":    "stdio",
			"command": "ladulas",
			"args":    []string{"mcp", "serve", server},
		})
		if err != nil {
			return fmt.Errorf("describe %s: %w", server, err)
		}

		args := []string{"mcp", "add-json", server, string(entry), "--scope", cmd.String("scope")}

		if cmd.Bool("print") {
			fmt.Printf("claude mcp add-json %s '%s' --scope %s\n", server, entry, cmd.String("scope"))

			continue
		}

		claude := exec.CommandContext(ctx, "claude", args...)
		claude.Stdout = os.Stdout
		claude.Stderr = os.Stderr

		if err := claude.Run(); err != nil {
			return fmt.Errorf("register %s with claude: %w", server, err)
		}
	}

	return nil
}

func runMCPLogin(ctx context.Context, cmd *cli.Command) error {
	if cmd.Args().Len() != 1 {
		return errors.New("name one published server: ladulas mcp login <server>")
	}

	server := cmd.Args().First()
	path := filepath.Join(ConfigFromFlags(cmd).BrokerConfigDir(), broker.ServersFile)

	file, err := broker.ReadServerFile(path)
	if err != nil {
		return err
	}

	entry, ok := file.MCPServers[server]
	if !ok {
		return fmt.Errorf("%q is not in %s", server, path)
	}

	return broker.Login(ctx, server, entry, broker.ControlTokens{Control: controlClient(cmd).Control()},
		log.New(os.Stderr, "", 0).Printf)
}
