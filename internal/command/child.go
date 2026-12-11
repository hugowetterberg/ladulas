package command

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"connectrpc.com/connect"
	"github.com/urfave/cli/v3"

	"github.com/hugowetterberg/ladulas/internal/child"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// childCommand is `ladulas child`: the processes ladulasd starts (decision
// BO), the sync process and the broker, listed, and stopped or started by
// hand.
func childCommand() *cli.Command {
	action := func(what ladulasv1.ChildAction, done string) func(context.Context, *cli.Command) error {
		return func(ctx context.Context, cmd *cli.Command) error {
			name := cmd.Args().First()
			if name == "" || cmd.Args().Len() > 1 {
				return cli.Exit("name one child: sync or broker", 2)
			}

			resp, err := controlClient(cmd).Control().ChildControl(ctx,
				connect.NewRequest(&ladulasv1.ChildControlRequest{Name: name, Action: what}))
			if err != nil {
				return fmt.Errorf("ask ladulasd: %w", err)
			}

			fmt.Printf("%s %s.\n", resp.Msg.GetChild().GetName(), done)

			return nil
		}
	}

	return &cli.Command{
		Name:  "child",
		Usage: "the sync process and the broker, which ladulasd starts: list, stop, start",
		Description: "ladulasd starts the sync process and the broker itself and starts them " +
			"again when they end. One that is blocked — a database to migrate, an old unit " +
			"still running — is not started again until somebody has done what it says and " +
			"runs `ladulas child start`. `stop` holds a child stopped without stopping " +
			"ladulasd, which would seal the store: `ladulasd sync migrate` wants the sync " +
			"process stopped.",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			live, err := fetchStatus(ctx, cmd)
			if err != nil {
				return fmt.Errorf("ask ladulasd: %w", err)
			}

			if len(live.GetChildren()) == 0 {
				fmt.Println("This instance starts no children; ladulasd does, and `ladulas agent` does not.")

				return nil
			}

			return printChildren(live.GetChildren(), true)
		},
		Commands: []*cli.Command{
			{
				Name:      "stop",
				Usage:     "stop a child and keep it stopped until it is started",
				ArgsUsage: "sync|broker",
				Action:    action(ladulasv1.ChildAction_CHILD_ACTION_STOP, "is stopping"),
			},
			{
				Name:      "start",
				Usage:     "start a stopped or blocked child, or restart a running one",
				ArgsUsage: "sync|broker",
				Action:    action(ladulasv1.ChildAction_CHILD_ACTION_START, "is starting"),
			},
			{
				Name:      "restart",
				Usage:     "the same as start",
				ArgsUsage: "sync|broker",
				Action:    action(ladulasv1.ChildAction_CHILD_ACTION_START, "is starting"),
			},
		},
	}
}

// printChildren is the children's lines in `ladulas status` and `ladulas
// child`: a table, and under it what each that is not running says.
func printChildren(children []*ladulasv1.ChildStatus, verbose bool) error {
	if len(children) == 0 {
		return nil
	}

	fmt.Println()

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)

	fmt.Fprintln(w, "  CHILD\tSTATE\tPID\tSINCE\tRESTARTS")

	for _, c := range children {
		pid := "-"
		if c.GetPid() != 0 {
			pid = fmt.Sprint(c.GetPid())
		}

		fmt.Fprintf(w, "  %s\t%s\t%s\t%s\t%d\n",
			c.GetName(), child.StateWord(c.GetState()), pid,
			c.GetSince().AsTime().Local().Format(time.DateTime), c.GetRestarts())
	}

	if err := w.Flush(); err != nil {
		return fmt.Errorf("write table: %w", err)
	}

	for _, c := range children {
		if c.GetReason() != "" && c.GetState() != ladulasv1.ChildState_CHILD_READY {
			fmt.Printf("  %s: %s\n", c.GetName(), c.GetReason())
		}

		if verbose && c.GetLastExit() != "" {
			fmt.Printf("  %s last ended: %s\n", c.GetName(), c.GetLastExit())
		}
	}

	return nil
}

// checkChildren is `ladulas doctor`'s finding for each child.
func checkChildren(live *ladulasv1.StatusResponse) []check {
	var checks []check

	for _, c := range live.GetChildren() {
		name := "Child " + c.GetName()
		found := child.StateWord(c.GetState())

		if c.GetReason() != "" {
			found += ": " + c.GetReason()
		}

		switch c.GetState() {
		case ladulasv1.ChildState_CHILD_READY:
			checks = append(checks, check{level: checkOK, name: name, found: found})
		case ladulasv1.ChildState_CHILD_WAITING, ladulasv1.ChildState_CHILD_STARTING:
			checks = append(checks, check{level: checkWarn, name: name, found: found})
		case ladulasv1.ChildState_CHILD_BLOCKED:
			checks = append(checks, check{
				level: checkProblem, name: name, found: found,
				remedy: []string{"ladulasd does not start it again by itself; once that is done, " +
					"`ladulas child start " + c.GetName() + "`."},
			})
		case ladulasv1.ChildState_CHILD_STOPPED:
			checks = append(checks, check{
				level: checkWarn, name: name, found: found,
				remedy: []string{"`ladulas child start " + c.GetName() + "` starts it."},
			})
		case ladulasv1.ChildState_CHILD_DEGRADED,
			ladulasv1.ChildState_CHILD_RESTARTING,
			ladulasv1.ChildState_CHILD_STATE_UNSPECIFIED:
			var remedy []string
			if c.GetLastExit() != "" {
				remedy = append(remedy, "Last ended: "+strings.TrimSpace(c.GetLastExit()))
			}

			remedy = append(remedy, "`journalctl --user -t ladulas-"+c.GetName()+"` has its log.")

			checks = append(checks, check{level: checkProblem, name: name, found: found, remedy: remedy})
		}
	}

	return checks
}

// oldUnits are the units ladulasd's children ran as before decision BO.
var oldUnits = []string{"ladulas-sync.service", "ladulas-broker.service"}

// checkOldUnits is `ladulas doctor`'s finding for unit files the children
// used to run as, left behind by an upgrade: harmless while disabled, and
// the reason a child is refused while enabled.
func checkOldUnits() *check {
	dir, err := os.UserConfigDir()
	if err != nil {
		return nil
	}

	var found []string

	// A drop-in directory is looked for as well: what it set — a log
	// level, a KUBECONFIG for the broker's commands — is not the children's
	// any more, which nothing else says.
	for _, unit := range oldUnits {
		for _, path := range []string{
			filepath.Join(dir, "systemd", "user", unit),
			filepath.Join(dir, "systemd", "user", unit+".d"),
		} {
			if _, err := os.Stat(path); err == nil {
				found = append(found, path)
			}
		}
	}

	if len(found) == 0 {
		return nil
	}

	return &check{
		level: checkWarn,
		name:  "Old units",
		found: strings.Join(found, ", ") + " left from before ladulasd started its own children",
		remedy: []string{
			"`systemctl --user disable --now " + strings.Join(oldUnits, " ") + "`, remove the files,",
			"and `systemctl --user daemon-reload` (docs/ops.md, \"Upgrading to one unit\").",
			"Move what a drop-in set into one for ladulas.service first: the children have its environment.",
		},
	}
}
