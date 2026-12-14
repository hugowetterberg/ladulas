package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/localapi"
	"github.com/urfave/cli/v3"
)

func folderCommand() *cli.Command {
	return &cli.Command{
		Name:  "folder",
		Usage: "add and join parent folders",
		Description: "A parent folder is a directory whose immediate subdirectories are\n" +
			"projects. 'ladulas sync folder add <path>' makes a new one and prints its ID;\n" +
			"on the other machines, 'ladulas sync folder join <id> <path>' makes the\n" +
			"directory there the same folder. 'ladulas sync folder share' does that from\n" +
			"here: an agent machine joins at once, a trusted machine is invited.",
		Commands: append([]*cli.Command{
			folderAddCommand(),
			folderJoinCommand(),
			folderListCommand(),
		}, folderSharingCommands()...),
	}
}

func folderAddCommand() *cli.Command {
	return &cli.Command{
		Name:      addCommand,
		Usage:     "make a directory a new parent folder",
		ArgsUsage: "<path>",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			p, err := onePath(cmd)
			if err != nil {
				return err
			}

			c, err := clients(cmd)
			if err != nil {
				return err
			}

			res, err := c.Folders.AddFolder(ctx, &localv1.AddFolderRequest{Path: p})
			if err != nil {
				return fmt.Errorf("add folder: %w", err)
			}

			f := res.GetFolder()
			_, _ = fmt.Fprintf(cmd.Root().Writer,
				"Added %s as parent folder %s.\nOn the other machines: ladulas sync folder join %s <path>\n",
				f.GetPath(), f.GetFolderId(), f.GetFolderId())

			return nil
		},
	}
}

func folderJoinCommand() *cli.Command {
	return &cli.Command{
		Name:      "join",
		Usage:     "make a directory this machine's copy of an existing parent folder",
		ArgsUsage: "<folder ID> <path>",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 2 {
				return errors.New("usage: ladulas sync folder join <folder ID> <path>")
			}

			// A path under "~/" is the home of the machine that joins,
			// which with --on is not this one.
			p := cmd.Args().Get(1)
			if !strings.HasPrefix(p, "~/") {
				abs, err := filepath.Abs(p)
				if err != nil {
					return fmt.Errorf("resolve path: %w", err)
				}

				p = abs
			}

			c, err := clients(cmd)
			if err != nil {
				return err
			}

			res, err := c.Folders.JoinFolder(ctx, &localv1.JoinFolderRequest{
				FolderId: cmd.Args().Get(0), Path: p,
			})
			if err != nil {
				return fmt.Errorf("join folder: %w", err)
			}

			f := res.GetFolder()
			_, _ = fmt.Fprintf(cmd.Root().Writer, "Joined parent folder %s at %s.\n",
				f.GetFolderId(), f.GetPath())

			return nil
		},
	}
}

func folderListCommand() *cli.Command {
	return &cli.Command{
		Name:  listCommand,
		Usage: "list parent folders",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			c, err := clients(cmd)
			if err != nil {
				return err
			}

			res, err := c.Folders.ListFolders(ctx, &localv1.ListFoldersRequest{})
			if err != nil {
				return fmt.Errorf("list folders: %w", err)
			}

			if len(res.GetFolders()) == 0 {
				_, _ = fmt.Fprintln(cmd.Root().Writer, "No parent folders.")
			}

			for _, f := range res.GetFolders() {
				_, _ = fmt.Fprintf(cmd.Root().Writer, "%s  %s\n", f.GetFolderId(), f.GetPath())
			}

			return nil
		},
	}
}

func onePath(cmd *cli.Command) (string, error) {
	if cmd.Args().Len() != 1 {
		return "", fmt.Errorf("usage: %s <path>", cmd.FullName())
	}

	p, err := filepath.Abs(cmd.Args().First())
	if err != nil {
		return "", fmt.Errorf("resolve path: %w", err)
	}

	return p, nil
}

func projectCommand() *cli.Command {
	return &cli.Command{
		Name:  "project",
		Usage: "pause projects, or opt out of them and back in",
		Description: "Pausing stops syncing a project on this machine and keeps its copy; the\n" +
			"other machines keep theirs and catch up when it resumes. Edits made to the\n" +
			"same file on both sides meanwhile become conflicts.\n\n" +
			"Opting out moves the local copy of a project to the trash as a unit and\n" +
			"stops syncing it; the other machines keep theirs. Opting back in within\n" +
			"30 days restores it from the trash and merges it with the peers' copies.",
		Commands: []*cli.Command{
			{
				Name:      "pause",
				Usage:     "stop syncing a project on this machine, keeping its copy",
				ArgsUsage: projectArgs,
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return pauseProject(ctx, cmd, true)
				},
			},
			{
				Name:      "resume",
				Usage:     "sync a paused project again",
				ArgsUsage: projectArgs,
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return pauseProject(ctx, cmd, false)
				},
			},
			{
				Name:      "opt-out",
				Usage:     "stop storing and serving a project",
				ArgsUsage: projectArgs,
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return optProject(ctx, cmd, true)
				},
			},
			{
				Name:      "opt-in",
				Usage:     "take part in a project again",
				ArgsUsage: projectArgs,
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return optProject(ctx, cmd, false)
				},
			},
		},
	}
}

// projectArgs is the arguments of every project subcommand.
const projectArgs = "<folder ID or path> <project>"

// projectAction runs a project subcommand: it resolves the folder and
// hands do the clients, the folder ID and the project, then prints what
// do reports.
func projectAction(
	ctx context.Context, cmd *cli.Command,
	do func(c localapi.Clients, folder, project string) (string, error),
) error {
	if cmd.Args().Len() != 2 {
		return fmt.Errorf("usage: %s %s", cmd.FullName(), projectArgs)
	}

	c, err := clients(cmd)
	if err != nil {
		return err
	}

	folder, err := resolveFolder(ctx, c, cmd.Args().Get(0))
	if err != nil {
		return err
	}

	msg, err := do(c, folder, cmd.Args().Get(1))
	if err != nil {
		return err
	}

	_, _ = fmt.Fprintln(cmd.Root().Writer, msg)

	return nil
}

func optProject(ctx context.Context, cmd *cli.Command, out bool) error {
	return projectAction(ctx, cmd, func(c localapi.Clients, folder, project string) (string, error) {
		if out {
			_, err := c.Folders.OptOutProject(ctx, &localv1.OptOutProjectRequest{
				FolderId: folder, Project: project,
			})
			if err != nil {
				return "", fmt.Errorf("opt out: %w", err)
			}

			return fmt.Sprintf("Opted out of %s; the local copy is in the trash for 30 days.", project), nil
		}

		_, err := c.Folders.OptInProject(ctx, &localv1.OptInProjectRequest{
			FolderId: folder, Project: project,
		})
		if err != nil {
			return "", fmt.Errorf("opt in: %w", err)
		}

		return fmt.Sprintf("Opted back in to %s.", project), nil
	})
}

func pauseProject(ctx context.Context, cmd *cli.Command, pause bool) error {
	return projectAction(ctx, cmd, func(c localapi.Clients, folder, project string) (string, error) {
		if pause {
			_, err := c.Folders.PauseProject(ctx, &localv1.PauseProjectRequest{
				FolderId: folder, Project: project,
			})
			if err != nil {
				return "", fmt.Errorf("pause: %w", err)
			}

			return fmt.Sprintf("Paused %s on this machine; the local copy stays.", project), nil
		}

		_, err := c.Folders.ResumeProject(ctx, &localv1.ResumeProjectRequest{
			FolderId: folder, Project: project,
		})
		if err != nil {
			return "", fmt.Errorf("resume: %w", err)
		}

		return fmt.Sprintf("Resumed %s.", project), nil
	})
}

// resolveFolder turns a folder ID or the path of a parent folder into the
// folder's ID.
func resolveFolder(ctx context.Context, c localapi.Clients, ref string) (string, error) {
	res, err := c.Folders.ListFolders(ctx, &localv1.ListFoldersRequest{})
	if err != nil {
		return "", fmt.Errorf("list folders: %w", err)
	}

	abs, _ := filepath.Abs(ref)

	// Folders are stored with their symlinks followed: /var is /private/var
	// on a Mac.
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}

	for _, f := range res.GetFolders() {
		if f.GetFolderId() == ref || f.GetPath() == abs {
			return f.GetFolderId(), nil
		}
	}

	return "", fmt.Errorf("no parent folder with the ID or path %q; see 'ladulas sync folder list'", ref)
}
