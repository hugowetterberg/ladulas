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

// The sharing subcommands of folder.
func folderSharingCommands() []*cli.Command {
	return []*cli.Command{
		folderSharingCommand(),
		folderShareCommand(),
		folderInvitesCommand(),
		folderAcceptCommand(),
		folderDeclineCommand(),
		folderWithdrawCommand(),
		folderEndSeedCommand(),
	}
}

func folderSharingCommand() *cli.Command {
	return &cli.Command{
		Name:      "sharing",
		Usage:     "show which machines a parent folder is shared with",
		ArgsUsage: "<folder ID or path>",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 1 {
				return fmt.Errorf("usage: %s <folder ID or path>", cmd.FullName())
			}

			c, err := clients(cmd)
			if err != nil {
				return err
			}

			folder, err := resolveFolder(ctx, c, cmd.Args().First())
			if err != nil {
				return err
			}

			res, err := c.Folders.GetFolderSharing(ctx, &localv1.GetFolderSharingRequest{FolderId: folder})
			if err != nil {
				return fmt.Errorf("get sharing: %w", err)
			}

			w := cmd.Root().Writer

			_, _ = fmt.Fprintf(w, "%s  %s\n", res.GetFolderId(), res.GetPath())

			if s := res.GetSeed(); s != nil {
				_, _ = fmt.Fprintf(w, "Seeding from %s%s: waiting for %s.\n",
					nameOr(s.GetFromName(), s.GetFromPeer()), mirrorNote(s.GetMirror()), s.GetWaiting())
			}

			_, _ = fmt.Fprintf(w, "Shared with a machine at %s by default.\n\n", res.GetSuggestedPath())

			for _, m := range res.GetMembers() {
				tier := "agent"
				if m.GetTrusted() {
					tier = "trusted"
				}

				online := ""
				if !m.GetConnected() {
					online = ", offline"
				}

				_, _ = fmt.Fprintf(w, "%-20s %-8s %s%s\n", m.GetName(), tier, shareStateName(m.GetState()), online)
			}

			return nil
		},
	}
}

func mirrorNote(mirror bool) string {
	if mirror {
		return ", removing files no peer has when it is done"
	}

	return ""
}

func nameOr(name, id string) string {
	if name != "" {
		return name
	}

	return id
}

func shareStateName(s localv1.ShareState) string {
	switch s {
	case localv1.ShareState_SHARE_STATE_NOT_SHARED:
		return "not shared"
	case localv1.ShareState_SHARE_STATE_INVITED:
		return "invited"
	case localv1.ShareState_SHARE_STATE_FIRST_SCAN:
		return "first scan"
	case localv1.ShareState_SHARE_STATE_SEEDING:
		return "seeding"
	case localv1.ShareState_SHARE_STATE_SHARED:
		return "shared"
	case localv1.ShareState_SHARE_STATE_UNSPECIFIED:
		fallthrough
	default:
		return "unknown"
	}
}

func folderShareCommand() *cli.Command {
	return &cli.Command{
		Name:      "share",
		Usage:     "share a parent folder with a paired machine",
		ArgsUsage: "<folder ID or path> <machine>",
		Description: "An agent machine joins the folder at once; a trusted machine is sent an\n" +
			"invitation, which is accepted there ('ladulas sync folder accept').\n" +
			"The machine keeps the folder at the same place under its home as this one\n" +
			"does, unless --path says otherwise.\n\n" +
			"--ours-wins starts the machine off seeding: until it has caught up with this\n" +
			"machine, this machine's copy wins every conflict, and the machine's own\n" +
			"version is kept as a conflict loser. --mirror also moves the files only that\n" +
			"machine has to its trash when it has caught up.",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "path", Usage: "where the machine keeps the folder; ~/ is its home"},
			&cli.BoolFlag{Name: "ours-wins", Usage: "this machine's copy wins until the machine has caught up"},
			&cli.BoolFlag{Name: "mirror", Usage: "with --ours-wins: trash the files only the machine has"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 2 {
				return fmt.Errorf("usage: %s <folder ID or path> <machine>", cmd.FullName())
			}

			if cmd.Bool("mirror") && !cmd.Bool("ours-wins") {
				return errors.New("--mirror needs --ours-wins")
			}

			c, err := clients(cmd)
			if err != nil {
				return err
			}

			folder, err := resolveFolder(ctx, c, cmd.Args().Get(0))
			if err != nil {
				return err
			}

			p, err := resolvePeer(ctx, c, cmd.Args().Get(1), false)
			if err != nil {
				return err
			}

			res, err := c.Folders.ShareFolder(ctx, &localv1.ShareFolderRequest{
				FolderId: folder, PeerId: p.GetId(), Path: cmd.String("path"),
				Seed: cmd.Bool("ours-wins"), Mirror: cmd.Bool("mirror"),
			})
			if err != nil {
				return fmt.Errorf("share: %w", err)
			}

			w := cmd.Root().Writer

			if res.GetJoined() {
				_, _ = fmt.Fprintf(w, "%s joined %s at %s.\n", p.GetName(), folder, res.GetPath())
			} else {
				_, _ = fmt.Fprintf(w, "Invited %s to %s; it is accepted there with "+
					"'ladulas sync folder accept'.\n", p.GetName(), folder)
			}

			return nil
		},
	}
}

func folderInvitesCommand() *cli.Command {
	return &cli.Command{
		Name:  "invites",
		Usage: "list the invitations to parent folders this machine has received",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			c, err := clients(cmd)
			if err != nil {
				return err
			}

			res, err := c.Folders.ListInvites(ctx, &localv1.ListInvitesRequest{})
			if err != nil {
				return fmt.Errorf("list invitations: %w", err)
			}

			w := cmd.Root().Writer

			if len(res.GetInvites()) == 0 {
				_, _ = fmt.Fprintln(w, "No invitations.")
			}

			for _, in := range res.GetInvites() {
				var notes []string

				if in.GetSeed() {
					notes = append(notes, "their copy wins until caught up")
				}

				if in.GetMirror() {
					notes = append(notes, "files only this machine has go to the trash")
				}

				note := ""
				if len(notes) > 0 {
					note = " (" + strings.Join(notes, "; ") + ")"
				}

				_, _ = fmt.Fprintf(w, "%s %q from %s, at %s%s\n", in.GetFolderId(), in.GetLabel(),
					nameOr(in.GetFromName(), in.GetFromPeer()), in.GetSuggestedPath(), note)
			}

			return nil
		},
	}
}

// findInvite resolves the invitation a folder ID names, and the machine
// that sent it when more than one did.
func findInvite(ctx context.Context, c localapi.Clients, folder, from string) (*localv1.Invite, error) {
	res, err := c.Folders.ListInvites(ctx, &localv1.ListInvitesRequest{})
	if err != nil {
		return nil, fmt.Errorf("list invitations: %w", err)
	}

	var found []*localv1.Invite

	for _, in := range res.GetInvites() {
		if in.GetFolderId() != folder {
			continue
		}

		if from != "" && in.GetFromName() != from && !strings.HasPrefix(in.GetFromPeer(), from) {
			continue
		}

		found = append(found, in)
	}

	switch len(found) {
	case 0:
		return nil, fmt.Errorf("no invitation to %s; see 'ladulas sync folder invites'", folder)
	case 1:
		return found[0], nil
	default:
		return nil, fmt.Errorf("%d machines invited this one to %s; name one with --from", len(found), folder)
	}
}

var fromFlag = &cli.StringFlag{Name: "from", Usage: "the machine that sent the invitation, when several did"}

func folderAcceptCommand() *cli.Command {
	return &cli.Command{
		Name:      "accept",
		Usage:     "join a parent folder this machine was invited to",
		ArgsUsage: "<folder ID> [path]",
		Flags:     []cli.Flag{fromFlag},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() < 1 || cmd.Args().Len() > 2 {
				return fmt.Errorf("usage: %s <folder ID> [path]", cmd.FullName())
			}

			path := cmd.Args().Get(1)
			if path != "" && !strings.HasPrefix(path, "~/") {
				abs, err := filepath.Abs(path)
				if err != nil {
					return fmt.Errorf("resolve path: %w", err)
				}

				path = abs
			}

			c, err := clients(cmd)
			if err != nil {
				return err
			}

			in, err := findInvite(ctx, c, cmd.Args().First(), cmd.String("from"))
			if err != nil {
				return err
			}

			res, err := c.Folders.AcceptInvite(ctx, &localv1.AcceptInviteRequest{
				FolderId: in.GetFolderId(), FromPeer: in.GetFromPeer(), Path: path,
			})
			if err != nil {
				return fmt.Errorf("accept: %w", err)
			}

			f := res.GetFolder()
			_, _ = fmt.Fprintf(cmd.Root().Writer, "Joined parent folder %s at %s.\n", f.GetFolderId(), f.GetPath())

			if s := f.GetSeed(); s != nil {
				_, _ = fmt.Fprintf(cmd.Root().Writer,
					"It seeds from %s: until it has caught up, their copy wins every conflict.\n",
					nameOr(s.GetFromName(), s.GetFromPeer()))
			}

			return nil
		},
	}
}

func folderDeclineCommand() *cli.Command {
	return &cli.Command{
		Name:      "decline",
		Usage:     "decline an invitation to a parent folder",
		ArgsUsage: "<folder ID>",
		Flags:     []cli.Flag{fromFlag},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 1 {
				return fmt.Errorf("usage: %s <folder ID>", cmd.FullName())
			}

			c, err := clients(cmd)
			if err != nil {
				return err
			}

			in, err := findInvite(ctx, c, cmd.Args().First(), cmd.String("from"))
			if err != nil {
				return err
			}

			_, err = c.Folders.DeclineInvite(ctx, &localv1.DeclineInviteRequest{
				FolderId: in.GetFolderId(), FromPeer: in.GetFromPeer(),
			})
			if err != nil {
				return fmt.Errorf("decline: %w", err)
			}

			_, _ = fmt.Fprintf(cmd.Root().Writer, "Declined the invitation to %s.\n", in.GetFolderId())

			return nil
		},
	}
}

func folderWithdrawCommand() *cli.Command {
	return &cli.Command{
		Name:      "withdraw",
		Usage:     "take back an invitation to a parent folder this machine sent",
		ArgsUsage: "<folder ID or path> <machine>",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 2 {
				return fmt.Errorf("usage: %s <folder ID or path> <machine>", cmd.FullName())
			}

			c, err := clients(cmd)
			if err != nil {
				return err
			}

			folder, err := resolveFolder(ctx, c, cmd.Args().Get(0))
			if err != nil {
				return err
			}

			p, err := resolvePeer(ctx, c, cmd.Args().Get(1), false)
			if err != nil {
				return err
			}

			_, err = c.Folders.WithdrawInvite(ctx, &localv1.WithdrawInviteRequest{FolderId: folder, PeerId: p.GetId()})
			if err != nil {
				return fmt.Errorf("withdraw: %w", err)
			}

			_, _ = fmt.Fprintf(cmd.Root().Writer, "Withdrew the invitation of %s to %s.\n", p.GetName(), folder)

			return nil
		},
	}
}

func folderEndSeedCommand() *cli.Command {
	return &cli.Command{
		Name:      "end-seed",
		Usage:     "end a parent folder's seed now, without removing anything",
		ArgsUsage: "<folder ID or path>",
		Description: "A folder joined with 'their copy wins' seeds until it has caught up with the\n" +
			"machine it seeds from. Ending the seed by hand skips the mirror pass, and the\n" +
			"folder syncs as any other from then on: what this machine has that the other\n" +
			"does not is sent to it, and new conflicts are settled as usual.",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 1 {
				return fmt.Errorf("usage: %s <folder ID or path>", cmd.FullName())
			}

			c, err := clients(cmd)
			if err != nil {
				return err
			}

			folder, err := resolveFolder(ctx, c, cmd.Args().First())
			if err != nil {
				return err
			}

			_, err = c.Folders.EndSeed(ctx, &localv1.EndSeedRequest{FolderId: folder})
			if err != nil {
				return fmt.Errorf("end seed: %w", err)
			}

			_, _ = fmt.Fprintf(cmd.Root().Writer, "Ended the seed of %s.\n", folder)

			return nil
		},
	}
}
