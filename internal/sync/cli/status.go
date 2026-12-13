package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/urfave/cli/v3"
)

func statusCommand() *cli.Command {
	return &cli.Command{
		Name:  "status",
		Usage: "show peers, projects, activity states, demoted directories, conflicts and stale locks",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			c, err := clients(cmd)
			if err != nil {
				return err
			}

			res, err := c.Status.GetStatus(ctx, &localv1.GetStatusRequest{})
			if err != nil {
				return fmt.Errorf("get status: %w", err)
			}

			return writeStatus(cmd.Root().Writer, res, time.Now())
		},
	}
}

func historyCommand() *cli.Command {
	return &cli.Command{
		Name:      "history",
		Usage:     "show the changes applied to a project from peers, newest first",
		ArgsUsage: "<folder ID or path> <project> [path]",
		Description: "Lists what peers created, changed and deleted in a project, and which peer\n" +
			"made each change. With a path, only changes to it and what is below it.",
		Flags: []cli.Flag{
			&cli.IntFlag{
				Name:  limitFlag,
				Usage: "how many changes to show",
				Value: 50,
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			args := cmd.Args().Slice()
			if len(args) < 2 || len(args) > 3 {
				return fmt.Errorf("usage: ladulas sync history <folder ID or path> <project> [path]")
			}

			c, err := clients(cmd)
			if err != nil {
				return err
			}

			folder, err := resolveFolder(ctx, c, args[0])
			if err != nil {
				return err
			}

			req := localv1.ListHistoryRequest{
				FolderId: folder,
				Project:  args[1],
				Prefix:   true,
				Limit:    int32(cmd.Int(limitFlag)), //nolint:gosec // a page size
			}
			if len(args) == 3 {
				req.Path = args[2]
			}

			res, err := c.Status.ListHistory(ctx, &req)
			if err != nil {
				return fmt.Errorf("list history: %w", err)
			}

			return writeHistory(cmd.Root().Writer, res)
		},
	}
}

func writeHistory(w io.Writer, res *localv1.ListHistoryResponse) error {
	if len(res.GetEntries()) == 0 {
		_, _ = fmt.Fprintln(w, "No changes recorded.")

		return nil
	}

	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)

	_, _ = fmt.Fprintln(tw, "TIME\tCHANGE\tPATH\tBY\tVIA")

	for _, e := range res.GetEntries() {
		via := "-"
		if e.GetReceivedFrom() != e.GetChangedBy() {
			via = peerLabel(e.GetReceivedFrom(), e.GetReceivedFromName())
		}

		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
			e.GetAt().AsTime().Local().Format(time.DateTime),
			opName(e.GetOp()), e.GetPath(),
			peerLabel(e.GetChangedBy(), e.GetChangedByName()), via)
	}

	if res.GetNextPageToken() != 0 {
		_, _ = fmt.Fprintln(tw, "(more changes; raise --limit)")
	}

	return tw.Flush() //nolint:wrapcheck // a write error
}

func opName(op localv1.ChangeOp) string {
	switch op {
	case localv1.ChangeOp_CHANGE_OP_CREATE:
		return "created"
	case localv1.ChangeOp_CHANGE_OP_MODIFY:
		return "modified"
	case localv1.ChangeOp_CHANGE_OP_DELETE:
		return "deleted"
	case localv1.ChangeOp_CHANGE_OP_UNSPECIFIED:
		fallthrough
	default:
		return "changed"
	}
}

// peerLabel names a peer: its name when known, else its short ID.
func peerLabel(id, name string) string {
	switch {
	case name != "":
		return name
	case id == "":
		return "-"
	default:
		return shortID(id)
	}
}

// Words for a peer that is not connected, and for a peer or project that
// does not take part in syncing.
const (
	peerOffline = "offline"
	optedOut    = "opted out"
	paused      = "paused"
)

func writeStatus(w io.Writer, res *localv1.GetStatusResponse, now time.Time) error {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)

	_, _ = fmt.Fprintf(tw, "This machine: %s (%s), ladulas-sync %s\n\n",
		orDash(res.GetName()), shortID(res.GetId()), res.GetVersion())

	_, _ = fmt.Fprintln(tw, "Peers")

	if len(res.GetPeers()) == 0 {
		_, _ = fmt.Fprintln(tw, "  none")
	} else {
		_, _ = fmt.Fprintln(tw, "  NAME\tID\tSTATE\tCONNECTION")

		for _, p := range res.GetPeers() {
			conn := peerOffline
			if p.GetConnected() {
				conn = "connected"
			}

			if p.GetPeer().GetNeedsUpgrade() {
				conn = "needs upgrade"
			} else if p.GetPeer().GetLastError() != "" && !p.GetConnected() {
				conn += ": " + p.GetPeer().GetLastError()
			}

			_, _ = fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n",
				orDash(p.GetPeer().GetName()), shortID(p.GetPeer().GetId()),
				stateName(p.GetPeer().GetState()), conn)
		}
	}

	for _, f := range res.GetFolders() {
		_, _ = fmt.Fprintf(tw, "\nFolder %s  %s\n", f.GetFolderId(), f.GetPath())

		if !f.GetPrepared() {
			_, _ = fmt.Fprintln(tw, "  not available: it has no .ladulas-sync directory, so nothing is scanned or synced")
		}

		if f.GetFirstScan() {
			_, _ = fmt.Fprintln(tw, "  first scan running: the folder syncs once it is done")
		}

		if len(f.GetProjects()) == 0 {
			_, _ = fmt.Fprintln(tw, "  no projects")

			continue
		}

		_, _ = fmt.Fprintln(tw, "  PROJECT\tSTATE\tSINCE\tNEXT SCAN\tPEERS\tCONFLICTS")

		for _, p := range f.GetProjects() {
			// The folder's own files, project ".", only while it has some.
			if p.GetEmpty() {
				continue
			}

			writeProject(tw, p, now)
		}
	}

	_, _ = fmt.Fprintln(tw, "\nConflicts")

	if len(res.GetConflicts()) == 0 {
		_, _ = fmt.Fprintln(tw, "  none")
	}

	for _, c := range res.GetConflicts() {
		_, _ = fmt.Fprintf(tw, "  %s\t%s/%s\t%s\tlost: %s\twon: %s\n",
			c.GetId(), c.GetProject(), c.GetPath(), c.GetReason(),
			peerLabel(c.GetLoserPeer(), c.GetLoserPeerName()),
			peerLabel(c.GetWinnerPeer(), c.GetWinnerPeerName()))
	}

	_, _ = fmt.Fprintln(tw, "\nStale locks")

	if len(res.GetStaleLocks()) == 0 {
		_, _ = fmt.Fprintln(tw, "  none")
	}

	for _, l := range res.GetStaleLocks() {
		_, _ = fmt.Fprintf(tw, "  %s/%s\t%s\tolder than %s\n",
			l.GetProject(), l.GetPath(), l.GetFolderId(),
			age(now.Sub(l.GetModified().AsTime())))
	}

	return tw.Flush() //nolint:wrapcheck // a write error
}

func writeProject(w io.Writer, p *localv1.ProjectStatus, now time.Time) {
	since, next := "-", "-"

	if p.GetSince() != nil {
		since = age(now.Sub(p.GetSince().AsTime())) + " ago"
	}

	if p.GetNextScan() != nil && p.GetState() != localv1.ProjectState_PROJECT_STATE_ACTIVE {
		next = "in " + age(p.GetNextScan().AsTime().Sub(now))
		if p.GetNextScan().AsTime().Before(now) {
			next = "due"
		}
	}

	var peers []string

	for _, pp := range p.GetPeers() {
		peers = append(peers, peerLabel(pp.GetId(), pp.GetName())+" ("+projectPeerStateName(pp)+")")
	}

	name := p.GetName()
	if pathsafe.IsRoot(name) {
		name = ". (files in the folder)"
	}

	_, _ = fmt.Fprintf(w, "  %s\t%s\t%s\t%s\t%s\t%d\n",
		name, projectStateName(p.GetState()), since, next,
		orDash(strings.Join(peers, ", ")), p.GetOpenConflicts())

	for _, d := range p.GetDemoted() {
		why := d.GetReason()

		switch why {
		case "rule":
			why = "demotion rule " + d.GetRule()
		case "data-files":
			why = fmt.Sprintf("%d data files", d.GetDataFiles())
		case "watch-limit":
			why = "watch limit reached"
		}

		_, _ = fmt.Fprintf(w, "    demoted: %s/\t%s\n", d.GetPath(), why)
	}
}

// projectPeerStateName names a peer's state with a project. A daemon that
// predates the state field leaves it unspecified, and the state is made
// out from the booleans.
func projectPeerStateName(pp *localv1.ProjectPeer) string {
	switch pp.GetState() {
	case localv1.ProjectPeerState_PROJECT_PEER_STATE_OFFLINE:
		return peerOffline
	case localv1.ProjectPeerState_PROJECT_PEER_STATE_NOT_SHARING:
		return optedOut
	case localv1.ProjectPeerState_PROJECT_PEER_STATE_FIRST_SCAN:
		return "first scan"
	case localv1.ProjectPeerState_PROJECT_PEER_STATE_SYNCING:
		return "syncing"
	case localv1.ProjectPeerState_PROJECT_PEER_STATE_IN_SYNC:
		return "in sync"
	case localv1.ProjectPeerState_PROJECT_PEER_STATE_PAUSED:
		return paused
	case localv1.ProjectPeerState_PROJECT_PEER_STATE_UNSPECIFIED:
	}

	switch {
	case !pp.GetConnected():
		return peerOffline
	case !pp.GetShares():
		return optedOut
	case pp.GetInSync():
		return "in sync"
	default:
		return "syncing"
	}
}

func projectStateName(s localv1.ProjectState) string {
	switch s {
	case localv1.ProjectState_PROJECT_STATE_ACTIVE:
		return "active"
	case localv1.ProjectState_PROJECT_STATE_INACTIVE:
		return "inactive"
	case localv1.ProjectState_PROJECT_STATE_DORMANT:
		return "dormant"
	case localv1.ProjectState_PROJECT_STATE_OPTED_OUT:
		return optedOut
	case localv1.ProjectState_PROJECT_STATE_PAUSED:
		return paused
	case localv1.ProjectState_PROJECT_STATE_UNSPECIFIED, localv1.ProjectState_PROJECT_STATE_UNKNOWN:
		fallthrough
	default:
		return "unknown"
	}
}

// age renders a duration for people, to the largest unit.
func age(d time.Duration) string {
	d = d.Round(time.Second)

	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}
