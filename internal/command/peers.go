package command

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"connectrpc.com/connect"
	"github.com/urfave/cli/v3"

	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/pkg/approval"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// The peer commands talk to the running instance rather than to the store.
//
// Some of them could not be done any other way: pairing needs the listener the
// daemon owns and a confirmation that reaches the terminal that started it, and
// revoking has to drop the connection the peer is holding, which only the
// process holding it can do. The rest — listing, renaming, changing directions
// — go the same way for the reason §14 gives for everything else: the trust
// records live in the store, and the instance owns the store.

func peersCommand() *cli.Command {
	return &cli.Command{
		Name:  "peers",
		Usage: "list, adjust and revoke paired instances",
		Commands: []*cli.Command{
			peersListCommand(),
			peersAllowCommand(),
			peersRenameCommand(),
			peersRevokeCommand(),
		},
	}
}

func peersListCommand() *cli.Command {
	return &cli.Command{
		Name:  "list",
		Usage: "list paired instances and whether they can be reached",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			peers, err := listPeers(ctx, cmd)
			if err != nil {
				return err
			}

			if len(peers) == 0 {
				fmt.Println("No paired instances yet. " +
					"`ladulas pair --listen --tier <trusted|agent|this-agent>`" +
					" on one machine and `ladulas pair --address <host:port> --pin <PIN>`" +
					" on the other.")

				return nil
			}

			w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)

			fmt.Fprintln(w, "NAME\tFINGERPRINT\tTIER\tDIRECTION\tKEYS\tSTATE\tTUNNEL\tADDRESSES")

			for _, peer := range peers {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
					peer.GetName(), peer.GetFingerprint(),
					peerTierWord(peer),
					directionWord(peer.GetMayApprove(), peer.GetMayRequest()),
					keyWord(peer),
					peerState(peer),
					tunnelWord(peer),
					strings.Join(peer.GetAddresses(), " "))
			}

			if err := w.Flush(); err != nil {
				return fmt.Errorf("write table: %w", err)
			}

			return nil
		},
	}
}

// listPeers asks the running instance, which is the only thing that knows
// whether a peer is reachable — and, since the trust records live in the store,
// the only thing that can list them at all.
func listPeers(
	ctx context.Context, cmd *cli.Command,
) ([]*ladulasv1.PeerStatus, error) {
	live, err := fetchStatus(ctx, cmd)
	if err != nil {
		return nil, requireInstance(cmd, err)
	}

	if live.GetLockState() == ladulasv1.LockState_LOCK_STATE_SEALED {
		// The trust records are inside the store, so a sealed instance has
		// nothing to list. Saying "no peers" would be a lie of exactly the kind
		// that costs an evening (§10).
		return nil, cli.Exit(errSealedStore.Error(), 1)
	}

	if live.GetLockState() == ladulasv1.LockState_LOCK_STATE_UNINITIALIZED {
		return nil, cli.Exit(errNoStoreYet.Error(), 1)
	}

	return live.GetPeers(), nil
}

// errSealedStore is what every listing says when the running instance cannot
// read its own store.
var errSealedStore = errors.New(
	"the store is sealed, so there is nothing to list; run `ladulas unlock`")

// errNoStoreYet is the other reason there is nothing to list, and the one with
// a different remedy.
var errNoStoreYet = errors.New(
	"this instance has no store yet; run `ladulas init` to create one")

// offline reports whether an error means there is nothing listening, as
// distinct from an instance that answered with a refusal.
func offline(err error) bool {
	if errors.Is(err, localapi.ErrNoInstance) {
		return true
	}

	// A build with peering switched off serves no control service, which is a
	// different thing from no instance at all but has the same remedy.
	return connect.CodeOf(err) == connect.CodeUnimplemented ||
		connect.CodeOf(err) == connect.CodeUnavailable
}

// peerTierWord is the peer's tier from this side (decision BF), marked when the
// record predates tiers and was read from its flags, because such a record is
// not admitted to remote administration whatever the flags say.
func peerTierWord(peer *ladulasv1.PeerStatus) string {
	tier := trust.TierFromWire(peer.GetTier())

	var word string

	switch tier {
	case trust.TierTrusted:
		word = "trusted"
	case trust.TierPeerAgent:
		word = "agent machine"
	case trust.TierThisAgent:
		word = "trusted (we are the agent)"
	case trust.TierUnspecified:
		return "none"
	}

	if !peer.GetAdministers() && tier != trust.TierPeerAgent {
		word += ", paired before tiers"
	}

	return word
}

func directionWord(mayApprove, mayRequest bool) string {
	switch {
	case mayApprove && mayRequest:
		return "both"
	case mayApprove:
		return "approves for us"
	case mayRequest:
		return "asks us"
	default:
		return "none"
	}
}

// keyWord says how much of this instance's key material a peer may borrow.
func keyWord(peer *ladulasv1.PeerStatus) string {
	switch {
	case peer.GetAllKeys():
		return "all"
	case len(peer.GetAllowedKeys()) == 0:
		return "none"
	default:
		return fmt.Sprintf("%d", len(peer.GetAllowedKeys()))
	}
}

// peerState is trust.DescribeStatus. The words are that package's so that a
// listing here and a pill in the window cannot disagree about whether a phone
// in somebody's pocket is missing.
func peerState(peer *ladulasv1.PeerStatus) string {
	return trust.DescribeStatus(peer, time.Now())
}

// peersAllowCommand sets a peer's permissions from the flags, and the flags
// describe the state wanted rather than a change to make: a call that leaves
// --key out takes away whatever keys the peer had. That is worth a sentence in
// the usage, because the alternative — flags that only ever add — makes taking
// a permission away something you cannot do at all.
func peersAllowCommand() *cli.Command {
	return &cli.Command{
		Name: "allow",
		Usage: "set what a peer may do: --approve lets it approve for this " +
			"instance, --request lets it ask this instance to approve, and " +
			"--key lets it sign with one of this instance's keys. The flags say " +
			"what the peer may do afterwards, so anything left out is withdrawn",
		ArgsUsage: "<name or fingerprint>",
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  "approve",
				Usage: "the peer may approve signing requests for this instance",
			},
			&cli.BoolFlag{
				Name:  "request",
				Usage: "the peer may ask this instance to approve its requests",
			},
			&cli.StringSliceFlag{
				Name: "key",
				Usage: "a key the peer may ask this instance to sign with, " +
					"by `label` or fingerprint. Repeatable",
			},
			&cli.BoolFlag{
				Name: "all-keys",
				Usage: "the peer may sign with every key this instance holds, " +
					"including keys generated later",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			ref := cmd.Args().First()
			if ref == "" {
				return cli.Exit(
					"Usage: ladulas peers allow <name or fingerprint> "+
						"[--approve] [--request] [--key <label>] [--all-keys]", 1)
			}

			directions := trust.Directions{
				MayApprove:  cmd.Bool("approve"),
				MayRequest:  cmd.Bool("request"),
				AllowedKeys: cmd.StringSlice("key"),
				AllKeys:     cmd.Bool("all-keys"),
			}

			client := controlClient(cmd)

			resp, err := client.Control().SetPeerDirections(ctx,
				connect.NewRequest(&ladulasv1.SetPeerDirectionsRequest{
					Peer:        ref,
					MayApprove:  directions.MayApprove,
					MayRequest:  directions.MayRequest,
					AllowedKeys: directions.AllowedKeys,
					AllKeys:     directions.AllKeys,
				}))
			if err != nil {
				return requireInstance(cmd, err)
			}

			printAllowed(resp.Msg.GetPeer().GetName(),
				directions, resp.Msg.GetPeer().GetAllowedKeys())

			return nil
		},
	}
}

func printAllowed(name string, directions trust.Directions, keys []string) {
	fmt.Printf("%s now %s\n", name,
		trust.Describe(directions.MayApprove, directions.MayRequest))

	switch {
	case directions.AllKeys:
		fmt.Println("It may sign with every key this instance holds.")
	case len(keys) == 0:
		fmt.Println("It may not sign with any of this instance's keys.")
	default:
		fmt.Printf("It may sign with %s\n", strings.Join(keys, ", "))
	}
}

func peersRenameCommand() *cli.Command {
	return &cli.Command{
		Name: "rename",
		Usage: "change the name a peer is known by here; " +
			"the name is this side's own label and nobody else sees it",
		ArgsUsage: "<name or fingerprint> <new name>",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			ref := cmd.Args().Get(0)
			name := cmd.Args().Get(1)

			if ref == "" || name == "" {
				return cli.Exit(
					"Usage: ladulas peers rename <name or fingerprint> <new name>", 1)
			}

			client := controlClient(cmd)

			resp, err := client.Control().RenamePeer(ctx,
				connect.NewRequest(&ladulasv1.RenamePeerRequest{
					Peer: ref,
					Name: name,
				}))
			if err != nil {
				return requireInstance(cmd, err)
			}

			fmt.Printf("%s is now %s\n",
				resp.Msg.GetPeer().GetFingerprint(), resp.Msg.GetPeer().GetName())

			return nil
		},
	}
}

func peersRevokeCommand() *cli.Command {
	return &cli.Command{
		Name: "revoke",
		Usage: "forget a peer and drop the connection it is holding, and tell " +
			"the other machines this one is trusted for to forget it too; " +
			"the peer is not asked",
		ArgsUsage: "<name or fingerprint>",
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  "local-only",
				Usage: "revoke it on this machine only, without telling the others",
			},
			&cli.BoolFlag{
				Name:  "cascade",
				Usage: "revoke as well the machines it introduced here",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			ref := cmd.Args().First()
			if ref == "" {
				return cli.Exit("Usage: ladulas peers revoke [--local-only] "+
					"[--cascade] <name or fingerprint>", 1)
			}

			client := controlClient(cmd)

			resp, err := client.Control().RevokePeer(ctx,
				connect.NewRequest(&ladulasv1.RevokePeerRequest{
					Peer:      ref,
					LocalOnly: cmd.Bool("local-only"),
					Cascade:   cmd.Bool("cascade"),
				}))
			if err != nil {
				return requireInstance(cmd, err)
			}

			fmt.Printf("Revoked %s and dropped its connections.\n",
				resp.Msg.GetFingerprint())

			if cascaded := resp.Msg.GetCascaded(); len(cascaded) > 0 {
				fmt.Printf("Also revoked what it introduced: %s.\n",
					strings.Join(cascaded, ", "))
			}

			if told := resp.Msg.GetTold(); told > 0 {
				fmt.Printf("Told %d other machines to forget it; a machine that "+
					"cannot be reached now is told when it next is.\n", told)
			}

			if introduced := resp.Msg.GetIntroduced(); len(introduced) > 0 {
				fmt.Printf("It introduced %s here, which are still paired. "+
					"`ladulas peers revoke --cascade` revokes those too.\n",
					strings.Join(introduced, ", "))
			}

			return nil
		},
	}
}

// meshCommand introduces the machines this one is trusted for to each other
// (decision BV).
func meshCommand() *cli.Command {
	return &cli.Command{
		Name: "mesh",
		Usage: "introduce the machines this one is trusted for to each other: " +
			"trusted machines to each other, and agent machines to every " +
			"trusted machine. Each trusted machine's person confirms on " +
			"that machine; agent machines accept",
		Flags: []cli.Flag{
			&cli.StringSliceFlag{
				Name: "again",
				Usage: "ask one pair again on purpose, naming both machines " +
					"(`--again a --again b`): a new introduction of the two " +
					"that overrules a \"no\" either remembers. A plain run " +
					"never asks a pair that said no again",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			client := controlClient(cmd)

			again := cmd.StringSlice("again")
			if len(again) != 0 && len(again) != 2 {
				return errors.New("--again names exactly two machines")
			}

			resp, err := client.Control().Mesh(ctx,
				connect.NewRequest(&ladulasv1.MeshRequest{Again: again}))
			if err != nil {
				return requireInstance(cmd, err)
			}

			pairs := resp.Msg.GetPairs()
			if len(again) == 2 {
				fmt.Printf("Introduced %s again.\n", pairs[0])

				return nil
			}

			if len(pairs) == 0 {
				fmt.Println("Nothing to introduce: this machine is trusted for " +
					"fewer than two machines that may be paired with each other.")

				return nil
			}

			fmt.Printf("Introduced %d pairs:\n", len(pairs))

			for _, pair := range pairs {
				fmt.Printf("  %s\n", pair)
			}

			fmt.Println("Each pair keeps one introduction across runs, so " +
				"running this again changes nothing for a pair under way. A " +
				"machine that cannot be reached now is told when it next is; " +
				"`ladulas pairings list` on each shows what is waiting.")

			return nil
		},
	}
}

// The side that displays the code says which tier the pairing puts the two
// machines in, and the side that uses one says nothing (decision BF, which kept
// this much of AD). Both records come out of that one answer, which is why
// `--tier` is on `--listen` and is required there: pairing used to be two
// independent declarations with nothing making them agree, and the way that
// failed was an instance granting "may approve for me" to a machine with nobody
// at it — a pairing that vetoed every request instead of answering one (bugs/,
// decision AC). `--intent` is AD's spelling of the same flag, still read.
func pairCommand() *cli.Command {
	return &cli.Command{
		Name: "pair",
		Usage: "pair with another instance: --listen --tier <tier> to " +
			"display a PIN, or --join to pick a machine showing one on the " +
			"local network and type its PIN",
		ArgsUsage: "[host:port]",
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  "listen",
				Usage: "display a pairing PIN and wait for the other instance",
			},
			&cli.BoolFlag{
				Name: "join",
				Usage: "list the machines on the local network showing a " +
					"pairing PIN, pick one, and type its PIN",
			},
			&cli.StringFlag{
				Name: "address",
				Usage: "`host:port` of the instance displaying the PIN, for " +
					"when --join does not find it; the same as giving it as " +
					"the argument",
			},
			&cli.StringFlag{
				Name:  "pin",
				Usage: "the six-digit PIN the other instance is displaying",
			},
			&cli.StringFlag{
				Name: "code",
				Usage: "the full code the other instance printed, which needs " +
					"no address; or the ten-character code an older version " +
					"displays",
			},
			&cli.StringFlag{
				Name:    "tier",
				Aliases: []string{"intent"},
				Usage: "which tier the pairing puts the machines in, on the " +
					"side displaying the code: `trusted` (both machines are " +
					"trusted), `agent` (the machine that joins is an agent " +
					"machine) or `this-agent` (this one is). It settles both " +
					"sides; changing it later means removing the peer and " +
					"pairing again. AD's approver, requester and mutual are " +
					"still read",
			},
			&cli.BoolFlag{
				Name: "no-mesh",
				Usage: "on the side displaying the code: do not bring in the " +
					"two machines' other machines once they are paired " +
					"(decision BV). Without it each side introduces the other " +
					"to the machines it is trusted for",
			},
			&cli.BoolFlag{
				Name:  "yes",
				Usage: "answer the confirmation automatically; for scripts only",
			},
		},
		Action: runPair,
	}
}

// pairUsage is both ways in, because somebody who got the command wrong is as
// likely to be on either machine.
const pairUsage = "Usage: ladulas pair --listen --tier <trusted|agent|this-agent>, " +
	"or ladulas pair --join, " +
	"or ladulas pair --address <host:port> --pin <PIN>, " +
	"or ladulas pair --code <full code>"

func runPair(ctx context.Context, cmd *cli.Command) error {
	client := controlClient(cmd)
	listening := cmd.Bool("listen")

	address := cmd.String("address")
	if positional := cmd.Args().First(); positional != "" {
		if address != "" && address != positional {
			return cli.Exit("Give the address once: as the argument or as "+
				"--address, not both.", 1)
		}

		address = positional
	}

	if !listening && cmd.String("tier") != "" {
		return cli.Exit(
			"The machine displaying the code says which tier the pairing is. "+
				"Run `ladulas pair --listen --tier <trusted|agent|this-agent>` "+
				"there; this side confirms what it chose.", 1)
	}

	// The PIN and a code are two ways of saying one thing, and a command line
	// carrying both is one where somebody is unsure which they were shown.
	// Typing a PIN means one attempt (decision AV), so this asks rather than
	// guessing which one to spend it on.
	pin, code := cmd.String("pin"), cmd.String("code")
	if pin != "" && code != "" {
		return cli.Exit("Give the PIN or the code, not both.", 1)
	}

	if pin != "" {
		parsed, err := trust.ParsePIN(pin)
		if err != nil {
			return cli.Exit("A pairing PIN is the six digits the other machine "+
				"is showing.", 1)
		}

		code = string(parsed)
	}

	if cmd.Bool("join") {
		if listening || address != "" || cmd.String("code") != "" {
			return cli.Exit("--join finds the machine by itself: give it no "+
				"address and no code, and run --listen on the other machine.", 1)
		}

		return runJoin(ctx, cmd, client, trust.PIN(code))
	}

	var (
		stream *connect.ServerStreamForClient[ladulasv1.PairingProgress]
		err    error
	)

	switch {
	case listening:
		tier, parseErr := trust.ParseTier(cmd.String("tier"))
		if parseErr != nil {
			return cli.Exit(pairTierUsage, 1)
		}

		stream, err = client.Control().BeginPairing(ctx,
			connect.NewRequest(&ladulasv1.BeginPairingRequest{
				Tier: trust.TierToWire(tier),
				Mesh: !cmd.Bool("no-mesh"),
			}))
	case code != "":
		stream, err = client.Control().PairWithPeer(ctx,
			connect.NewRequest(&ladulasv1.PairWithPeerRequest{
				Address: address,
				Code:    code,
			}))
	default:
		return cli.Exit(pairUsage, 1)
	}

	if err != nil {
		return requireInstance(cmd, err)
	}

	defer func() {
		_ = stream.Close()
	}()

	return followPairing(ctx, cmd, client, stream, nil)
}

// pairTierUsage is the question rather than a complaint about the answer: a
// missing tier and a misspelled one are the same situation, which is somebody
// who has not been told that this is the thing a pairing decides.
const pairTierUsage = `Say which tier the pairing puts the two machines in:

  --tier trusted      both are trusted: they approve for each other, use each
                      other's keys and may administer each other
  --tier agent        the machine that joins is an agent machine: it holds
                      nothing and asks this one for everything credentialed
  --tier this-agent   this machine is the agent machine, and the one that
                      joins is trusted

Whichever you choose settles both sides, so the machine that joins is not
asked again. Changing it later means removing the peer and pairing again.`

// followPairing prints the exchange as it happens and answers the confirmation.
// first, when set, is called once the instance has said anything at all, which
// is how a join from the list knows it no longer needs the list.
func followPairing(
	ctx context.Context,
	cmd *cli.Command,
	client *localapi.Client,
	stream *connect.ServerStreamForClient[ladulasv1.PairingProgress],
	first func(),
) error {
	for stream.Receive() {
		progress := stream.Msg()

		if first != nil {
			first()
			first = nil
		}

		switch progress.GetKind() {
		case ladulasv1.PairingProgressKind_PAIRING_PROGRESS_KIND_CODE:
			printPairingCode(progress)
		case ladulasv1.PairingProgressKind_PAIRING_PROGRESS_KIND_ATTEMPT:
			printAttempt(progress.GetAttempt())
		case ladulasv1.PairingProgressKind_PAIRING_PROGRESS_KIND_CONFIRM:
			if err := answerConfirmation(ctx, cmd, client, progress); err != nil {
				return err
			}
		case ladulasv1.PairingProgressKind_PAIRING_PROGRESS_KIND_DONE:
			printPaired(progress.GetPeer())

			return nil
		case ladulasv1.PairingProgressKind_PAIRING_PROGRESS_KIND_WAITING:
			describePairingWait(progress.GetMessage())

			return nil
		case ladulasv1.PairingProgressKind_PAIRING_PROGRESS_KIND_FAILED:
			return cli.Exit("Not paired: "+progress.GetMessage(), 1)
		case ladulasv1.PairingProgressKind_PAIRING_PROGRESS_KIND_UNSPECIFIED:
		}
	}

	if err := stream.Err(); err != nil {
		return fmt.Errorf("pairing: %w", err)
	}

	return nil
}

func printPairingCode(progress *ladulasv1.PairingProgress) {
	pin := trust.PIN(progress.GetPin())

	fmt.Printf("PIN            %s\n", pin.Display())

	if addresses := progress.GetListenAddresses(); len(addresses) > 0 {
		fmt.Printf("Address        %s\n", strings.Join(addresses, "\n               "))
	}

	if expires := progress.GetExpiresAt(); expires != nil {
		fmt.Printf("Valid until    %s, once, %d attempts\n",
			expires.AsTime().Local().Format(time.Kitchen), trust.MaxAttempts)
	}

	// What was chosen here, said back, because it is the whole of what the
	// other machine is about to agree to and nobody there gets to change it
	// (decision AD).
	if tier := trust.TierFromWire(
		progress.GetTier()); tier != trust.TierUnspecified {
		fmt.Printf("The machine that joins %s\n", tier.Describe())
	}

	// Whether the other machine will find this one by itself, said before the
	// instructions that depend on it (decision AW).
	if announcement := progress.GetAnnouncement(); announcement != "" {
		fmt.Printf("%s.\n", strings.TrimSuffix(announcement, "."))
	}

	// And whether the full code reaches it from another network, through the
	// pairing server, or why not (decision AZ).
	if offNetwork := progress.GetOffNetwork(); offNetwork != "" {
		fmt.Printf("%s.\n", strings.TrimSuffix(offNetwork, "."))
	}

	fmt.Println()
	fmt.Println("On the other machine, pick this one from the list and type the PIN:")
	fmt.Println("  ladulas pair --join")
	fmt.Println()
	fmt.Println("Or, if it does not show up there:")
	fmt.Printf("  ladulas pair --address %s --pin %s\n",
		firstAddress(progress.GetListenAddresses()), string(pin))

	// The full code is what a QR carries (§7): the PIN, this instance's
	// identity key and its addresses, so the far side pins before it connects
	// and there is nothing left for a person to compare character by
	// character. It is printed rather than drawn because a headless box's
	// terminal is not somewhere Ladulås gets to choose the pixels; feeding it
	// to qrencode is what turns it into something a phone camera can read.
	if full := progress.GetFullCode(); full != "" {
		fmt.Println()
		fmt.Println("On a phone, scan this — or paste it with --code, which " +
			"needs no address:")
		fmt.Printf("  %s\n", full)
		fmt.Println()
		fmt.Printf("  qrencode -t ansiutf8 %q\n", full)
	}

	// An older instance cannot take the PIN, and is the one thing the
	// ten-character code is still for (decision AV).
	if code := progress.GetCode(); code != "" {
		fmt.Println()
		fmt.Println("From an older version of Ladulås:")
		fmt.Printf("  ladulas pair %s --code %s\n",
			firstAddress(progress.GetListenAddresses()), code)
	}

	fmt.Println()
	fmt.Println("Waiting…")
}

// printAttempt is a failed attempt at the displayed code, said where it came
// from, because a PIN is readable across a room and this is how the person at
// this screen finds out somebody else is trying it (decision AV).
func printAttempt(attempt *ladulasv1.PairingAttempt) {
	fmt.Printf("A failed attempt from %s: %s.\n",
		attempt.GetSource(), attempt.GetOutcome())
}

func firstAddress(addresses []string) string {
	if len(addresses) == 0 {
		return "<host:port>"
	}

	return addresses[0]
}

// answerConfirmation shows both fingerprints and asks.
//
// Both, because the whole integrity story of a pairing is that the two screens
// agree: a prompt showing only the other side's fingerprint gives the user
// nothing to compare it against.
func answerConfirmation(
	ctx context.Context,
	cmd *cli.Command,
	client *localapi.Client,
	progress *ladulasv1.PairingProgress,
) error {
	msg := progress.GetConfirmation()
	pairing := msg.GetPairing()

	fmt.Println()
	fmt.Println(approval.RenderPrompt(msg).Text())
	fmt.Println()
	fmt.Printf("  This instance   %s (%s)\n",
		pairing.GetLocalName(), pairing.GetLocalFingerprint())
	fmt.Printf("  The other one   %s (%s)\n",
		pairing.GetPeerName(), pairing.GetPeerFingerprint())
	fmt.Println()
	fmt.Println("  Both machines should be showing these two fingerprints.")

	switch by := pairing.GetIntroducedByName(); {
	case by != "":
		fmt.Printf("  %s introduced this machine. There is no code: its "+
			"fingerprint is the one %s has for it.\n", by, by)
	case pairing.GetKeyFromCode():
		fmt.Println("  The code carried the other instance's identity, " +
			"so it has already been checked.")
	}

	// What else knocked while the code was up. It is the reason to look harder
	// at the name and the address above before agreeing (decision AV).
	if attempts := pairing.GetFailedAttempts(); len(attempts) > 0 {
		fmt.Printf("\n  %s failed before this one:\n",
			plural(len(attempts), "attempt"))

		for _, attempt := range attempts {
			fmt.Printf("    %s  %s\n", attempt.GetSource(), attempt.GetOutcome())
		}
	}

	fmt.Printf("\n  It %s\n",
		trust.Describe(pairing.GetPeerMayApprove(), pairing.GetPeerMayRequest()))

	// The side that used a code did not choose this, and saying so is what
	// makes the sentence above readable: it is not a summary of a flag typed
	// here, it is what the machine displaying the code decided (decision AD).
	if pairing.GetInitiatedLocally() {
		fmt.Printf("  %s chose that when it displayed the code. "+
			"Changing it means pairing again.\n", pairing.GetPeerName())
	}

	fmt.Println()

	accepted := cmd.Bool("yes")

	if !accepted {
		fmt.Print("Pair with it? [y/N] ")

		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			return fmt.Errorf("read the answer: %w", err)
		}

		answer := strings.TrimSpace(strings.ToLower(line))
		accepted = answer == "y" || answer == "yes"
	}

	_, err := client.Control().AnswerPairing(ctx,
		connect.NewRequest(&ladulasv1.AnswerPairingRequest{
			RequestId: msg.GetRequestId(),
			Accepted:  accepted,
			Reason:    "answered at the command line",
		}))
	if err != nil {
		return fmt.Errorf("send the answer: %w", err)
	}

	return nil
}

func printPaired(peer *ladulasv1.PeerStatus) {
	fmt.Printf("\nPaired with %s (%s).\n",
		peer.GetName(), peer.GetFingerprint())
	fmt.Printf("It %s\n",
		trust.Describe(peer.GetMayApprove(), peer.GetMayRequest()))
}

// tunnelWord is the tunnel's word for a peer, as the daemon chose it from the
// one set decision AX defines (trust.DescribeTunnel), or a dash from a daemon
// too old to say.
func tunnelWord(peer *ladulasv1.PeerStatus) string {
	if word := peer.GetTunnel(); word != "" {
		return word
	}

	return "-"
}
