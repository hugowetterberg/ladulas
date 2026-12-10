package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/identity"
	"github.com/hugowetterberg/ladulas/internal/sync/localapi"
	"github.com/urfave/cli/v3"
	"golang.org/x/sys/unix"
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
		Usage: "pair with other machines and manage peers",
		Description: "Pairing is mutual. On machine A, 'psync peer add <address of B>' shows\n" +
			"B's fingerprint and pins it once you confirm. B then lists a pending\n" +
			"request from A, which you accept on B with 'psync peer accept'. Compare\n" +
			"fingerprints with 'psync info' on the other machine.\n\n" +
			"Approving a peer gives it code execution as you on this machine, since\n" +
			"peers can write git hooks and configuration, so both add and accept\n" +
			"ask for confirmation on a terminal.",
		Commands: []*cli.Command{
			peerAddCommand(),
			peerAcceptCommand(),
			peerForgetCommand(),
			peerGrantAdminCommand(),
			peerListCommand(),
			peerRevokeAdminCommand(),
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

// ErrLocalOnly is returned by commands that are only ever run on the
// machine they change.
var ErrLocalOnly = errors.New("granting and revoking admin is done only on the machine itself; " +
	"run the command there, without --remote")

func localOnly(cmd *cli.Command) error {
	if cmd.String("remote") != "" {
		return ErrLocalOnly
	}

	return nil
}

// grantAdminFlag is the --grant-admin flag of the commands that approve a
// peer.
func grantAdminFlag() cli.Flag {
	return &cli.BoolFlag{
		Name: "grant-admin",
		Usage: "also let the peer administer this machine remotely " +
			"(only on this machine, not with --remote)",
	}
}

func peerAddCommand() *cli.Command {
	return &cli.Command{
		Name:      addCommand,
		Usage:     "approve the machine at an address and ask it to pair",
		ArgsUsage: "<address> [address...]",
		Description: "Addresses are LAN IPs, Tailscale IPs or MagicDNS names, with an\n" +
			"optional :port (default 8486). Every address is tried, and the one that\n" +
			"answers is remembered.",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:  "id",
				Usage: "the fingerprint you expect, as 'psync info' shows it on that machine",
			},
			grantAdminFlag(),
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			addrs := cmd.Args().Slice()
			if len(addrs) == 0 {
				return errors.New("give at least one address")
			}

			if cmd.Bool("grant-admin") {
				err := localOnly(cmd)
				if err != nil {
					return err
				}
			}

			in, err := terminalInput(cmd)
			if err != nil {
				return err
			}

			c, err := clients(cmd)
			if err != nil {
				return err
			}

			probe, err := c.Peers.ProbePeer(ctx, &localv1.ProbePeerRequest{Addresses: addrs})
			if err != nil {
				return fmt.Errorf("reach the peer: %w", err)
			}

			if want := cmd.String("id"); want != "" {
				id, err := identity.ParseID(want)
				if err != nil {
					return err //nolint:wrapcheck // already descriptive
				}

				if id != probe.GetId() {
					return fmt.Errorf("the machine at %s presents %s, not %s",
						probe.GetAddress(), identity.Format(probe.GetId()), identity.Format(id))
				}
			}

			err = confirm(cmd, in, fmt.Sprintf(
				"The machine at %s presents the fingerprint\n\n    %s\n\n"+
					"Check that it matches 'psync info' on that machine. An approved peer\n"+
					"can run code as you here. Approve it?",
				probe.GetAddress(), identity.Format(probe.GetId())))
			if err != nil {
				return err
			}

			res, err := c.Peers.AddPeer(ctx, &localv1.AddPeerRequest{
				Addresses:  addrs,
				Id:         probe.GetId(),
				GrantAdmin: cmd.Bool("grant-admin"),
			})
			if err != nil {
				return fmt.Errorf("add peer: %w", err)
			}

			return printAdded(cmd.Root().Writer, res.GetPeer())
		},
	}
}

func printAdded(w io.Writer, p *localv1.Peer) error {
	var msg string

	switch p.GetState() {
	case localv1.PeerState_PEER_STATE_PAIRED:
		msg = fmt.Sprintf("Paired with %s.\n", displayName(p))
	case localv1.PeerState_PEER_STATE_REQUESTED:
		if p.GetLastSeen() != nil && p.GetLastError() == "" {
			msg = fmt.Sprintf("Asked %s to pair. Accept the request there with:\n\n"+
				"    psync peer accept %s\n", displayName(p), shortID(p.GetId()))
		} else {
			msg = fmt.Sprintf("Approved %s, but could not reach it yet (%s).\n"+
				"psync keeps trying in the background.\n", displayName(p), p.GetLastError())
		}
	case localv1.PeerState_PEER_STATE_UNSPECIFIED, localv1.PeerState_PEER_STATE_PENDING:
		fallthrough
	default:
		msg = fmt.Sprintf("%s is %s.\n", displayName(p), stateName(p.GetState()))
	}

	_, err := io.WriteString(w, msg)
	if err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	return nil
}

func peerAcceptCommand() *cli.Command {
	return &cli.Command{
		Name:      "accept",
		Usage:     "accept a pending pairing request",
		ArgsUsage: idArgs,
		Description: "The ID may be shortened to any unique prefix of at least four\n" +
			"characters, as 'psync peer list' shows it.",
		Flags: []cli.Flag{grantAdminFlag()},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 1 {
				return errors.New("give the ID of one pending peer")
			}

			if cmd.Bool("grant-admin") {
				err := localOnly(cmd)
				if err != nil {
					return err
				}
			}

			in, err := terminalInput(cmd)
			if err != nil {
				return err
			}

			c, err := clients(cmd)
			if err != nil {
				return err
			}

			p, err := resolvePeer(ctx, c, cmd.Args().First(), true)
			if err != nil {
				return err
			}

			err = confirm(cmd, in, fmt.Sprintf(
				"%s asked to pair on %s, from %s, with the fingerprint\n\n    %s\n\n"+
					"Check that it matches 'psync info' on that machine. An approved peer\n"+
					"can run code as you here. Accept it?",
				displayName(p), p.GetRequestedAt().AsTime().Local().Format(time.DateTime),
				strings.Join(p.GetAddresses(), ", "), identity.Format(p.GetId())))
			if err != nil {
				return err
			}

			res, err := c.Peers.AcceptPeer(ctx, &localv1.AcceptPeerRequest{
				Id:         p.GetId(),
				GrantAdmin: cmd.Bool("grant-admin"),
			})
			if err != nil {
				return fmt.Errorf("accept peer: %w", err)
			}

			msg := fmt.Sprintf("Paired with %s.\n", displayName(res.GetPeer()))
			if res.GetPeer().GetState() != localv1.PeerState_PEER_STATE_PAIRED {
				msg = fmt.Sprintf("Accepted %s, but could not reach it yet (%s).\n"+
					"It completes pairing when it next connects.\n",
					displayName(res.GetPeer()), res.GetPeer().GetLastError())
			}

			_, err = io.WriteString(cmd.Root().Writer, msg)
			if err != nil {
				return fmt.Errorf("write output: %w", err)
			}

			return nil
		},
	}
}

func peerForgetCommand() *cli.Command {
	return &cli.Command{
		Name:      "forget",
		Usage:     "remove a peer or decline a pending request",
		ArgsUsage: idArgs,
		Description: "A forgotten peer can no longer reach this machine. If it still has this\n" +
			"machine approved, its next connection shows up as a new pending request.",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 1 {
				return errors.New("give the ID of one peer")
			}

			c, err := clients(cmd)
			if err != nil {
				return err
			}

			p, err := resolvePeer(ctx, c, cmd.Args().First(), false)
			if err != nil {
				return err
			}

			_, err = c.Peers.ForgetPeer(ctx, &localv1.ForgetPeerRequest{Id: p.GetId()})
			if err != nil {
				return fmt.Errorf("forget peer: %w", err)
			}

			_, err = fmt.Fprintf(cmd.Root().Writer, "Forgot %s.\n", displayName(p))
			if err != nil {
				return fmt.Errorf("write output: %w", err)
			}

			return nil
		},
	}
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
	return identity.Format(id[:min(shortIDLength, len(id))])
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}

	return s
}

func displayName(p *localv1.Peer) string {
	if p.GetName() != "" {
		return fmt.Sprintf("%q (%s)", p.GetName(), shortID(p.GetId()))
	}

	return shortID(p.GetId())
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

// resolvePeer finds the one peer whose ID starts with prefix, among
// pending requests only when pendingOnly is set.
func resolvePeer(
	ctx context.Context, c localapi.Clients, prefix string, pendingOnly bool,
) (*localv1.Peer, error) {
	want := strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(prefix))
	if len(want) < 4 {
		return nil, errors.New("give at least four characters of the ID")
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

		if strings.HasPrefix(p.GetId(), want) {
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

// terminalInput returns standard input if it is a terminal. Approving a
// peer needs an interactive confirmation that an agent's shell, which has
// no terminal, cannot give.
func terminalInput(cmd *cli.Command) (io.Reader, error) {
	in := cmd.Root().Reader
	if in == nil {
		in = os.Stdin
	}

	f, ok := in.(*os.File)
	if !ok || !isTerminal(f) {
		return nil, ErrNoTerminal
	}

	return f, nil
}

func isTerminal(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TCGETS)

	return err == nil
}

func confirm(cmd *cli.Command, in io.Reader, question string) error {
	_, err := fmt.Fprintf(cmd.Root().ErrWriter, "%s [y/N] ", question)
	if err != nil {
		return fmt.Errorf("write prompt: %w", err)
	}

	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read answer: %w", err)
	}

	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return nil
	default:
		return ErrNotConfirmed
	}
}
