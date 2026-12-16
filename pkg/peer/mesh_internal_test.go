package peer

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
	"github.com/hugowetterberg/ladulas/pkg/transport"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// pairAs pairs two instances by PIN: listener displays a code for tier and
// joiner types it. Both humans approve, as newInstance's do by default.
func pairAs(t *testing.T, listener, joiner *instance, tier trust.Tier, mesh bool) {
	t.Helper()

	window, _, err := listener.node.beginMeshPairing(tier, mesh)
	if err != nil {
		t.Fatalf("begin pairing: %v", err)
	}

	defer listener.node.closeWindow(window)

	code := &ladulasv1.PairingCode{Version: 1, Pin: string(window.pin)}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := joiner.node.PairWith(ctx, listener.address(), code); err != nil {
		t.Fatalf("pair: %v", err)
	}

	waitPaired(t, listener, joiner.identity.Fingerprint())
	waitPaired(t, joiner, listener.identity.Fingerprint())
}

// waitUnpaired waits for a record to go.
func waitUnpaired(t *testing.T, side *instance, fingerprint string) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for time.Now().Before(deadline) {
		if _, ok := side.store.Peer(fingerprint); !ok {
			return
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatalf("%s still has a record for %s", side.identity.Name(), fingerprint)
}

func tierOf(record *storepb.TrustRecord) trust.Tier {
	return trust.TierFromWire(record.GetTier())
}

// The decision in one test: a trusted machine introduces two machines it is
// paired with, each side's person confirms on that side with no code, and the
// two end up paired with each other, saying who vouched for it.
func TestAnIntroductionPairsTwoTrustedMachines(t *testing.T) {
	desk := newInstance(t, "desk")
	laptop := newInstance(t, "laptop")
	tablet := newInstance(t, "tablet")

	pairAs(t, desk, laptop, trust.TierTrusted, false)
	pairAs(t, desk, tablet, trust.TierTrusted, false)

	before := laptop.human.count()

	pairs, err := desk.node.MeshAll()
	if err != nil {
		t.Fatalf("mesh: %v", err)
	}

	if len(pairs) != 1 {
		t.Fatalf("introduced %v, want the laptop and the tablet", pairs)
	}

	onLaptop := waitPaired(t, laptop, tablet.identity.Fingerprint())
	onTablet := waitPaired(t, tablet, laptop.identity.Fingerprint())

	if tierOf(onLaptop) != trust.TierTrusted || tierOf(onTablet) != trust.TierTrusted {
		t.Errorf("tiers %v and %v, want trusted both ways", tierOf(onLaptop), tierOf(onTablet))
	}

	if !onLaptop.GetMayUseAllKeys() {
		t.Error("an introduced trusted pairing does not lend every key")
	}

	if by := onLaptop.GetIntroducedBy().GetFingerprint(); by != desk.identity.Fingerprint() {
		t.Errorf("the laptop's record says it was introduced by %q", by)
	}

	// The laptop's person was asked, and the card said whose word it was.
	if laptop.human.count() <= before {
		t.Fatal("the laptop's person was never asked")
	}

	card := laptop.human.last().Msg.GetPairing()
	if card.GetIntroducedByName() != "desk" || !card.GetKeyFromCode() {
		t.Errorf("the card said introduced by %q, key from code %v",
			card.GetIntroducedByName(), card.GetKeyFromCode())
	}

	// Meshing again changes nothing: the recipients say they are already paired.
	if _, err := desk.node.MeshAll(); err != nil {
		t.Fatalf("mesh again: %v", err)
	}

	waitOutboxEmpty(t, desk)

	if got := len(laptop.store.PendingPairings()); got != 0 {
		t.Errorf("meshing twice left %d pending pairings on the laptop", got)
	}
}

// A pairing made before the tiers does not stop an introduction: it is
// replaced by a tiered one once both people have confirmed, which is the only
// way such a record could ever come to administer. Meshing over a record that
// already has a tier still changes nothing, which the test above covers.
func TestAnIntroductionReplacesARecordFromBeforeTheTiers(t *testing.T) {
	desk := newInstance(t, "desk")
	laptop := newInstance(t, "laptop")
	tablet := newInstance(t, "tablet")

	pairAs(t, desk, laptop, trust.TierTrusted, false)
	pairAs(t, desk, tablet, trust.TierTrusted, false)
	pairAs(t, laptop, tablet, trust.TierTrusted, false)

	// Take the tier out of the laptop's and the tablet's records of each
	// other, leaving the flags: what a pairing from before the tiers looks
	// like.
	untier(t, laptop, tablet.identity.Fingerprint())
	untier(t, tablet, laptop.identity.Fingerprint())

	if _, err := desk.node.MeshAll(); err != nil {
		t.Fatalf("mesh: %v", err)
	}

	onLaptop := waitTier(t, laptop, tablet.identity.Fingerprint())
	onTablet := waitTier(t, tablet, laptop.identity.Fingerprint())

	if tierOf(onLaptop) != trust.TierTrusted || tierOf(onTablet) != trust.TierTrusted {
		t.Errorf("tiers %v and %v, want trusted both ways", tierOf(onLaptop), tierOf(onTablet))
	}

	if !trust.Administers(onLaptop) {
		t.Error("the replaced record still cannot administer")
	}

	if by := onLaptop.GetIntroducedBy().GetFingerprint(); by != desk.identity.Fingerprint() {
		t.Errorf("the laptop's record says it was introduced by %q", by)
	}

	// Each side's person was asked, as for any introduction.
	if introductionCards(laptop) == 0 || introductionCards(tablet) == 0 {
		t.Error("an old pairing was upgraded without asking anybody")
	}
}

// untier rewrites a record as one paired before the tiers.
func untier(t *testing.T, side *instance, fingerprint string) {
	t.Helper()

	record, ok := side.store.Peer(fingerprint)
	if !ok {
		t.Fatalf("%s has no record for %s", side.identity.Name(), fingerprint)
	}

	// A copy: the store hands out the record it holds, and the node reads it.
	old := proto.CloneOf(record)
	old.Tier = trust.TierToWire(trust.TierUnspecified)

	if err := side.store.PutPeer(old); err != nil {
		t.Fatalf("rewrite the record: %v", err)
	}
}

// waitTier waits for a record to carry a tier of its own.
func waitTier(t *testing.T, side *instance, fingerprint string) *storepb.TrustRecord {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for time.Now().Before(deadline) {
		if record, ok := side.store.Peer(fingerprint); ok &&
			tierOf(record) != trust.TierUnspecified {
			return record
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatalf("%s's record for %s never got a tier", side.identity.Name(), fingerprint)

	return nil
}

// An agent machine takes the trusted machines its approvers introduce without
// asking anybody, because everything it does is decided by those approvers
// already; the trusted side's person still confirms.
func TestAnAgentMachineAcceptsItsApproversIntroductions(t *testing.T) {
	desk := newInstance(t, "desk")
	laptop := newInstance(t, "laptop")
	agent := newInstance(t, "agent")

	pairAs(t, desk, laptop, trust.TierTrusted, false)
	pairAs(t, desk, agent, trust.TierPeerAgent, false)

	// From here on the agent machine's person says no to anything it is shown.
	agent.human.set(denyAnswer("not asked"), nil)
	asked := agent.human.count()

	if _, err := desk.node.MeshAll(); err != nil {
		t.Fatalf("mesh: %v", err)
	}

	onAgent := waitPaired(t, agent, laptop.identity.Fingerprint())
	onLaptop := waitPaired(t, laptop, agent.identity.Fingerprint())

	if tierOf(onAgent) != trust.TierThisAgent {
		t.Errorf("the agent machine recorded the laptop as %v", tierOf(onAgent))
	}

	if tierOf(onLaptop) != trust.TierPeerAgent || onLaptop.GetMayUseAllKeys() {
		t.Errorf("the laptop recorded the agent as %v, all keys %v",
			tierOf(onLaptop), onLaptop.GetMayUseAllKeys())
	}

	if agent.human.count() != asked {
		t.Error("the agent machine asked its person about an introduction")
	}
}

// Two agent machines have nothing to pair for, whoever says so.
func TestAgentMachinesAreNeverIntroduced(t *testing.T) {
	desk := newInstance(t, "desk")
	one := newInstance(t, "one")
	two := newInstance(t, "two")

	pairAs(t, desk, one, trust.TierPeerAgent, false)
	pairAs(t, desk, two, trust.TierPeerAgent, false)

	pairs, err := desk.node.MeshAll()
	if err != nil {
		t.Fatalf("mesh: %v", err)
	}

	if len(pairs) != 0 {
		t.Errorf("introduced %v", pairs)
	}

	// And a recipient refuses one, should a sender send it anyway.
	record, _ := one.store.Peer(desk.identity.Fingerprint())
	twoOnDesk, _ := desk.store.Peer(two.identity.Fingerprint())

	outcome, _ := one.node.acceptIntroduction(record,
		introduction("session", twoOnDesk, trust.TierPeerAgent))
	if outcome != ladulasv1.NoticeOutcome_NOTICE_OUTCOME_REFUSED {
		t.Errorf("an agent machine took another agent machine: %v", outcome)
	}
}

// Pairing a new machine with "bring in my other machines" introduces it to the
// rest, and the new machine takes those introductions without a card each:
// its pairing screen was its person's consent.
func TestPairingWithMeshBringsInTheOthers(t *testing.T) {
	desk := newInstance(t, "desk")
	laptop := newInstance(t, "laptop")
	fresh := newInstance(t, "fresh")

	pairAs(t, desk, laptop, trust.TierTrusted, false)

	pairAs(t, desk, fresh, trust.TierTrusted, true)

	waitPaired(t, fresh, laptop.identity.Fingerprint())
	waitPaired(t, laptop, fresh.identity.Fingerprint())

	// The laptop's person was shown the introduction; the new machine's never
	// was, whatever it would have answered.
	if shown := introductionCards(fresh); shown != 0 {
		t.Errorf("the new machine showed %d introduction cards", shown)
	}

	if shown := introductionCards(laptop); shown != 1 {
		t.Errorf("the laptop showed %d introduction cards, want 1", shown)
	}
}

// introductionCards counts the pairing cards a side's person was shown that
// came from an introduction.
func introductionCards(side *instance) int {
	side.human.mu.Lock()
	defer side.human.mu.Unlock()

	shown := 0

	for _, req := range side.human.seen {
		if req.Msg.GetPairing().GetIntroducedByFingerprint() != "" {
			shown++
		}
	}

	return shown
}

// Revoking a machine on one trusted machine revokes it on the others, and a
// machine that has not heard cannot bring it back by introducing it again.
func TestARevocationTravels(t *testing.T) {
	desk := newInstance(t, "desk")
	laptop := newInstance(t, "laptop")
	lost := newInstance(t, "lost")

	pairAs(t, desk, laptop, trust.TierTrusted, false)
	pairAs(t, desk, lost, trust.TierTrusted, false)
	pairAs(t, laptop, lost, trust.TierTrusted, false)

	lostOnLaptop, _ := laptop.store.Peer(lost.identity.Fingerprint())

	resp, err := desk.node.RevokePeer(context.Background(), connect.NewRequest(
		&ladulasv1.RevokePeerRequest{Peer: lost.identity.Fingerprint()}))
	if err != nil {
		t.Fatalf("revoke: %v", err)
	}

	if resp.Msg.GetTold() != 1 {
		t.Errorf("told %d machines, want the laptop", resp.Msg.GetTold())
	}

	waitUnpaired(t, laptop, lost.identity.Fingerprint())

	if _, revoked := laptop.vault.Revoked(lost.identity.Fingerprint()); !revoked {
		t.Error("the laptop does not remember the revocation")
	}

	// The laptop introducing the lost machine back to the desk, on a pairing
	// older than the revocation, is refused at the desk.
	laptopOnDesk, _ := desk.store.Peer(laptop.identity.Fingerprint())

	outcome, reason := desk.node.acceptIntroduction(laptopOnDesk,
		introduction("again", lostOnLaptop, trust.TierTrusted))
	if outcome != ladulasv1.NoticeOutcome_NOTICE_OUTCOME_REFUSED {
		t.Errorf("a revoked machine was introduced back: %v (%s)", outcome, reason)
	}
}

// A phone cannot be dialled, so it collects what is waiting for it on its
// poll, and settles with the machine it was introduced to by dialling it.
func TestAPhoneCollectsItsIntroductions(t *testing.T) {
	desk := newInstance(t, "desk")
	laptop := newInstance(t, "laptop")
	phone := newPhone(t, "phone")

	pairAs(t, desk, laptop, trust.TierTrusted, false)
	pairAs(t, desk, phone, trust.TierTrusted, false)

	if _, err := desk.node.MeshAll(); err != nil {
		t.Fatalf("mesh: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := phone.node.Collect(ctx, 10*time.Millisecond); err != nil {
		t.Fatalf("collect: %v", err)
	}

	waitPaired(t, phone, laptop.identity.Fingerprint())
	waitPaired(t, laptop, phone.identity.Fingerprint())
}

func waitOutboxEmpty(t *testing.T, side *instance) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for time.Now().Before(deadline) {
		if len(side.vault.QueuedNotices("")) == 0 {
			return
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatalf("%s still has %d notices queued",
		side.identity.Name(), len(side.vault.QueuedNotices("")))
}

// Two phones are never introduced: neither listens, so a pairing between them
// could be agreed on both screens and never settled. A recipient phone refuses
// one should a sender send it anyway, and a pairing introduced before that rule
// is ended by the phone's own loop rather than left waiting.
func TestTwoPhonesAreNeverIntroduced(t *testing.T) {
	desk := newInstance(t, "desk")
	one := newPhone(t, "one")
	two := newPhone(t, "two")

	pairAs(t, desk, one, trust.TierTrusted, false)
	pairAs(t, desk, two, trust.TierTrusted, false)

	pairs, err := desk.node.MeshAll()
	if err != nil {
		t.Fatalf("mesh: %v", err)
	}

	if len(pairs) != 0 {
		t.Errorf("introduced %v", pairs)
	}

	deskOnOne, _ := one.store.Peer(desk.identity.Fingerprint())
	twoOnDesk, _ := desk.store.Peer(two.identity.Fingerprint())

	outcome, reason := one.node.acceptIntroduction(deskOnOne,
		introduction("session", twoOnDesk, trust.TierTrusted))
	if outcome != ladulasv1.NoticeOutcome_NOTICE_OUTCOME_REFUSED {
		t.Errorf("a phone took another phone: %v (%s)", outcome, reason)
	}

	// The state the rule came too late for: both sides agreed.
	err = one.store.PutPendingPairing(&storepb.PendingPairing{
		SessionId:         "stuck",
		Fingerprint:       two.identity.Fingerprint(),
		Name:              "two",
		IdentityPublicKey: twoOnDesk.GetIdentityPublicKey(),
		OurAnswer:         ladulasv1.PairingAnswer_PAIRING_ANSWER_ACCEPTED,
		IntroducedBy: &storepb.IntroducedBy{
			Fingerprint: desk.identity.Fingerprint(),
			Name:        "desk",
		},
	})
	if err != nil {
		t.Fatalf("write the pending pairing: %v", err)
	}

	one.node.convergeOnce(context.Background())

	if _, pending := one.store.PendingPairing(two.identity.Fingerprint()); pending {
		t.Error("a pairing two phones could never settle is still waiting")
	}
}

// A phone is still introduced to a machine that listens.
func TestAPhoneIsIntroducedToAMachineThatListens(t *testing.T) {
	desk := newInstance(t, "desk")
	laptop := newInstance(t, "laptop")
	phone := newPhone(t, "phone")

	pairAs(t, desk, laptop, trust.TierTrusted, false)
	pairAs(t, desk, phone, trust.TierTrusted, false)

	pairs, err := desk.node.MeshAll()
	if err != nil {
		t.Fatalf("mesh: %v", err)
	}

	if len(pairs) != 1 {
		t.Errorf("introduced %v, want the phone and the laptop", pairs)
	}
}

// A newer introduction from the same introducer replaces the half of an older
// one still waiting. Until 2026-12-16 the waiting half answered "already under
// way", so a machine that kept the half of one session while the other side
// had lost it — dropped when it asked about a session the first had never
// heard of — could never be introduced again, by anybody's mesh.
func TestANewerIntroductionReplacesAStrandedHalf(t *testing.T) {
	desk := newInstance(t, "desk")
	laptop := newInstance(t, "laptop")
	tablet := newInstance(t, "tablet")

	pairAs(t, desk, laptop, trust.TierTrusted, false)
	pairAs(t, desk, tablet, trust.TierTrusted, false)

	tabletOnDesk, _ := desk.store.Peer(tablet.identity.Fingerprint())

	// The laptop's half of a session the tablet no longer holds.
	err := laptop.store.PutPendingPairing(&storepb.PendingPairing{
		SessionId:         "stranded",
		Fingerprint:       tablet.identity.Fingerprint(),
		Name:              "tablet",
		IdentityPublicKey: tabletOnDesk.GetIdentityPublicKey(),
		Addresses:         tabletOnDesk.GetAddresses(),
		MayApprove:        true,
		MayRequest:        true,
		KeyFromCode:       true,
		OurAnswer:         ladulasv1.PairingAnswer_PAIRING_ANSWER_ACCEPTED,
		IntroducedBy: &storepb.IntroducedBy{
			Fingerprint: desk.identity.Fingerprint(),
			Name:        "desk",
		},
	})
	if err != nil {
		t.Fatalf("write the stranded half: %v", err)
	}

	if _, err := desk.node.MeshAll(); err != nil {
		t.Fatalf("mesh: %v", err)
	}

	waitPaired(t, laptop, tablet.identity.Fingerprint())
	waitPaired(t, tablet, laptop.identity.Fingerprint())
}

// Two introductions crossing are not a pairing ending. A machine asked about
// a session it has not heard of yet, while it holds an older one with the
// same machine, says the pairing is under way rather than gone. Until
// 2026-12-16 it said gone, the asker dropped the newer half, and when the
// newer half reached the machine it was approved there with nobody waiting
// at the other end.
func TestACrossedIntroductionIsNotGone(t *testing.T) {
	desk := newInstance(t, "desk")
	laptop := newInstance(t, "laptop")
	tablet := newInstance(t, "tablet")

	pairAs(t, desk, laptop, trust.TierTrusted, false)
	pairAs(t, desk, tablet, trust.TierTrusted, false)

	laptopOnDesk, _ := desk.store.Peer(laptop.identity.Fingerprint())
	tabletOnDesk, _ := desk.store.Peer(tablet.identity.Fingerprint())

	half := func(side *instance, subject *storepb.TrustRecord, session string) {
		t.Helper()

		err := side.store.PutPendingPairing(&storepb.PendingPairing{
			SessionId:         session,
			Fingerprint:       subject.GetFingerprint(),
			Name:              subject.GetName(),
			IdentityPublicKey: subject.GetIdentityPublicKey(),
			Addresses:         subject.GetAddresses(),
			MayApprove:        true,
			MayRequest:        true,
			KeyFromCode:       true,
			OurAnswer:         ladulasv1.PairingAnswer_PAIRING_ANSWER_ACCEPTED,
			IntroducedBy: &storepb.IntroducedBy{
				Fingerprint: desk.identity.Fingerprint(),
				Name:        "desk",
			},
		})
		if err != nil {
			t.Fatalf("write a half: %v", err)
		}
	}

	// The tablet holds an older session; the laptop has the newer one's
	// half, and asks before the tablet's has arrived.
	half(tablet, laptopOnDesk, "older")
	half(laptop, tabletOnDesk, "newer")

	// An older caller names only its own session, and is told the pairing is
	// under way rather than gone.
	resp, err := tablet.node.settlePairingReply(
		&transport.PeerIdentity{
			PublicKey:   laptop.identity.PublicKey(),
			Fingerprint: laptop.identity.Fingerprint(),
		},
		&ladulasv1.SettlePairingRequest{SessionId: "newer"})
	if err != nil {
		t.Fatalf("settle as an older caller: %v", err)
	}

	if resp.GetState() != ladulasv1.PairingRecordState_PAIRING_RECORD_STATE_PENDING {
		t.Fatalf("an older caller was told %v about a crossed introduction", resp.GetState())
	}

	// A newer one is matched by identity (decision CF): the two halves are
	// one pairing, and it completes on both sides. Until decision CF this
	// test asserted only that the laptop kept its half.
	laptop.node.convergeOnce(context.Background())

	if _, paired := laptop.store.Peer(tablet.identity.Fingerprint()); !paired {
		t.Fatal("the laptop did not pair with the tablet across two sessions")
	}

	if _, paired := tablet.store.Peer(laptop.identity.Fingerprint()); !paired {
		t.Fatal("the tablet did not pair with the laptop across two sessions")
	}
}
