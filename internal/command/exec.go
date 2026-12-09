package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"connectrpc.com/connect"
	"github.com/urfave/cli/v3"
	"golang.org/x/term"

	"github.com/hugowetterberg/ladulas/internal/broker"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// `ladulas exec` and `ladulas commands` (decision BD): docat's exec and its
// published commands, run by ladulas-broker.

func brokerFlag() cli.Flag {
	return &cli.StringFlag{
		Name:    "broker-socket",
		Usage:   "where ladulas-broker listens",
		Sources: cli.EnvVars(localapi.BrokerSocketEnv),
	}
}

func execCommand() *cli.Command {
	first := 1

	return &cli.Command{
		Name:      "exec",
		Usage:     "run a published command, such as gh, where the credentials are, and stream its output",
		ArgsUsage: "<command> [args...]",
		Description: "The command is decided first — a tool rule or a person — " +
			"and runs as the operator on the machine that publishes it. Output " +
			"streams back as it is produced and the exit status is the command's. " +
			"Flags after the command name are the command's own. Piped standard " +
			"input is sent along, up to 1 MiB; a terminal is never read.",
		StopOnNthArg: &first,
		Flags: []cli.Flag{
			brokerFlag(),
			&cli.StringFlag{
				Name: "cwd",
				Usage: "the directory to run in, on the executing machine; refused " +
					"outside the command's cwd_allow. Without it the directory this " +
					"was run from is offered, and the command's default used if it " +
					"is not allowed",
			},
		},
		Action: runExec,
	}
}

func runExec(ctx context.Context, cmd *cli.Command) error {
	args := cmd.Args().Slice()
	if len(args) == 0 {
		return errors.New("name a published command: ladulas exec <command> [args...]")
	}

	req := &ladulasv1.ExecRequest{
		Command: args[0],
		Argv:    args[1:],
		Cwd:     cmd.String("cwd"),
	}

	if req.Cwd == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("find the working directory: %w", err)
		}

		req.Cwd = homeRelative(cwd)
		req.CwdImplicit = true
	}

	stdin, err := readPipedStdin()
	if err != nil {
		return err
	}

	req.Stdin = stdin

	stream, err := localapi.NewBrokerClient(cmd.String("broker-socket")).Exec(ctx, connect.NewRequest(req))
	if err != nil {
		return fmt.Errorf("exec %s: %w", args[0], err)
	}

	defer func() { _ = stream.Close() }()

	for stream.Receive() {
		switch ev := stream.Msg().GetEvent().(type) {
		case *ladulasv1.ExecResponse_Decision:
			if ev.Decision.GetDecision() != ladulasv1.Decision_DECISION_APPROVE {
				return cli.Exit("ladulas: "+args[0]+" was refused: "+refusalReason(ev.Decision), 1)
			}
		case *ladulasv1.ExecResponse_Output:
			out := os.Stdout
			if ev.Output.GetStream() == ladulasv1.ExecOutput_STREAM_STDERR {
				out = os.Stderr
			}

			if _, err := out.Write(ev.Output.GetData()); err != nil {
				return fmt.Errorf("write the output: %w", err)
			}
		case *ladulasv1.ExecResponse_Exit:
			return execExit(args[0], ev.Exit)
		}
	}

	if err := stream.Err(); err != nil {
		return fmt.Errorf("exec %s: %w", args[0], err)
	}

	return fmt.Errorf("exec %s: the broker ended the run without an exit", args[0])
}

// execExit is the command's own status, and a line of ours on standard error
// when the run did not finish or its output was cut, so that a script never
// reads a partial answer as the whole one.
func execExit(command string, exit *ladulasv1.ExecExit) error {
	code := int(exit.GetExitCode())

	if exit.GetError() != "" {
		fmt.Fprintf(os.Stderr, "ladulas: %s\n", exit.GetError())

		if code == 0 {
			code = 1
		}
	}

	if exit.GetTruncated() {
		fmt.Fprintf(os.Stderr, "ladulas: the output of %s was cut at the published limit\n", command)

		if code == 0 {
			code = 1
		}
	}

	if code < 0 {
		code = 1
	}

	if code == 0 {
		return nil
	}

	return cli.Exit("", code)
}

func refusalReason(d *ladulasv1.ExecDecision) string {
	if d.GetReason() != "" {
		return d.GetReason()
	}

	return strings.ToLower(strings.TrimPrefix(d.GetSource().String(), "DECISION_SOURCE_"))
}

// readPipedStdin reads standard input when it is not a terminal, up to the
// broker's limit.
func readPipedStdin() ([]byte, error) {
	fd := int(os.Stdin.Fd()) //nolint:gosec // a file descriptor fits an int.

	if term.IsTerminal(fd) {
		return nil, nil
	}

	info, err := os.Stdin.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice != 0 {
		return nil, nil //nolint:nilerr // no readable standard input is none.
	}

	data, err := io.ReadAll(io.LimitReader(os.Stdin, broker.MaxStdin+1))
	if err != nil {
		return nil, fmt.Errorf("read standard input: %w", err)
	}

	if len(data) > broker.MaxStdin {
		return nil, fmt.Errorf("standard input is over %d bytes", broker.MaxStdin)
	}

	return data, nil
}

// homeRelative writes a directory under the home directory as ~/…, which the
// executing machine expands against its own home.
func homeRelative(dir string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return dir
	}

	rel, err := filepath.Rel(home, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return dir
	}

	if rel == "." {
		return "~"
	}

	return "~/" + rel
}

func commandsCommand() *cli.Command {
	return &cli.Command{
		Name:  "commands",
		Usage: "the commands this machine publishes for `ladulas exec`",
		Commands: []*cli.Command{
			{
				Name:   "list",
				Usage:  "list the published commands",
				Flags:  []cli.Flag{brokerFlag()},
				Action: runCommandsList,
			},
			{
				Name:      "publish",
				Usage:     "publish a command, or change one",
				ArgsUsage: "<name>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "description", Usage: "what the command is for"},
					&cli.StringSliceFlag{Name: "cwd-allow", Usage: "a directory it may run under (repeatable)"},
					&cli.StringFlag{Name: "cwd-default", Usage: "where it runs when no directory is asked for"},
					&cli.DurationFlag{Name: "timeout", Usage: "how long a run may take"},
					&cli.IntFlag{Name: "max-output-bytes", Usage: "the cap on each output stream"},
				},
				Action: runCommandsPublish,
			},
			{
				Name:      "unpublish",
				Usage:     "stop publishing a command",
				ArgsUsage: "<name>",
				Action:    runCommandsUnpublish,
			},
		},
	}
}

func commandsPath(cmd *cli.Command) string {
	return filepath.Join(ConfigFromFlags(cmd).BrokerConfigDir(), broker.CommandsFile)
}

func runCommandsList(ctx context.Context, cmd *cli.Command) error {
	resp, err := localapi.NewBrokerClient(cmd.String("broker-socket")).PublishedCommands(ctx,
		connect.NewRequest(&ladulasv1.PublishedCommandsRequest{}))
	if err != nil {
		return fmt.Errorf("list the published commands: %w", err)
	}

	if len(resp.Msg.GetCommands()) == 0 {
		fmt.Printf("nothing is published (%s)\n", resp.Msg.GetPath())

		return nil
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)

	_, _ = fmt.Fprintln(w, "NAME\tCWD ALLOW\tDEFAULT\tDESCRIPTION")

	for _, c := range resp.Msg.GetCommands() {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", c.GetName(),
			strings.Join(c.GetCwdAllow(), ","), c.GetCwdDefault(), c.GetDescription())
	}

	return w.Flush()
}

func runCommandsPublish(_ context.Context, cmd *cli.Command) error {
	name, err := oneArg(cmd, "ladulas commands publish <name>")
	if err != nil {
		return err
	}

	path := commandsPath(cmd)

	file, err := broker.ReadCommandFile(path)
	if err != nil {
		return err
	}

	c := file.Commands[name]

	if cmd.IsSet("description") {
		c.Description = cmd.String("description")
	}

	if cmd.IsSet("cwd-allow") {
		c.CwdAllow = cmd.StringSlice("cwd-allow")
	}

	if cmd.IsSet("cwd-default") {
		c.CwdDefault = cmd.String("cwd-default")
	}

	if cmd.IsSet("timeout") {
		c.Timeout = broker.Duration(cmd.Duration("timeout"))
	}

	if cmd.IsSet("max-output-bytes") {
		c.MaxOutputBytes = cmd.Int("max-output-bytes")
	}

	file.Commands[name] = c

	if err := broker.WriteCommandFile(path, file); err != nil {
		return err
	}

	fmt.Fprintf(os.Stderr, "published %s in %s\n", name, path)

	return nil
}

func runCommandsUnpublish(_ context.Context, cmd *cli.Command) error {
	name, err := oneArg(cmd, "ladulas commands unpublish <name>")
	if err != nil {
		return err
	}

	path := commandsPath(cmd)

	file, err := broker.ReadCommandFile(path)
	if err != nil {
		return err
	}

	if _, ok := file.Commands[name]; !ok {
		return fmt.Errorf("%s is not published", name)
	}

	delete(file.Commands, name)

	return broker.WriteCommandFile(path, file)
}
