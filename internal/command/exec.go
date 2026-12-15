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
	"time"

	"connectrpc.com/connect"
	"github.com/urfave/cli/v3"
	"golang.org/x/term"

	"github.com/hugowetterberg/ladulas/internal/broker"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	syncapp "github.com/hugowetterberg/ladulas/internal/sync/app"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// `ladulas exec` and `ladulas commands` (decision BD): docat's exec and its
// published commands, run by the broker ladulasd starts (decision BO).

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

// projectLookup bounds asking ladulas-sync for the project: a sync process
// that is slow or absent leaves the request with its path alone.
const projectLookup = 2 * time.Second

// projectOf is the synced project dir is in here, or nil.
func projectOf(ctx context.Context, socket, dir string) *ladulasv1.SyncedProject {
	ctx, cancel := context.WithTimeout(ctx, projectLookup)
	defer cancel()

	project, ok, err := syncapp.ProjectOf(ctx, syncapp.NewBackend(socket), dir)
	if err != nil || !ok {
		return nil
	}

	return project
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
		// The directory is also offered as the synced project it is in,
		// which the executing machine places on its own copy (decision BK).
		req.Project = projectOf(ctx, localapi.DefaultSyncSocketPath(), cwd)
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
	msg, err := published(ctx, cmd, func(r *ladulasv1.PublishedCommandsResponse) bool {
		return len(r.GetCommands()) > 0
	})
	if err != nil {
		return err
	}

	if len(msg.GetCommands()) == 0 {
		fmt.Printf("nothing is published (%s)\n", where(msg, filepath.Base(msg.GetPath())))

		return nil
	}

	if msg.GetExecutor() != "" {
		fmt.Printf("published by %s (%s)\n", msg.GetExecutor(), where(msg, filepath.Base(msg.GetPath())))
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)

	_, _ = fmt.Fprintln(w, "NAME\tCWD ALLOW\tDEFAULT\tDESCRIPTION")

	for _, c := range msg.GetCommands() {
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

func holdersCommand() *cli.Command {
	return &cli.Command{
		Name:  "holders",
		Usage: "which trusted machine runs and resolves for this one, and moving it",
		Description: "On an agent machine: the trusted machines that approve for it, " +
			"best first — the pinned one, then the ones somebody is at, then the " +
			"rest that are up. On a trusted machine, `take` claims execution on " +
			"every agent machine that asks this one, which is docat's take-over.",
		Action: runHoldersList,
		Commands: []*cli.Command{
			{Name: "list", Usage: "the order a request would try", Action: runHoldersList},
			{
				Name:      "pin",
				Usage:     "execute on this trusted machine until unpinned",
				ArgsUsage: "<name or fingerprint>",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					name, err := oneArg(cmd, "ladulas holders pin <name>")
					if err != nil {
						return err
					}

					return pinHolder(ctx, cmd, name)
				},
			},
			{
				Name:  "unpin",
				Usage: "let presence choose again",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return pinHolder(ctx, cmd, "")
				},
			},
			{
				Name:   "take",
				Usage:  "on a trusted machine: execute for every agent machine that asks this one",
				Action: func(ctx context.Context, cmd *cli.Command) error { return takeExecution(ctx, cmd, true) },
			},
			{
				Name:   "release",
				Usage:  "on a trusted machine: hand the choice back to presence",
				Action: func(ctx context.Context, cmd *cli.Command) error { return takeExecution(ctx, cmd, false) },
			},
		},
	}
}

func printHolders(resp *ladulasv1.ExecutingHoldersResponse) error {
	if len(resp.GetHolders()) == 0 {
		fmt.Println("no trusted machine approves for this one")

		return nil
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)

	_, _ = fmt.Fprintln(w, "NAME\tUP\tATTENDED\tPINNED")

	for _, h := range resp.GetHolders() {
		pinned := ""
		if h.GetFingerprint() == resp.GetPinned() {
			pinned = "pinned"
		}

		_, _ = fmt.Fprintf(w, "%s\t%v\t%v\t%s\n", h.GetName(), h.GetOnline(), h.GetAttended(), pinned)
	}

	return w.Flush()
}

func runHoldersList(ctx context.Context, cmd *cli.Command) error {
	resp, err := controlClient(cmd).Control().ExecutingHolders(ctx,
		connect.NewRequest(&ladulasv1.ExecutingHoldersRequest{}))
	if err != nil {
		return fmt.Errorf("list the trusted machines: %w", err)
	}

	return printHolders(resp.Msg)
}

func pinHolder(ctx context.Context, cmd *cli.Command, name string) error {
	resp, err := controlClient(cmd).Control().PinExecutingHolder(ctx,
		connect.NewRequest(&ladulasv1.PinExecutingHolderRequest{Holder: name}))
	if err != nil {
		return fmt.Errorf("pin: %w", err)
	}

	return printHolders(resp.Msg)
}

func takeExecution(ctx context.Context, cmd *cli.Command, claim bool) error {
	resp, err := controlClient(cmd).Control().TakeExecution(ctx,
		connect.NewRequest(&ladulasv1.TakeExecutionRequest{Claim: claim}))
	if err != nil {
		return fmt.Errorf("tell the agent machines: %w", err)
	}

	for _, name := range resp.Msg.GetTold() {
		fmt.Printf("told %s\n", name)
	}

	for _, name := range resp.Msg.GetUnreachable() {
		fmt.Printf("could not reach %s\n", name)
	}

	return nil
}
