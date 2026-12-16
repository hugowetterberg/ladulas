package peer

import (
	"context"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
	"github.com/hugowetterberg/ladulas/pkg/transport"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// waitLedger polls a condition for up to ten seconds.
func waitLedger(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for time.Now().Before(deadline) {
		if cond() {
			return
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatalf("timed out waiting: %s", what)
}

// record is one side's record of another, which the test requires to exist.
func record(t *testing.T, side *instance, of *instance) *storepb.TrustRecord {
	t.Helper()

	held, ok := side.store.Peer(of.identity.Fingerprint())
	if !ok {
		t.Fatalf("%s has no record of %s", side.identity.Name(), of.identity.Name())
	}

	return held
}

func paired(side, with *instance) bool {
	held, ok := side.store.Peer(with.identity.Fingerprint())

	return ok && held.GetFingerprint() == with.identity.Fingerprint()
}

func pendingOn(side, with *instance) (*storepb.PendingPairing, bool) {
	return side.node.pendingWith(with.identity.Fingerprint())
}

// Meshing twice is one introduction, not two: the pair keeps its session
// across runs, so the halves cannot disagree about which one they hold.
func TestMeshingTwiceIsOneIntroduction(t *testing.T) {
	desk := newInstance(t, "desk")
	laptop := newInstance(t, "laptop")
	tablet := newInstance(t, "tablet")

	pairAs(t, desk, laptop, trust.TierTrusted, false)
	pairAs(t, desk, tablet, trust.TierTrusted, false)

	for range 2 {
		if _, err := desk.node.MeshAll(); err != nil {
			t.Fatalf("mesh: %v", err)
		}
	}

	entries := desk.vault.Introductions()
	if len(entries) != 1 {
		t.Fatalf("%d introductions in the ledger, want one", len(entries))
	}

	waitPaired(t, laptop, tablet.identity.Fingerprint())
	onTablet := waitPaired(t, tablet, laptop.identity.Fingerprint())

	if sessions := onTablet.GetPairingSessionIds(); len(sessions) != 1 ||
		sessions[0] != entries[0].GetSessionId() {
		t.Errorf("the tablet paired under %v, want the ledger's %s",
			sessions, entries[0].GetSessionId())
	}

	waitLedger(t, "the introduction to close as paired", func() bool {
		closed := desk.vault.Introductions()

		return len(closed) == 1 &&
			closed[0].GetClose() == storepb.IntroductionClose_INTRODUCTION_CLOSE_PAIRED
	})
}

// Two introducers, their halves delivered crosswise and neither heard from
// again: the laptop holds the desk's session, the tablet the den's, and they
// pair by who they are (decision CF). Until then each asked about a session
// the other had never heard of and both were told it was gone.
func TestCrosswiseIntroductionsPairWithoutTheIntroducers(t *testing.T) {
	desk := newInstance(t, "desk")
	den := newInstance(t, "den")
	laptop := newInstance(t, "laptop")
	tablet := newInstance(t, "tablet")

	pairAs(t, desk, laptop, trust.TierTrusted, false)
	pairAs(t, desk, tablet, trust.TierTrusted, false)
	pairAs(t, den, laptop, trust.TierTrusted, false)
	pairAs(t, den, tablet, trust.TierTrusted, false)

	intro := introduction("from-desk", record(t, desk, tablet), trust.TierTrusted)
	if outcome, why := laptop.node.acceptIntroduction(record(t, laptop, desk), intro); outcome !=
		ladulasv1.NoticeOutcome_NOTICE_OUTCOME_PENDING {
		t.Fatalf("the laptop answered %v (%s)", outcome, why)
	}

	intro = introduction("from-den", record(t, den, laptop), trust.TierTrusted)
	if outcome, why := tablet.node.acceptIntroduction(record(t, tablet, den), intro); outcome !=
		ladulasv1.NoticeOutcome_NOTICE_OUTCOME_PENDING {
		t.Fatalf("the tablet answered %v (%s)", outcome, why)
	}

	waitPaired(t, laptop, tablet.identity.Fingerprint())
	waitPaired(t, tablet, laptop.identity.Fingerprint())
}

// A phone and a laptop that cannot reach each other — the phone never
// listens, and the laptop's address is not one the phone can dial — pair
// through the introducer, which tells each that the other said yes.
func TestAPairThatCannotMeetPairsThroughTheIntroducer(t *testing.T) {
	desk := newInstance(t, "desk")
	laptop := newInstance(t, "laptop")
	phone := newPhone(t, "phone")

	pairAs(t, desk, laptop, trust.TierTrusted, false)
	pairAs(t, desk, phone, trust.TierTrusted, false)

	if _, err := desk.node.MeshAll(); err != nil {
		t.Fatalf("mesh: %v", err)
	}

	waitLedger(t, "the laptop to accept", func() bool {
		pending, ok := pendingOn(laptop, phone)

		return ok && pending.GetOurAnswer() == ladulasv1.PairingAnswer_PAIRING_ANSWER_ACCEPTED
	})

	// The phone is told of the laptop at an address it cannot dial: the
	// queued half is replaced in place, as a re-send would be.
	queued := desk.vault.QueuedNotices(phone.identity.Fingerprint())
	if len(queued) != 1 {
		t.Fatalf("%d notices queued for the phone, want its half", len(queued))
	}

	moved := proto.CloneOf(queued[0])
	moved.GetNotice().GetIntroduction().Addresses = []string{"127.0.0.1:1"}

	if err := desk.vault.QueueIntroductionNotice(moved); err != nil {
		t.Fatalf("move the laptop out of reach: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := phone.node.Collect(ctx, 10*time.Millisecond); err != nil {
		t.Fatalf("collect: %v", err)
	}

	waitLedger(t, "the phone to accept", func() bool {
		pending, ok := pendingOn(phone, laptop)

		return ok && pending.GetOurAnswer() == ladulasv1.PairingAnswer_PAIRING_ANSWER_ACCEPTED
	})

	if paired(phone, laptop) || paired(laptop, phone) {
		t.Fatal("the two met directly, which this test is not about")
	}

	// The phone's polls say so, and bring back the laptop's yes.
	waitLedger(t, "the phone to hear the laptop's yes", func() bool {
		if err := phone.node.Collect(ctx, 10*time.Millisecond); err != nil {
			t.Fatalf("collect again: %v", err)
		}

		return paired(phone, laptop)
	})

	waitPaired(t, phone, laptop.identity.Fingerprint())
	waitPaired(t, laptop, phone.identity.Fingerprint())
}

// A recipient that loses its half says so in its next report, and is sent it
// again under the same session.
func TestALostHalfIsSentAgain(t *testing.T) {
	desk := newInstance(t, "desk")
	laptop := newInstance(t, "laptop")
	tablet := newInstance(t, "tablet")

	pairAs(t, desk, laptop, trust.TierTrusted, false)
	pairAs(t, desk, tablet, trust.TierTrusted, false)

	// Nobody answers on the laptop, so its half sits there to be lost.
	laptop.drop()

	if _, err := desk.node.MeshAll(); err != nil {
		t.Fatalf("mesh: %v", err)
	}

	var lost *storepb.PendingPairing

	waitLedger(t, "the laptop's half", func() bool {
		var ok bool

		lost, ok = pendingOn(laptop, tablet)

		return ok
	})

	if _, err := laptop.store.RemovePendingPairing(lost.GetSessionId()); err != nil {
		t.Fatalf("lose the half: %v", err)
	}

	laptop.drop = laptop.engine.Register(laptop.human)

	// It comes back under the same session, and the two pair under it.
	onLaptop := waitPaired(t, laptop, tablet.identity.Fingerprint())
	waitPaired(t, tablet, laptop.identity.Fingerprint())

	if !slices.Contains(onLaptop.GetPairingSessionIds(), lost.GetSessionId()) {
		t.Errorf("paired under %v, not the lost half's %s",
			onLaptop.GetPairingSessionIds(), lost.GetSessionId())
	}
}

// A "no" stands. Neither the introducer's re-send, nor another plain mesh, nor
// another introducer's mesh asks the person again; `--again` does.
func TestADeclineIsNotAskedAgain(t *testing.T) {
	desk := newInstance(t, "desk")
	den := newInstance(t, "den")
	laptop := newInstance(t, "laptop")
	tablet := newInstance(t, "tablet")

	pairAs(t, desk, laptop, trust.TierTrusted, false)
	pairAs(t, desk, tablet, trust.TierTrusted, false)
	pairAs(t, den, laptop, trust.TierTrusted, false)
	pairAs(t, den, tablet, trust.TierTrusted, false)

	tablet.human.set(denyAnswer("not that one"), nil)

	if _, err := desk.node.MeshAll(); err != nil {
		t.Fatalf("mesh: %v", err)
	}

	waitLedger(t, "the tablet to remember the decline", func() bool {
		return len(tablet.vault.DeclinedIntroductions()) == 1
	})

	waitLedger(t, "the laptop's half to end", func() bool {
		_, ok := pendingOn(laptop, tablet)

		return !ok
	})

	waitLedger(t, "the desk to hear of the decline", func() bool {
		entries := desk.vault.Introductions()

		return len(entries) == 1 && entries[0].GetClose() ==
			storepb.IntroductionClose_INTRODUCTION_CLOSE_DECLINED
	})

	asked := introductionCards(tablet)

	pairs, err := desk.node.MeshAll()
	if err != nil {
		t.Fatalf("mesh again: %v", err)
	}

	if len(pairs) != 0 {
		t.Errorf("a plain mesh introduced %v again", pairs)
	}

	if _, err := den.node.MeshAll(); err != nil {
		t.Fatalf("mesh from the den: %v", err)
	}

	waitOutboxEmpty(t, den)

	// Long enough for the re-send to have come round several times.
	time.Sleep(time.Second)

	if got := introductionCards(tablet); got != asked {
		t.Fatalf("the tablet's person was asked %d more times", got-asked)
	}

	if paired(tablet, laptop) || paired(laptop, tablet) {
		t.Fatal("a declined pair paired")
	}

	tablet.human.set(approveAnswer("changed my mind"), nil)

	if _, err := desk.node.MeshAgain(laptop.identity.Fingerprint(),
		tablet.identity.Fingerprint()); err != nil {
		t.Fatalf("mesh --again: %v", err)
	}

	waitPaired(t, laptop, tablet.identity.Fingerprint())
	waitPaired(t, tablet, laptop.identity.Fingerprint())

	if got := len(tablet.vault.DeclinedIntroductions()); got != 0 {
		t.Errorf("the tablet still remembers %d declines after pairing", got)
	}
}

// An agent machine accepts its approvers' introductions by rule, and the rule
// does not overrule a decision made on it.
func TestAnAgentMachineDoesNotReacceptADecline(t *testing.T) {
	desk := newInstance(t, "desk")
	laptop := newInstance(t, "laptop")
	agent := newInstance(t, "agent")

	pairAs(t, desk, laptop, trust.TierTrusted, false)
	pairAs(t, desk, agent, trust.TierPeerAgent, false)

	err := agent.vault.PutDeclinedIntroduction(&storepb.DeclinedIntroduction{
		Subject: laptop.identity.Fingerprint(),
		Answer:  ladulasv1.PairingAnswer_PAIRING_ANSWER_DECLINED,
		Reason:  "withdrawn by its operator",
	})
	if err != nil {
		t.Fatalf("remember the decline: %v", err)
	}

	if _, err := desk.node.MeshAll(); err != nil {
		t.Fatalf("mesh: %v", err)
	}

	waitOutboxEmpty(t, desk)

	if _, ok := pendingOn(agent, laptop); ok || paired(agent, laptop) {
		t.Error("the agent machine accepted a machine it declined")
	}
}

// A record left over on one side, from a pairing the other side no longer
// holds, is not that side's yes to a new introduction: the half waiting on the
// other side is told the introduction is over, rather than paired without a
// person or left to wait.
func TestAOneSidedRecordEndsTheOpenHalf(t *testing.T) {
	desk := newInstance(t, "desk")
	laptop := newInstance(t, "laptop")
	tablet := newInstance(t, "tablet")

	pairAs(t, desk, laptop, trust.TierTrusted, false)
	pairAs(t, desk, tablet, trust.TierTrusted, false)
	pairAs(t, laptop, tablet, trust.TierTrusted, false)

	if _, err := tablet.store.RemovePeer(laptop.identity.Fingerprint()); err != nil {
		t.Fatalf("forget the laptop on the tablet: %v", err)
	}

	asked := introductionCards(laptop)

	if _, err := desk.node.MeshAll(); err != nil {
		t.Fatalf("mesh: %v", err)
	}

	waitLedger(t, "the introduction to close one-sided", func() bool {
		entries := desk.vault.Introductions()

		return len(entries) == 1 && entries[0].GetClose() ==
			storepb.IntroductionClose_INTRODUCTION_CLOSE_ONE_SIDED
	})

	waitLedger(t, "the tablet's half to end", func() bool {
		_, ok := pendingOn(tablet, laptop)

		return !ok
	})

	if paired(tablet, laptop) {
		t.Error("the tablet paired with a machine whose person was never asked")
	}

	if introductionCards(laptop) != asked {
		t.Error("the laptop's person was asked about a machine it already holds")
	}
}

// Only the introducer that made an introduction speaks for it: a settlement
// from another trusted peer is dropped, and an introducer's end takes off its
// own word and leaves another's standing.
func TestOnlyTheIntroducerSettlesItsIntroduction(t *testing.T) {
	desk := newInstance(t, "desk")
	den := newInstance(t, "den")
	laptop := newInstance(t, "laptop")
	tablet := newInstance(t, "tablet")

	pairAs(t, desk, laptop, trust.TierTrusted, false)
	pairAs(t, desk, tablet, trust.TierTrusted, false)
	pairAs(t, den, laptop, trust.TierTrusted, false)
	pairAs(t, den, tablet, trust.TierTrusted, false)

	// Nobody answers on the laptop, and the tablet never hears of it.
	laptop.drop()

	deskOnLaptop := record(t, laptop, desk)
	denOnLaptop := record(t, laptop, den)

	laptop.node.acceptIntroduction(deskOnLaptop,
		introduction("desk-session", record(t, desk, tablet), trust.TierTrusted))

	// The den has no alias here, so it may not say the tablet agreed.
	outcome, _ := laptop.node.applyIntroductionSettled(denOnLaptop, &ladulasv1.IntroductionSettled{
		SessionId:     "desk-session",
		Subject:       tablet.identity.Fingerprint(),
		SubjectAnswer: ladulasv1.PairingAnswer_PAIRING_ANSWER_ACCEPTED,
	})
	if outcome == ladulasv1.NoticeOutcome_NOTICE_OUTCOME_APPLIED {
		t.Fatal("a peer that introduced nothing settled the introduction")
	}

	if pending, _ := pendingOn(laptop, tablet); pending.GetTheirAnswer() !=
		ladulasv1.PairingAnswer_PAIRING_ANSWER_UNSPECIFIED {
		t.Fatalf("the forged answer was recorded as %v", pending.GetTheirAnswer())
	}

	laptop.node.acceptIntroduction(denOnLaptop,
		introduction("den-session", record(t, den, tablet), trust.TierTrusted))

	// An older partner asks under the den's session alone, and finds it.
	resp, err := laptop.node.settlePairingReply(
		&transport.PeerIdentity{
			PublicKey:   tablet.identity.PublicKey(),
			Fingerprint: tablet.identity.Fingerprint(),
		},
		&ladulasv1.SettlePairingRequest{SessionId: "den-session"})
	if err != nil {
		t.Fatalf("settle under an alias: %v", err)
	}

	if resp.GetState() == ladulasv1.PairingRecordState_PAIRING_RECORD_STATE_GONE {
		t.Error("the pairing does not answer to the den's session")
	}

	outcome, _ = laptop.node.applyIntroductionSettled(deskOnLaptop, &ladulasv1.IntroductionSettled{
		SessionId: "desk-session",
		Subject:   tablet.identity.Fingerprint(),
		Ended:     true,
		Reason:    "expired",
	})
	if outcome != ladulasv1.NoticeOutcome_NOTICE_OUTCOME_APPLIED {
		t.Fatalf("the desk's end was answered %v", outcome)
	}

	pending, ok := pendingOn(laptop, tablet)
	if !ok {
		t.Fatal("the desk's end took away the den's introduction too")
	}

	if aliases := aliasesOf(pending); len(aliases) != 1 ||
		aliases[0].GetIntroducer() != den.identity.Fingerprint() {
		t.Errorf("aliases after the desk's end: %v", aliases)
	}
}

// Two introducers disagreeing about what the pairing is: the second is
// deferred, not merged into the first.
func TestASecondIntroducerAtAnotherTierIsDeferred(t *testing.T) {
	desk := newInstance(t, "desk")
	den := newInstance(t, "den")
	laptop := newInstance(t, "laptop")
	tablet := newInstance(t, "tablet")

	pairAs(t, desk, laptop, trust.TierTrusted, false)
	pairAs(t, den, laptop, trust.TierTrusted, false)
	pairAs(t, desk, tablet, trust.TierTrusted, false)

	laptop.drop()

	laptop.node.acceptIntroduction(record(t, laptop, desk),
		introduction("desk-session", record(t, desk, tablet), trust.TierTrusted))

	outcome, why := laptop.node.acceptIntroduction(record(t, laptop, den),
		introduction("den-session", record(t, desk, tablet), trust.TierPeerAgent))
	if outcome != ladulasv1.NoticeOutcome_NOTICE_OUTCOME_DEFERRED {
		t.Errorf("the second introducer's tier was answered %v (%s)", outcome, why)
	}

	pending, _ := pendingOn(laptop, tablet)
	if len(aliasesOf(pending)) != 1 || pendingTier(pending) != trust.TierTrusted {
		t.Errorf("the pairing became %v with %d aliases",
			pendingTier(pending), len(aliasesOf(pending)))
	}
}

// What an older core says about a settlement it does not understand is not
// the recipient refusing the introduction.
func TestASettlementsResultDoesNotChangeTheEntry(t *testing.T) {
	desk := newInstance(t, "desk")
	laptop := newInstance(t, "laptop")
	tablet := newInstance(t, "tablet")

	pairAs(t, desk, laptop, trust.TierTrusted, false)
	pairAs(t, desk, tablet, trust.TierTrusted, false)

	err := desk.vault.PutIntroduction(&storepb.IntroductionEntry{
		SessionId: "s",
		OpenedAt:  timestamppb.Now(),
		Sides: []*storepb.IntroductionSide{
			{Fingerprint: laptop.identity.Fingerprint(), Name: "laptop"},
			{Fingerprint: tablet.identity.Fingerprint(), Name: "tablet"},
		},
	})
	if err != nil {
		t.Fatalf("write the entry: %v", err)
	}

	queue := func(id string, notice *ladulasv1.Notice) {
		t.Helper()

		notice.Id = id

		if err := desk.vault.QueueIntroductionNotice(&storepb.QueuedNotice{
			Recipient: laptop.identity.Fingerprint(),
			Notice:    notice,
		}); err != nil {
			t.Fatalf("queue: %v", err)
		}
	}

	queue("settled", &ladulasv1.Notice{Body: &ladulasv1.Notice_Settled{
		Settled: &ladulasv1.IntroductionSettled{SessionId: "s"},
	}})

	refused := ladulasv1.NoticeOutcome_NOTICE_OUTCOME_REFUSED

	desk.node.noteNoticeResults(laptop.identity.Fingerprint(), []*ladulasv1.NoticeResult{{
		Id: "settled", Outcome: refused, Reason: "this instance does not understand that notice",
	}})

	if entry := desk.vault.Introductions()[0]; entry.GetClosedAt() != nil {
		t.Fatalf("a settlement's refusal closed the entry: %v", entry.GetClose())
	}

	queue("half", &ladulasv1.Notice{Body: &ladulasv1.Notice_Introduction{
		Introduction: &ladulasv1.Introduction{SessionId: "s"},
	}})

	desk.node.noteNoticeResults(laptop.identity.Fingerprint(), []*ladulasv1.NoticeResult{{
		Id: "half", Outcome: refused, Reason: "unmeetable",
	}})

	if entry := desk.vault.Introductions()[0]; entry.GetClose() !=
		storepb.IntroductionClose_INTRODUCTION_CLOSE_REFUSED {
		t.Errorf("an introduction's refusal closed the entry as %v", entry.GetClose())
	}
}

// 2026-12-16: a machine offline across the run, and an Observe loop meshing
// hundreds of times meanwhile. The machine that was there keeps one half under
// one session, and the one that comes back collects the same session and pairs.
func TestAMachineOfflineAcrossManyRunsStillPairs(t *testing.T) {
	desk := newInstance(t, "desk")
	laptop := newInstance(t, "laptop")
	phone := newPhone(t, "phone")

	pairAs(t, desk, laptop, trust.TierTrusted, false)
	pairAs(t, desk, phone, trust.TierTrusted, false)

	for range 200 {
		if _, err := desk.node.MeshAll(); err != nil {
			t.Fatalf("mesh: %v", err)
		}
	}

	if got := len(desk.vault.Introductions()); got != 1 {
		t.Fatalf("%d introductions after many runs, want one", got)
	}

	if got := len(desk.vault.QueuedNotices(phone.identity.Fingerprint())); got != 1 {
		t.Fatalf("%d notices queued for the phone, want one", got)
	}

	waitLedger(t, "the laptop's half", func() bool {
		_, ok := pendingOn(laptop, phone)

		return ok
	})

	held, _ := pendingOn(laptop, phone)
	if got := len(aliasesOf(held)); got != 1 {
		t.Errorf("the laptop holds %d aliases, want one", got)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := phone.node.Collect(ctx, 10*time.Millisecond); err != nil {
		t.Fatalf("collect: %v", err)
	}

	waitPaired(t, phone, laptop.identity.Fingerprint())
	waitPaired(t, laptop, phone.identity.Fingerprint())
}
