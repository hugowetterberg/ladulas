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
	"strings"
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
				Usage:  "the MCP servers this machine can use: its broker's, or a trusted machine's (--on, or by default on an agent machine)",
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

// published is what this machine can ask for: what its own broker
// publishes, or a trusted machine's list when --on names one, or when this
// machine publishes nothing of what has is looking for — an agent machine
// publishes nothing, and its servers and commands are the executing trusted
// machine's. It used to read only the local broker, so on an agent machine
// `mcp list` said nothing was published and `mcp install` refused, and
// `--on guppy` was ignored and gave the same empty answer under a path that
// reads the same on both machines.
func published(
	ctx context.Context, cmd *cli.Command, has func(*ladulasv1.PublishedCommandsResponse) bool,
) (*ladulasv1.PublishedCommandsResponse, error) {
	if on := cmd.String("on"); on != "" {
		return remotePublished(ctx, cmd, on)
	}

	resp, err := localapi.NewBrokerClient(cmd.String("broker-socket")).PublishedCommands(ctx,
		connect.NewRequest(&ladulasv1.PublishedCommandsRequest{}))
	if err != nil {
		return nil, fmt.Errorf("list what is published here: %w", err)
	}

	if has(resp.Msg) {
		return resp.Msg, nil
	}

	remote, err := remotePublished(ctx, cmd, "")
	if err != nil {
		// Said whatever the reason: a sealed store and nobody up both
		// answer FailedPrecondition, and keeping quiet about either is the
		// empty answer this replaced.
		fmt.Fprintf(os.Stderr, "ladulas: nothing is published here, and no trusted machine could be asked: %v\n", err)

		return resp.Msg, nil
	}

	return remote, nil
}

// remotePublished asks a trusted machine, by name or fingerprint, or the
// executing one when holder is empty.
func remotePublished(ctx context.Context, cmd *cli.Command, holder string) (*ladulasv1.PublishedCommandsResponse, error) {
	resp, err := localapi.NewClient(cmd.String("control-socket")).Control().RemotePublishedCommands(ctx,
		connect.NewRequest(&ladulasv1.RemotePublishedCommandsRequest{Holder: holder}))
	if err != nil {
		return nil, fmt.Errorf("ask a trusted machine what it publishes: %w", err)
	}

	return resp.Msg, nil
}

// where says where a list came from: a path here, or a path on a trusted
// machine.
func where(resp *ladulasv1.PublishedCommandsResponse, file string) string {
	path := filepath.Join(filepath.Dir(resp.GetPath()), file)
	if resp.GetExecutor() != "" {
		return path + " on " + resp.GetExecutor()
	}

	return path
}

func hasServers(resp *ladulasv1.PublishedCommandsResponse) bool {
	return len(resp.GetServers()) > 0
}

func runMCPList(ctx context.Context, cmd *cli.Command) error {
	resp, err := published(ctx, cmd, hasServers)
	if err != nil {
		return err
	}

	servers := resp.GetServers()

	if len(servers) == 0 {
		fmt.Printf("no MCP server is published (%s)\n", where(resp, "mcp.json"))

		return nil
	}

	if resp.GetExecutor() != "" {
		fmt.Printf("published by %s (%s)\n", resp.GetExecutor(), where(resp, "mcp.json"))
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
		Description: "Without names, every server this machine's broker publishes, " +
			"or, on an agent machine, which publishes nothing itself, every server " +
			"the executing trusted machine publishes. --on names the trusted machine " +
			"to ask instead.",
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
		resp, err := published(ctx, cmd, hasServers)
		if err != nil {
			return err
		}

		for _, s := range resp.GetServers() {
			names = append(names, s.GetName())
		}

		if len(names) == 0 {
			return fmt.Errorf("no MCP server is published (%s): name the ones to install", where(resp, "mcp.json"))
		}
	}

	scope := cmd.String("scope")

	var failed []string

	for _, server := range names {
		entry, err := json.Marshal(map[string]any{
			"type":    "stdio",
			"command": "ladulas",
			"args":    []string{"mcp", "serve", server},
		})
		if err != nil {
			return fmt.Errorf("describe %s: %w", server, err)
		}

		if cmd.Bool("print") {
			fmt.Printf("claude mcp add-json %s '%s' --scope %s\n", server, entry, scope)

			continue
		}

		if err := registerMCP(ctx, server, string(entry), scope); err != nil {
			fmt.Fprintf(os.Stderr, "ladulas: %v\n", err)

			failed = append(failed, server)
		}
	}

	if len(failed) > 0 {
		return fmt.Errorf("%d of %d not registered: %s",
			len(failed), len(names), strings.Join(failed, ", "))
	}

	return nil
}

// registerMCP adds a server to Claude Code's configuration, and replaces
// it when one by that name is already there in the same scope.
//
// `claude mcp add-json` refuses a name that exists, which made install fail
// on every server registered before — the docat entries it is there to
// replace among them — so a second run of install was an error rather than
// a no-op. Replacing is remove and add again: there is no update verb.
func registerMCP(ctx context.Context, server, entry, scope string) error {
	out, err := runClaude(ctx, "mcp", "add-json", server, entry, "--scope", scope)
	if err == nil {
		fmt.Printf("registered %s (%s config)\n", server, scope)

		return nil
	}

	if !strings.Contains(out, "already exists") {
		return fmt.Errorf("register %s with claude: %w: %s", server, err, strings.TrimSpace(out))
	}

	if out, err := runClaude(ctx, "mcp", "remove", server, "--scope", scope); err != nil {
		return fmt.Errorf("replace %s: remove the old entry: %w: %s", server, err, strings.TrimSpace(out))
	}

	if out, err := runClaude(ctx, "mcp", "add-json", server, entry, "--scope", scope); err != nil {
		return fmt.Errorf("replace %s: the old entry is removed and the new one was refused: %w: %s",
			server, err, strings.TrimSpace(out))
	}

	fmt.Printf("replaced %s (%s config)\n", server, scope)

	return nil
}

// runClaude runs the claude CLI and returns what it said, standard output and
// error together, since it reports refusals on either.
func runClaude(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "claude", args...).CombinedOutput()

	return string(out), err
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
