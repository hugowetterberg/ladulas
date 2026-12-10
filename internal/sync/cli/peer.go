package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/identity"
	"github.com/hugowetterberg/ladulas/internal/sync/localapi"
	"github.com/urfave/cli/v3"
)

// ErrNoTerminal is returned by commands that approve a peer when standard
// input is not a terminal.
var ErrNoTerminal = errors.New("approving a peer needs confirmation on a terminal; " +
	"run the command in an interactive shell")

// ErrNotConfirmed is returned when the user declines the confirmation.
var ErrNotConfirmed = errors.New("not confirmed")

func peerCommand() *cli.Command {
	return &cli.Command{
		Name:  "peer", //nolint:goconst // the command name; the other uses are words in messages
		Usage: "list the machines this one syncs with",
		Description: "Sync's peers are the machines Ladulås is paired with: pair with\n" +
			"'ladulas pair', and remove a pairing with 'ladulas peers remove'. A\n" +
			"trusted machine may administer this one; an agent machine may not.",
		Commands: []*cli.Command{
			peerListCommand(),
		},
	}
}

// clients returns clients for the daemon on this machine's socket, or,
// with --remote, clients whose calls that daemon forwards to the peer.
func clients(cmd *cli.Command) (localapi.Clients, error) {
	cfg, err := resolveConfig(cmd)
	if err != nil {
		return localapi.Clients{}, err
	}

	local := localapi.NewClients(cfg.SocketPath)

	remote := cmd.String("remote")
	if remote == "" {
		return local, nil
	}

	// The prefix names one of this machine's own peers.
	p, err := resolvePeer(context.Background(), local, remote, false)
	if err != nil {
		return localapi.Clients{}, fmt.Errorf("--remote: %w", err)
	}

	return localapi.NewRemoteClients(cfg.SocketPath, p.GetId()), nil
}

func peerListCommand() *cli.Command {
	return &cli.Command{
		Name:  listCommand,
		Usage: "list peers and pending pairing requests",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			c, err := clients(cmd)
			if err != nil {
				return err
			}

			res, err := c.Peers.ListPeers(ctx, &localv1.ListPeersRequest{})
			if err != nil {
				return fmt.Errorf("list peers: %w", err)
			}

			return writePeerList(cmd.Root().Writer, res)
		},
	}
}

func writePeerList(w io.Writer, res *localv1.ListPeersResponse) error {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)

	_, _ = fmt.Fprintf(tw, "This machine: %s, protocol %s\n\n",
		identity.Format(res.GetId()), protocolRange(res.GetProtocolMin(), res.GetProtocolMax()))

	if len(res.GetPeers()) == 0 {
		_, _ = fmt.Fprintln(tw, "No peers.")
	} else {
		_, _ = fmt.Fprintln(tw, "ID\tNAME\tSTATE\tPROTOCOL\tADDRESS\tLAST SEEN")
	}

	for _, p := range res.GetPeers() {
		proto := "-"

		switch {
		case p.GetNeedsUpgrade():
			side := "this machine"
			if p.GetProtocolMax() < res.GetProtocolMin() {
				side = "peer"
			}

			proto = fmt.Sprintf("needs upgrade (%s; peer speaks %s)", side,
				protocolRange(p.GetProtocolMin(), p.GetProtocolMax()))
		case p.GetProtocolVersion() != 0:
			proto = fmt.Sprintf("v%d", p.GetProtocolVersion())
		}

		addr := p.GetLastAddress()
		if addr == "" && len(p.GetAddresses()) > 0 {
			addr = p.GetAddresses()[0]
		}

		seen := "never"
		if p.GetLastSeen() != nil {
			seen = p.GetLastSeen().AsTime().Local().Format(time.DateTime)
		}

		state := stateName(p.GetState())
		if p.GetAdmin() {
			state += ", admin"
		}

		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			shortID(p.GetId()), orDash(p.GetName()), state,
			proto, orDash(addr), seen)

		if p.GetLastError() != "" {
			_, _ = fmt.Fprintf(tw, "\t\terror: %s\n", p.GetLastError())
		}
	}

	err := tw.Flush()
	if err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	return nil
}

func protocolRange(lo, hi uint32) string {
	if lo == hi {
		return fmt.Sprintf("v%d", lo)
	}

	return fmt.Sprintf("v%d-v%d", lo, hi)
}

// shortIDLength is how much of an ID the list shows; enough to be unique
// among a machine's peers, and accepted back as a prefix.
const shortIDLength = 12

func shortID(id string) string {
	return identity.Short(id, shortIDLength)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}

	return s
}

func stateName(s localv1.PeerState) string {
	switch s {
	case localv1.PeerState_PEER_STATE_PENDING:
		return "pending"
	case localv1.PeerState_PEER_STATE_REQUESTED:
		return "requested"
	case localv1.PeerState_PEER_STATE_PAIRED:
		return "paired"
	case localv1.PeerState_PEER_STATE_UNSPECIFIED:
		fallthrough
	default:
		return "unknown"
	}
}

// resolvePeer finds the one peer named by prefix: the start of its
// fingerprint, with or without "SHA256:", as the list shows it, or its name;
// among pending requests only when pendingOnly is set.
func resolvePeer(
	ctx context.Context, c localapi.Clients, prefix string, pendingOnly bool,
) (*localv1.Peer, error) {
	want := strings.TrimSpace(prefix)
	if len(strings.TrimPrefix(want, identity.Prefix)) < 4 {
		return nil, errors.New("give at least four characters of the ID, or the machine's name")
	}

	res, err := c.Peers.ListPeers(ctx, &localv1.ListPeersRequest{})
	if err != nil {
		return nil, fmt.Errorf("list peers: %w", err)
	}

	var found []*localv1.Peer

	for _, p := range res.GetPeers() {
		if pendingOnly && p.GetState() != localv1.PeerState_PEER_STATE_PENDING {
			continue
		}

		if p.GetName() == want || strings.HasPrefix(p.GetId(), want) ||
			strings.HasPrefix(p.GetId(), identity.Prefix+want) ||
			strings.HasPrefix(identity.Short(p.GetId(), len(p.GetId())), want) {
			found = append(found, p)
		}
	}

	kind := "peer"
	if pendingOnly {
		kind = "pending request"
	}

	switch len(found) {
	case 0:
		return nil, fmt.Errorf("no %s with an ID starting with %s", kind, prefix)
	case 1:
		return found[0], nil
	default:
		return nil, fmt.Errorf("%d peers have IDs starting with %s; give more of it",
			len(found), prefix)
	}
}
