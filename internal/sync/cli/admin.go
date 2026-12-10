package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"connectrpc.com/connect"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/urfave/cli/v3"
)

func auditCommand() *cli.Command {
	return &cli.Command{
		Name:  "audit",
		Usage: "show what admin peers did on this machine remotely, newest first",
		Flags: []cli.Flag{
			&cli.IntFlag{
				Name:  limitFlag,
				Usage: "how many entries to show",
				Value: 50,
			},
			&cli.BoolFlag{
				Name:  "follow",
				Usage: "keep showing entries as calls start and end, oldest first",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			c, err := clients(cmd)
			if err != nil {
				return err
			}

			w := cmd.Root().Writer

			if cmd.Bool("follow") {
				return followAudit(ctx, c.Admin.WatchAuditLog, w)
			}

			res, err := c.Admin.ListAuditLog(ctx, &localv1.ListAuditLogRequest{
				Limit: int32(cmd.Int(limitFlag)), //nolint:gosec // a page size
			})
			if err != nil {
				return fmt.Errorf("list audit log: %w", err)
			}

			return writeAudit(w, res.GetEntries())
		},
	}
}

type watchAudit func(
	context.Context, *localv1.WatchAuditLogRequest,
) (*connect.ServerStreamForClient[localv1.WatchAuditLogResponse], error)

func followAudit(ctx context.Context, watch watchAudit, w io.Writer) error {
	stream, err := watch(ctx, &localv1.WatchAuditLogRequest{})
	if err != nil {
		return fmt.Errorf("watch audit log: %w", err)
	}

	defer func() { _ = stream.Close() }()

	for stream.Receive() {
		for _, e := range stream.Msg().GetEntries() {
			_, err := io.WriteString(w, auditLine(e)+"\n")
			if err != nil {
				return fmt.Errorf("write output: %w", err)
			}
		}
	}

	err = stream.Err()
	if err != nil && ctx.Err() == nil {
		return fmt.Errorf("watch audit log: %w", err)
	}

	return nil
}

func auditLine(e *localv1.AuditEntry) string {
	code := e.GetCode()
	if code == "" {
		code = "started"
	}

	line := fmt.Sprintf("%s  %-18s %s  %s  %s",
		e.GetStarted().AsTime().Local().Format(time.DateTime),
		code, shortID(e.GetPeerId()), orDash(e.GetPeerName()), e.GetProcedure())

	if e.GetRequest() != "" && e.GetRequest() != "{}" {
		line += "  " + e.GetRequest()
	}

	if e.GetError() != "" {
		line += "  error: " + e.GetError()
	}

	return line
}

func writeAudit(w io.Writer, entries []*localv1.AuditEntry) error {
	if len(entries) == 0 {
		_, err := io.WriteString(w, "No remote admin calls.\n")
		if err != nil {
			return fmt.Errorf("write output: %w", err)
		}

		return nil
	}

	for _, e := range entries {
		_, err := io.WriteString(w, auditLine(e)+"\n")
		if err != nil {
			return fmt.Errorf("write output: %w", err)
		}
	}

	return nil
}

func conflictCommand() *cli.Command {
	return &cli.Command{
		Name:  "conflict",
		Usage: "list and resolve file sync conflicts",
		Commands: []*cli.Command{
			{
				Name:  listCommand,
				Usage: "list conflicts, oldest first",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "all", Usage: "include resolved conflicts"},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					c, err := clients(cmd)
					if err != nil {
						return err
					}

					res, err := c.Conflicts.ListConflicts(ctx, &localv1.ListConflictsRequest{
						IncludeResolved: cmd.Bool("all"),
					})
					if err != nil {
						return fmt.Errorf("list conflicts: %w", err)
					}

					return writeConflicts(cmd.Root().Writer, res.GetConflicts())
				},
			},
			{
				Name:      "resolve",
				Usage:     "resolve a conflict",
				ArgsUsage: idArgs,
				Description: "--keep current keeps the version in the tree and moves the loser to\n" +
					"the trash; loser puts the loser back and moves the current version to\n" +
					"the trash; both writes the loser next to the file for a manual merge.",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:     "keep",
						Usage:    "current, loser or both",
						Required: true,
					},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if cmd.Args().Len() != 1 {
						return errors.New("give the ID of one conflict")
					}

					var how localv1.ConflictResolution

					switch cmd.String("keep") {
					case "current":
						how = localv1.ConflictResolution_CONFLICT_RESOLUTION_KEEP_CURRENT
					case "loser":
						how = localv1.ConflictResolution_CONFLICT_RESOLUTION_RESTORE_LOSER
					case "both":
						how = localv1.ConflictResolution_CONFLICT_RESOLUTION_KEEP_BOTH
					default:
						return errors.New("--keep is current, loser or both")
					}

					c, err := clients(cmd)
					if err != nil {
						return err
					}

					res, err := c.Conflicts.ResolveConflict(ctx, &localv1.ResolveConflictRequest{
						Id: cmd.Args().First(), Resolution: how,
					})
					if err != nil {
						return fmt.Errorf("resolve conflict: %w", err)
					}

					msg := "Resolved.\n"
					if res.GetWritten() != "" {
						msg = fmt.Sprintf("Resolved; the loser is at %s.\n", res.GetWritten())
					}

					_, err = io.WriteString(cmd.Root().Writer, msg)
					if err != nil {
						return fmt.Errorf("write output: %w", err)
					}

					return nil
				},
			},
		},
	}
}

func writeConflicts(w io.Writer, list []*localv1.Conflict) error {
	if len(list) == 0 {
		_, err := io.WriteString(w, "No conflicts.\n")
		if err != nil {
			return fmt.Errorf("write output: %w", err)
		}

		return nil
	}

	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)

	_, _ = fmt.Fprintln(tw, "ID\tFOLDER\tPROJECT\tPATH\tREASON\tCREATED")

	for _, c := range list {
		reason := c.GetReason()
		if c.GetResolved() {
			reason += " (resolved)"
		}

		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			c.GetId(), c.GetFolderId(), c.GetProject(), c.GetPath(), reason,
			c.GetCreated().AsTime().Local().Format(time.DateTime))
	}

	err := tw.Flush()
	if err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	return nil
}
