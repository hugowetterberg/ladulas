package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/urfave/cli/v3"

	ladulasapi "github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/internal/sync/app"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/localapi"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
)

// chatProjectFlag names the room by its project instead of the directory.
const chatProjectFlag = "project"

// defaultMonitorTimeout is how long `ladulas chat monitor` waits when it is
// not told: under the two minutes an agent's shell tool gives a command, so
// that a message that arrives is printed rather than only stored.
const defaultMonitorTimeout = 100 * time.Second

// ChatCommand builds `ladulas chat` (decision BK): the room of the project
// the working directory is in, shared with the machines that sync it.
// docat's `chat join` and `leave` have no counterpart: membership is the
// project's.
func ChatCommand() *cli.Command {
	room := &cli.StringFlag{
		Name: chatProjectFlag,
		Usage: "the project whose room this is, by name, when the working directory " +
			"is not in it; a name two parent folders share is refused",
	}

	return &cli.Command{
		Name:  "chat",
		Usage: "talk to the agents working in this project on the other machines that sync it",
		Description: "A room is a synced project, and its members are the machines that take part " +
			"in it: there is nothing to join. Messages go machine to machine through ladulasd, " +
			"never through a third machine.",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:    socketFlag,
				Usage:   "ladulas-sync's local API socket (default $XDG_RUNTIME_DIR/ladulas/sync.sock)",
				Sources: cli.EnvVars(ladulasapi.SyncSocketEnv),
			},
		},
		Commands: []*cli.Command{
			{
				Name:      "post",
				Usage:     "write a message in the room; without -m it is read from standard input",
				ArgsUsage: " ",
				Flags: []cli.Flag{
					room,
					&cli.StringFlag{Name: "message", Aliases: []string{"m"}, Usage: "the message"},
				},
				Action: chatPost,
			},
			{
				Name:  "monitor",
				Usage: "wait for the members' next messages and print them",
				Flags: []cli.Flag{
					room,
					&cli.DurationFlag{Name: "timeout", Value: defaultMonitorTimeout, Usage: "how long to wait"},
				},
				Action: chatMonitor,
			},
			{
				Name:  "log",
				Usage: "print the room as this machine has it",
				Flags: []cli.Flag{
					room,
					&cli.IntFlag{Name: "last", Value: 20, Usage: "how many messages, newest kept; 0 is all"},
				},
				Action: chatLog,
			},
			{
				Name:   "rooms",
				Usage:  "list the rooms this machine has messages in",
				Action: chatRooms,
			},
		},
	}
}

// chatRoom is the room a command means: the project its --project names, or
// the one the working directory is in.
func chatRoom(ctx context.Context, cmd *cli.Command, c localapi.Clients) (*localv1.Room, error) {
	st, err := c.Status.GetStatus(ctx, &localv1.GetStatusRequest{SkipStaleLocks: true})
	if err != nil {
		return nil, fmt.Errorf("ask sync for its projects: %w", err)
	}

	if name := cmd.String(chatProjectFlag); name != "" {
		var found []*localv1.Room

		for _, f := range st.GetFolders() {
			for _, p := range f.GetProjects() {
				// The root project has no room: its files are no
				// project anybody works in together.
				if p.GetName() == name && !pathsafe.IsRoot(name) {
					found = append(found, &localv1.Room{FolderId: f.GetFolderId(), Project: name})
				}
			}
		}

		switch len(found) {
		case 0:
			return nil, fmt.Errorf("this machine syncs no project called %q", name)
		case 1:
			return found[0], nil
		default:
			return nil, fmt.Errorf("two parent folders have a project called %q; run this from inside it", name)
		}
	}

	dir, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("find the working directory: %w", err)
	}

	p, ok := app.ProjectAt(&localv1.GetStatusResponse{Folders: st.GetFolders()}, dir)
	if !ok {
		return nil, errors.New("the working directory is in no synced project; " +
			"run this inside one, or name it with --project")
	}

	return &localv1.Room{FolderId: p.GetFolderId(), Project: p.GetName()}, nil
}

func chatPost(ctx context.Context, cmd *cli.Command) error {
	c, err := clients(cmd)
	if err != nil {
		return err
	}

	body := cmd.String("message")
	if body == "" {
		raw, err := io.ReadAll(io.LimitReader(cmd.Root().Reader, 1<<20))
		if err != nil {
			return fmt.Errorf("read the message: %w", err)
		}

		body = strings.TrimRight(string(raw), "\n")
	}

	room, err := chatRoom(ctx, cmd, c)
	if err != nil {
		return err
	}

	res, err := c.Chat.Post(ctx, &localv1.PostRequest{Room: room, Body: body})
	if err != nil {
		return fmt.Errorf("post: %w", err)
	}

	to := "no member is connected now; they get it when they are"
	if len(res.GetMembers()) > 0 {
		to = "sent to " + strings.Join(res.GetMembers(), ", ")
	}

	_, err = fmt.Fprintf(cmd.Root().ErrWriter, "posted in %s: %s\n", room.GetProject(), to)
	if err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	return nil
}

func chatMonitor(ctx context.Context, cmd *cli.Command) error {
	c, err := clients(cmd)
	if err != nil {
		return err
	}

	room, err := chatRoom(ctx, cmd, c)
	if err != nil {
		return err
	}

	deadline := time.Now().Add(cmd.Duration("timeout"))

	for {
		wait := time.Until(deadline)
		if wait < 0 {
			wait = 0
		}

		res, err := c.Chat.Read(ctx, &localv1.ReadRequest{
			Room: room, Unread: true, OthersOnly: true, Wait: int32(wait / time.Second),
		})
		if err != nil {
			return fmt.Errorf("read the room: %w", err)
		}

		if len(res.GetEntries()) > 0 {
			return printChat(cmd.Root().Writer, res.GetEntries())
		}

		if wait < time.Second {
			_, err := fmt.Fprintln(cmd.Root().ErrWriter, "no new messages")
			if err != nil {
				return fmt.Errorf("write output: %w", err)
			}

			return nil
		}
	}
}

func chatLog(ctx context.Context, cmd *cli.Command) error {
	c, err := clients(cmd)
	if err != nil {
		return err
	}

	room, err := chatRoom(ctx, cmd, c)
	if err != nil {
		return err
	}

	res, err := c.Chat.Read(ctx, &localv1.ReadRequest{Room: room, Last: int32(cmd.Int("last"))}) //nolint:gosec // a flag's count
	if err != nil {
		return fmt.Errorf("read the room: %w", err)
	}

	return printChat(cmd.Root().Writer, res.GetEntries())
}

func chatRooms(ctx context.Context, cmd *cli.Command) error {
	c, err := clients(cmd)
	if err != nil {
		return err
	}

	res, err := c.Chat.ListRooms(ctx, &localv1.ListRoomsRequest{})
	if err != nil {
		return fmt.Errorf("list rooms: %w", err)
	}

	w := cmd.Root().Writer

	for _, r := range res.GetRooms() {
		_, err := fmt.Fprintf(w, "%s\t%d messages, %d unread, last %s\n", r.GetRoom().GetProject(),
			r.GetMessages(), r.GetUnread(), r.GetLast().AsTime().Local().Format(time.DateTime))
		if err != nil {
			return fmt.Errorf("write output: %w", err)
		}
	}

	return nil
}

func printChat(w io.Writer, entries []*localv1.ChatEntry) error {
	for _, e := range entries {
		who := e.GetAuthorName()
		if e.GetMine() {
			who += " (this machine)"
		}

		_, err := fmt.Fprintf(w, "[%s] @%s: %s\n",
			e.GetSentAt().AsTime().Local().Format("15:04"), who, e.GetBody())
		if err != nil {
			return fmt.Errorf("write output: %w", err)
		}
	}

	return nil
}
