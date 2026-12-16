package peer

import (
	"context"
	"fmt"
	"slices"
	"time"

	"golang.org/x/crypto/ssh"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/pkg/identity"
	"github.com/hugowetterberg/ladulas/pkg/keystore"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// The introducer's ledger (decision CF).
//
// An introduction is written down here, one entry per pair: one random
// session, reused by every run until somebody asks the pair again on purpose,
// and how each side stands as it last said. Each side says so unprompted on
// the contacts that already exist — in the answer to a delivery, in the request
// of a collection — and from that the introducer does what only it can: tells
// each side that the other said yes, so two machines that cannot reach each
// other still pair; tells one side that the other said no, or that the
// introduction is over, so nothing waits for ever; and sends a side its half
// again when it has lost it, so nothing strands.
//
// What it replaced: an introduction was an event, a fresh random session per
// run, its halves settled only by the two machines dialling each other. A run
// repeated minted a rival session, "no record of that session" meant both
// "ended" and "not here yet", and a machine offline across a run came back
// holding a different session from everybody else. On 2026-12-16 that cost a
// morning of pairings that never finished (architecture §7).

// DefaultIntroductionResend is the least time between sending one side its
// half again.
const DefaultIntroductionResend = 10 * time.Minute

// sideOf finds a fingerprint's side of an entry, and the other side.
func sideOf(
	entry *storepb.IntroductionEntry, fingerprint string,
) (*storepb.IntroductionSide, *storepb.IntroductionSide) {
	sides := entry.GetSides()
	if len(sides) != 2 {
		return nil, nil
	}

	switch fingerprint {
	case sides[0].GetFingerprint():
		return sides[0], sides[1]
	case sides[1].GetFingerprint():
		return sides[1], sides[0]
	}

	return nil, nil
}

func entryOpen(entry *storepb.IntroductionEntry) bool {
	return entry.GetClosedAt() == nil
}

// entryFor is the newest entry for a pair, open or closed.
func (n *Node) entryFor(a, b string) *storepb.IntroductionEntry {
	var found *storepb.IntroductionEntry

	for _, entry := range n.mesh.Introductions() {
		if one, other := sideOf(entry, a); one != nil && other.GetFingerprint() == b {
			found = entry
		}
	}

	return found
}

func (n *Node) entryBySession(session string) *storepb.IntroductionEntry {
	for _, entry := range n.mesh.Introductions() {
		if entry.GetSessionId() == session {
			return entry
		}
	}

	return nil
}

// lapses says whether a closed entry may be opened again by a plain run. Only
// a person's or an agent machine's "no" stands until somebody asks again by
// name.
func lapses(entry *storepb.IntroductionEntry) bool {
	return entry.GetClose() != storepb.IntroductionClose_INTRODUCTION_CLOSE_DECLINED
}

// introducePair opens or reuses the pair's entry and queues each side its half
// where it needs it. It reports whether anything was introduced.
func (n *Node) introducePair(a, x *storepb.TrustRecord, again bool) (bool, error) {
	tier, ok := introductionTier(a, x)
	if !ok {
		return false, nil
	}

	entry := n.entryFor(a.GetFingerprint(), x.GetFingerprint())

	switch {
	case entry == nil:
	case again:
		if err := n.retireEntry(entry, storepb.IntroductionClose_INTRODUCTION_CLOSE_AGAIN,
			"asked again"); err != nil {
			return false, err
		}

		entry = nil
	case !entryOpen(entry) && !lapses(entry):
		return false, nil
	case !entryOpen(entry):
		if err := n.retireEntry(entry, entry.GetClose(), entry.GetCloseReason()); err != nil {
			return false, err
		}

		entry = nil
	}

	if entry == nil {
		entry = &storepb.IntroductionEntry{
			SessionId: identity.NewRequestID(),
			OpenedAt:  timestamppb.Now(),
			Sides: []*storepb.IntroductionSide{
				{Fingerprint: a.GetFingerprint(), Name: a.GetName(), Tier: trust.TierToWire(tier)},
				{Fingerprint: x.GetFingerprint(), Name: x.GetName(), Tier: trust.TierToWire(tier.Mirror())},
			},
			AskedAgain: again,
		}
	}

	queued := false

	for _, side := range entry.GetSides() {
		if !needsHalf(side) {
			continue
		}

		if err := n.queueHalf(entry, side); err != nil {
			return false, err
		}

		queued = true
	}

	if err := n.mesh.PutIntroduction(entry); err != nil {
		return false, fmt.Errorf("write down the introduction: %w", err)
	}

	return queued, nil
}

// needsHalf says whether an explicit run sends a side its half: anything but a
// side that is paired, said no, or is pairing with the other by other means.
func needsHalf(side *storepb.IntroductionSide) bool {
	if side.GetDeferred() {
		return false
	}

	switch side.GetState() {
	case ladulasv1.IntroductionState_INTRODUCTION_STATE_PAIRED,
		ladulasv1.IntroductionState_INTRODUCTION_STATE_DECLINED,
		ladulasv1.IntroductionState_INTRODUCTION_STATE_WITHDRAWN:
		return false
	}

	return true
}

// retireEntry closes an entry for good and drops what was queued about it,
// which a newer generation would only contradict.
func (n *Node) retireEntry(
	entry *storepb.IntroductionEntry, why storepb.IntroductionClose, reason string,
) error {
	if _, err := n.mesh.DropSessionNotices(entry.GetSessionId()); err != nil {
		return fmt.Errorf("drop the old introduction's notices: %w", err)
	}

	if err := n.mesh.RemoveIntroduction(entry.GetSessionId()); err != nil {
		return fmt.Errorf("forget the old introduction: %w", err)
	}

	n.log.Debug("an introduction was retired",
		"session", entry.GetSessionId(), "close", why.String(), "reason", reason)

	return nil
}

// queueHalf queues a side the introduction of the other.
func (n *Node) queueHalf(entry *storepb.IntroductionEntry, side *storepb.IntroductionSide) error {
	_, other := sideOf(entry, side.GetFingerprint())

	subject, ok := n.trust.Peer(other.GetFingerprint())
	if !ok {
		return nil
	}

	intro := introduction(entry.GetSessionId(), subject, trust.TierFromWire(side.GetTier()))
	intro.Ledger = true
	intro.AskedAgain = entry.GetAskedAgain()

	now := timestamppb.Now()

	if err := n.mesh.QueueIntroductionNotice(&storepb.QueuedNotice{
		Recipient: side.GetFingerprint(),
		QueuedAt:  now,
		Notice: &ladulasv1.Notice{
			Id:       identity.NewRequestID(),
			IssuedAt: now,
			Body:     &ladulasv1.Notice_Introduction{Introduction: intro},
		},
	}); err != nil {
		return fmt.Errorf("queue the introduction: %w", err)
	}

	side.LastSentAt = now

	return nil
}

// queueSettled queues a side the introducer's word on the other. Only to a
// side that reports: an older core answers a notice it does not know with a
// refusal, which is nobody's answer.
func (n *Node) queueSettled(
	entry *storepb.IntroductionEntry, side *storepb.IntroductionSide,
	settled *ladulasv1.IntroductionSettled,
) {
	if !n.reportsIntroductions(side.GetFingerprint()) {
		return
	}

	_, other := sideOf(entry, side.GetFingerprint())

	settled.SessionId = entry.GetSessionId()
	settled.Subject = other.GetFingerprint()

	now := timestamppb.Now()

	if err := n.mesh.QueueIntroductionNotice(&storepb.QueuedNotice{
		Recipient: side.GetFingerprint(),
		QueuedAt:  now,
		Notice: &ladulasv1.Notice{
			Id:       identity.NewRequestID(),
			IssuedAt: now,
			Body:     &ladulasv1.Notice_Settled{Settled: settled},
		},
	}); err != nil {
		n.log.Warn("could not queue an introduction's settlement",
			"peer", side.GetName(), "error", err.Error())

		return
	}

	n.pokeConvergence()
}

// reportsIntroductions says whether a peer has told this instance how it
// stands with its introductions.
func (n *Node) reportsIntroductions(fingerprint string) bool {
	record, ok := n.trust.Peer(fingerprint)

	return ok && record.GetFingerprint() == fingerprint && record.GetReportsIntroductions()
}

// closeEntry closes an entry, telling the sides that still hold a half, when
// end is set, that it is over.
func (n *Node) closeEntry(
	entry *storepb.IntroductionEntry, why storepb.IntroductionClose, reason string, end bool,
) {
	if !entryOpen(entry) {
		return
	}

	entry.ClosedAt = timestamppb.Now()
	entry.Close = why
	entry.CloseReason = reason

	// A half not handed over yet is not handed over now.
	n.dropHalves(entry.GetSessionId())

	if end {
		for _, side := range entry.GetSides() {
			if holdsHalf(side) {
				n.queueSettled(entry, side, &ladulasv1.IntroductionSettled{
					Ended:  true,
					Reason: reason,
				})
			}
		}
	}

	n.engine.LogLifecycle(fmt.Sprintf("the introduction of %q and %q closed: %s",
		entry.GetSides()[0].GetName(), entry.GetSides()[1].GetName(), reason))
}

// dropHalves forgets the introductions queued under a session, leaving what
// was queued to settle it.
func (n *Node) dropHalves(session string) {
	byRecipient := map[string][]string{}

	for _, q := range n.mesh.QueuedNotices("") {
		if kind, s := keystore.NoticeSession(q.GetNotice()); kind == keystore.NoticeIntroduction &&
			s == session {
			byRecipient[q.GetRecipient()] = append(byRecipient[q.GetRecipient()], q.GetNotice().GetId())
		}
	}

	for recipient, ids := range byRecipient {
		if _, err := n.mesh.DropNotices(recipient, ids); err != nil {
			n.log.Warn("could not drop a closed introduction's halves",
				"session", session, "error", err.Error())
		}
	}
}

// endStaleHalves tells a side that reports holding this instance's half of
// an introduction that is over that it is over (decision CF). The "ended" sent
// at the close reaches only a side known then to understand it; one whose half
// was delivered after the close, or that had not reported yet, hears it here.
// Never while the pair has an open entry: a newer session's half is on its way
// and replaces the old one, and ending the old one first would ask the person
// twice.
func (n *Node) endStaleHalves(
	reporter *storepb.TrustRecord, reports []*ladulasv1.IntroductionReport,
) {
	for _, report := range reports {
		switch report.GetState() {
		case ladulasv1.IntroductionState_INTRODUCTION_STATE_PENDING,
			ladulasv1.IntroductionState_INTRODUCTION_STATE_ACCEPTED:
		default:
			continue
		}

		entry := n.entryBySession(report.GetSessionId())
		if entry == nil || entryOpen(entry) ||
			entry.GetClose() == storepb.IntroductionClose_INTRODUCTION_CLOSE_PAIRED {
			continue
		}

		side, other := sideOf(entry, reporter.GetFingerprint())
		if side == nil || other.GetFingerprint() != report.GetSubject() {
			continue
		}

		if newer := n.entryFor(side.GetFingerprint(), other.GetFingerprint()); newer != nil &&
			entryOpen(newer) {
			continue
		}

		n.queueSettled(entry, side, &ladulasv1.IntroductionSettled{
			Ended:  true,
			Reason: entry.GetCloseReason(),
		})
	}
}

// holdsHalf says whether a side may still be holding its half, as far as the
// introducer knows.
func holdsHalf(side *storepb.IntroductionSide) bool {
	switch side.GetState() {
	case ladulasv1.IntroductionState_INTRODUCTION_STATE_PAIRED,
		ladulasv1.IntroductionState_INTRODUCTION_STATE_DECLINED,
		ladulasv1.IntroductionState_INTRODUCTION_STATE_WITHDRAWN:
		return false
	}

	return !side.GetDeferred()
}

// yesOf says whether a side has said yes to this introduction: it accepted,
// or it is paired with the other by this very pairing, or by an introduction
// since this one opened, at the tier introduced.
func yesOf(side *storepb.IntroductionSide) bool {
	switch side.GetState() {
	case ladulasv1.IntroductionState_INTRODUCTION_STATE_ACCEPTED:
		return true
	case ladulasv1.IntroductionState_INTRODUCTION_STATE_PAIRED:
		return !side.GetPairedBefore()
	}

	return false
}

func pairedOf(side *storepb.IntroductionSide) bool {
	return side.GetState() == ladulasv1.IntroductionState_INTRODUCTION_STATE_PAIRED
}

// advanceEntry is the ledger's state machine for one entry. It queues what the
// entry now owes and closes it when it is over; the caller writes it.
func (n *Node) advanceEntry(entry *storepb.IntroductionEntry) {
	if !entryOpen(entry) || len(entry.GetSides()) != 2 {
		return
	}

	a, b := entry.GetSides()[0], entry.GetSides()[1]

	switch {
	case pairedOf(a) && pairedOf(b):
		n.closeEntry(entry, storepb.IntroductionClose_INTRODUCTION_CLOSE_PAIRED, "paired", false)

		return
	case a.GetDeferred() || b.GetDeferred():
		// Under way between them by other means. Nothing more is sent; the
		// entry closes once the other side is out of it too.
		if (a.GetDeferred() || pairedOf(a)) && (b.GetDeferred() || pairedOf(b)) {
			n.closeEntry(entry, storepb.IntroductionClose_INTRODUCTION_CLOSE_DEFERRED,
				"under way by other means", false)
		}

		return
	}

	// A record older than the introduction on one side, and a half waiting on
	// the other: one-sided. The record is not the other side's yes to this,
	// so nothing is relayed; the waiting half is told it is over rather than
	// left to wait (decision CF).
	for _, pair := range [][2]*storepb.IntroductionSide{{a, b}, {b, a}} {
		if pairedOf(pair[0]) && pair[0].GetPairedBefore() && !pairedOf(pair[1]) {
			n.closeEntry(entry, storepb.IntroductionClose_INTRODUCTION_CLOSE_ONE_SIDED,
				pair[0].GetName()+" holds a pairing with "+pair[1].GetName()+
					" from before this introduction", true)

			return
		}
	}

	if !yesOf(a) || !yesOf(b) {
		return
	}

	for _, side := range []*storepb.IntroductionSide{a, b} {
		if side.GetState() != ladulasv1.IntroductionState_INTRODUCTION_STATE_ACCEPTED ||
			side.GetRelayed() {
			continue
		}

		n.queueSettled(entry, side, &ladulasv1.IntroductionSettled{
			SubjectAnswer: ladulasv1.PairingAnswer_PAIRING_ANSWER_ACCEPTED,
		})

		side.Relayed = n.reportsIntroductions(side.GetFingerprint())
	}
}

// relayDecline tells the other side that one said no, and closes the entry.
func (n *Node) relayDecline(
	entry *storepb.IntroductionEntry, decliner *storepb.IntroductionSide,
) {
	_, other := sideOf(entry, decliner.GetFingerprint())

	answer := ladulasv1.PairingAnswer_PAIRING_ANSWER_DECLINED
	if decliner.GetState() == ladulasv1.IntroductionState_INTRODUCTION_STATE_WITHDRAWN {
		answer = ladulasv1.PairingAnswer_PAIRING_ANSWER_WITHDRAWN
	}

	if holdsHalf(other) {
		n.queueSettled(entry, other, &ladulasv1.IntroductionSettled{
			SubjectAnswer: answer,
			Reason:        decliner.GetReason(),
		})
	}

	n.closeEntry(entry, storepb.IntroductionClose_INTRODUCTION_CLOSE_DECLINED,
		decliner.GetName()+" said no", false)
}

// noteIntroductionResult records what a side made of its half.
func (n *Node) noteIntroductionResult(
	recipient, session string, outcome ladulasv1.NoticeOutcome, reason string,
) {
	entry := n.entryBySession(session)
	if entry == nil || !entryOpen(entry) {
		return
	}

	side, _ := sideOf(entry, recipient)
	if side == nil {
		return
	}

	side.Reason = reason

	// It holds its half now, whatever a report sent before it was handed
	// over said: a phone's poll reports first and collects after, and
	// reading that report as "lost" sent the half straight back.
	if outcome == ladulasv1.NoticeOutcome_NOTICE_OUTCOME_PENDING ||
		outcome == ladulasv1.NoticeOutcome_NOTICE_OUTCOME_ACCEPTED {
		side.Covered = true
	}

	switch outcome {
	case ladulasv1.NoticeOutcome_NOTICE_OUTCOME_PENDING:
		if side.GetState() == ladulasv1.IntroductionState_INTRODUCTION_STATE_UNSPECIFIED {
			side.State = ladulasv1.IntroductionState_INTRODUCTION_STATE_PENDING
		}
	case ladulasv1.NoticeOutcome_NOTICE_OUTCOME_ACCEPTED:
		if !pairedOf(side) {
			side.State = ladulasv1.IntroductionState_INTRODUCTION_STATE_ACCEPTED
		}
	case ladulasv1.NoticeOutcome_NOTICE_OUTCOME_ALREADY:
		// An older core says "already paired", and also "already under way";
		// this one says the second as DEFERRED. Either way not this
		// introduction's yes.
		if reason == "already paired" {
			if !pairedOf(side) {
				side.State = ladulasv1.IntroductionState_INTRODUCTION_STATE_PAIRED
				side.PairedBefore = true
			}
		} else {
			side.Deferred = true
		}
	case ladulasv1.NoticeOutcome_NOTICE_OUTCOME_DEFERRED:
		side.Deferred = true
	case ladulasv1.NoticeOutcome_NOTICE_OUTCOME_DECLINED:
		side.State = ladulasv1.IntroductionState_INTRODUCTION_STATE_DECLINED
		n.relayDecline(entry, side)
	case ladulasv1.NoticeOutcome_NOTICE_OUTCOME_REFUSED:
		// Refused by a rule — unmeetable, a tier, revoked there. Recomputed
		// on every introduction, so the close lapses: a plain run tries
		// again, and the other side is told this one is over.
		n.closeEntry(entry, storepb.IntroductionClose_INTRODUCTION_CLOSE_REFUSED,
			side.GetName()+" refused it: "+reason, true)
	}

	n.advanceEntry(entry)

	if err := n.mesh.PutIntroduction(entry); err != nil {
		n.log.Warn("could not write down how an introduction stands",
			"session", session, "error", err.Error())
	}
}

// noteReports takes what a side says about how it stands with the subjects
// of this instance's introductions (decision CF). A report changes only the
// reporter's own side, of an open entry naming both it and the subject.
func (n *Node) noteReports(
	reporter *storepb.TrustRecord, reports []*ladulasv1.IntroductionReport, capable bool,
) {
	if n.mesh == nil || !capable {
		return
	}

	if !reporter.GetReportsIntroductions() {
		updated := proto.CloneOf(reporter)
		updated.ReportsIntroductions = true

		if err := n.trust.PutPeer(updated); err != nil {
			n.log.Warn("could not note that a peer reports its introductions",
				"peer", reporter.GetName(), "error", err.Error())
		}
	}

	n.endStaleHalves(reporter, reports)

	bySubject := map[string]*ladulasv1.IntroductionReport{}
	for _, report := range reports {
		bySubject[report.GetSubject()] = report
	}

	now := time.Now()

	for _, entry := range n.mesh.Introductions() {
		if !entryOpen(entry) {
			continue
		}

		if side, _ := sideOf(entry, reporter.GetFingerprint()); side == nil {
			continue
		}

		changed := proto.CloneOf(entry)
		side, other := sideOf(changed, reporter.GetFingerprint())

		applyReport(changed, side, other, bySubject[other.GetFingerprint()], now)

		if side.GetState() == ladulasv1.IntroductionState_INTRODUCTION_STATE_DECLINED ||
			side.GetState() == ladulasv1.IntroductionState_INTRODUCTION_STATE_WITHDRAWN {
			n.relayDecline(changed, side)
		}

		n.advanceEntry(changed)

		if proto.Equal(changed, entry) {
			continue
		}

		if err := n.mesh.PutIntroduction(changed); err != nil {
			n.log.Warn("could not write down how an introduction stands",
				"session", entry.GetSessionId(), "error", err.Error())
		}
	}
}

// applyReport sets one side from what it said about the other.
func applyReport(
	entry *storepb.IntroductionEntry, side, other *storepb.IntroductionSide,
	report *ladulasv1.IntroductionReport, now time.Time,
) {
	side.ReportedAt = timestamppb.New(now)
	side.Covered = false

	if report == nil {
		// It holds nothing about the other: its half is lost, or was never
		// delivered, or the pairing it had was revoked there.
		switch side.GetState() {
		case ladulasv1.IntroductionState_INTRODUCTION_STATE_PENDING,
			ladulasv1.IntroductionState_INTRODUCTION_STATE_ACCEPTED,
			ladulasv1.IntroductionState_INTRODUCTION_STATE_PAIRED:
			side.State = ladulasv1.IntroductionState_INTRODUCTION_STATE_UNSPECIFIED
			side.PairedBefore = false
			side.Relayed = false
		}

		return
	}

	switch report.GetState() {
	case ladulasv1.IntroductionState_INTRODUCTION_STATE_PENDING,
		ladulasv1.IntroductionState_INTRODUCTION_STATE_ACCEPTED:
		// Its half from an older generation of this pair is not this one.
		if report.GetSessionId() != entry.GetSessionId() {
			if !pairedOf(side) {
				side.State = ladulasv1.IntroductionState_INTRODUCTION_STATE_UNSPECIFIED
			}

			return
		}

		side.Covered = true
		side.State = report.GetState()
	case ladulasv1.IntroductionState_INTRODUCTION_STATE_PAIRED:
		side.Covered = true
		side.State = ladulasv1.IntroductionState_INTRODUCTION_STATE_PAIRED

		// The other side's yes only if the record came out of this
		// introduction, or out of one made since this opened, at the tier
		// introduced. Ages, not timestamps: the two clocks are never
		// compared (decision CF).
		fromThis := slices.Contains(report.GetPairingSessionIds(), entry.GetSessionId())
		since := report.GetIntroduced() && report.GetAge() != nil &&
			report.GetAge().AsDuration() < now.Sub(entry.GetOpenedAt().AsTime())
		atTier := trust.TierFromWire(report.GetTier()) == trust.TierFromWire(side.GetTier())

		side.PairedBefore = (!fromThis && !since) || !atTier
	case ladulasv1.IntroductionState_INTRODUCTION_STATE_DECLINED,
		ladulasv1.IntroductionState_INTRODUCTION_STATE_WITHDRAWN:
		side.Covered = true
		side.State = report.GetState()
		side.Reason = report.GetReason()
	}
}

// buildReports is what this instance tells an introducer about how it stands:
// its alias from that introducer on each pairing under way, every pairing it
// holds, and every decline it remembers. Only ever to a machine that
// administers this one, which may already see all of it.
func (n *Node) buildReports(introducer string) []*ladulasv1.IntroductionReport {
	var reports []*ladulasv1.IntroductionReport

	seen := map[string]bool{}

	for _, pending := range n.trust.PendingPairings() {
		alias := aliasFrom(pending, introducer)
		if alias == nil {
			continue
		}

		state := ladulasv1.IntroductionState_INTRODUCTION_STATE_PENDING
		if pending.GetOurAnswer() == ladulasv1.PairingAnswer_PAIRING_ANSWER_ACCEPTED {
			state = ladulasv1.IntroductionState_INTRODUCTION_STATE_ACCEPTED
		}

		seen[pending.GetFingerprint()] = true

		reports = append(reports, &ladulasv1.IntroductionReport{
			SessionId: alias.GetSessionId(),
			Subject:   pending.GetFingerprint(),
			State:     state,
		})
	}

	now := time.Now()

	for _, record := range n.trust.Peers() {
		if seen[record.GetFingerprint()] ||
			trust.TierFromWire(record.GetTier()) == trust.TierUnspecified {
			continue
		}

		seen[record.GetFingerprint()] = true

		sessions := slices.Clone(record.GetPairingSessionIds())
		if s := record.GetPairingSessionId(); s != "" && !slices.Contains(sessions, s) {
			sessions = append(sessions, s)
		}

		report := &ladulasv1.IntroductionReport{
			Subject:           record.GetFingerprint(),
			State:             ladulasv1.IntroductionState_INTRODUCTION_STATE_PAIRED,
			PairingSessionIds: sessions,
			Tier:              record.GetTier(),
			Introduced:        record.GetIntroducedBy() != nil || len(record.GetIntroducers()) > 0,
		}

		if paired := record.GetPairedAt(); paired != nil {
			report.Age = durationpb.New(now.Sub(paired.AsTime()))
		}

		reports = append(reports, report)
	}

	if n.mesh != nil {
		for _, declined := range n.mesh.DeclinedIntroductions() {
			if seen[declined.GetSubject()] {
				continue
			}

			state := ladulasv1.IntroductionState_INTRODUCTION_STATE_DECLINED
			if declined.GetAnswer() == ladulasv1.PairingAnswer_PAIRING_ANSWER_WITHDRAWN {
				state = ladulasv1.IntroductionState_INTRODUCTION_STATE_WITHDRAWN
			}

			reports = append(reports, &ladulasv1.IntroductionReport{
				Subject: declined.GetSubject(),
				State:   state,
				Reason:  declined.GetReason(),
			})
		}
	}

	return reports
}

// handout is a queued notice as it is handed over: an introduction says, at
// that moment, whether its subject reports to this introducer, which is what
// lets the recipient wait out a "no record" from it (decision CF).
func (n *Node) handout(notice *ladulasv1.Notice) *ladulasv1.Notice {
	intro := notice.GetIntroduction()
	if intro == nil || !intro.GetLedger() {
		return notice
	}

	key, err := ssh.ParsePublicKey(intro.GetIdentityPublicKey())
	if err != nil {
		return notice
	}

	out := proto.CloneOf(notice)
	out.GetIntroduction().PartnerReports = n.reportsIntroductions(ssh.FingerprintSHA256(key))

	return out
}

// noteNoticeResults records what the recipient made of the introductions it
// was handed, by the kind of notice each was: only an introduction's answer
// changes how a side stands, so an older core's "does not understand" to a
// settlement is nobody's refusal.
func (n *Node) noteNoticeResults(recipient string, results []*ladulasv1.NoticeResult) {
	for _, result := range results {
		queued, ok := n.mesh.QueuedNotice(recipient, result.GetId())
		if !ok {
			continue
		}

		kind, session := keystore.NoticeSession(queued.GetNotice())
		if kind != keystore.NoticeIntroduction {
			continue
		}

		n.noteIntroductionResult(recipient, session, result.GetOutcome(), result.GetReason())
	}
}

// closeIntroductionsWith closes every open introduction naming a machine
// revoked here, and drops what was queued about them.
func (n *Node) closeIntroductionsWith(fingerprint string) {
	if n.mesh == nil {
		return
	}

	for _, entry := range n.mesh.Introductions() {
		if side, _ := sideOf(entry, fingerprint); side == nil || !entryOpen(entry) {
			continue
		}

		if _, err := n.mesh.DropSessionNotices(entry.GetSessionId()); err != nil {
			n.log.Warn("could not drop a revoked machine's introduction notices",
				"session", entry.GetSessionId(), "error", err.Error())
		}

		n.closeEntry(entry, storepb.IntroductionClose_INTRODUCTION_CLOSE_REVOKED,
			"one of the two was revoked", true)

		if err := n.mesh.PutIntroduction(entry); err != nil {
			n.log.Warn("could not close an introduction",
				"session", entry.GetSessionId(), "error", err.Error())
		}
	}
}

// tendIntroductions is the ledger's part of the convergence round: it expires
// what nobody settled, and sends a side its half again when it has said it
// holds nothing.
func (n *Node) tendIntroductions() {
	if n.mesh == nil {
		return
	}

	now := time.Now()

	for _, entry := range n.mesh.Introductions() {
		if !entryOpen(entry) {
			continue
		}

		changed := proto.CloneOf(entry)

		n.tendEntry(changed, now)

		if proto.Equal(changed, entry) {
			continue
		}

		if err := n.mesh.PutIntroduction(changed); err != nil {
			n.log.Warn("could not write down an introduction",
				"session", entry.GetSessionId(), "error", err.Error())
		}
	}
}

func (n *Node) tendEntry(entry *storepb.IntroductionEntry, now time.Time) {
	for _, side := range entry.GetSides() {
		if _, ok := n.trust.Peer(side.GetFingerprint()); !ok {
			n.closeEntry(entry, storepb.IntroductionClose_INTRODUCTION_CLOSE_REVOKED,
				side.GetName()+" is no longer paired here", true)

			return
		}
	}

	if now.Sub(entry.GetOpenedAt().AsTime()) > IntroductionExpiry {
		// Never while a yes relayed to one side is still waiting to be
		// collected: that would pair one side and end the other.
		if n.settlementQueued(entry.GetSessionId()) {
			return
		}

		n.closeEntry(entry, storepb.IntroductionClose_INTRODUCTION_CLOSE_EXPIRED,
			"nobody settled it in "+IntroductionExpiry.String(), true)

		return
	}

	for _, side := range entry.GetSides() {
		if !n.reportsIntroductions(side.GetFingerprint()) || side.GetReportedAt() == nil ||
			side.GetCovered() || !needsHalf(side) ||
			now.Sub(side.GetLastSentAt().AsTime()) < n.resend ||
			n.halfQueued(side.GetFingerprint(), entry.GetSessionId()) {
			continue
		}

		if err := n.queueHalf(entry, side); err != nil {
			n.log.Warn("could not send an introduction again",
				"peer", side.GetName(), "error", err.Error())
		}
	}
}

func (n *Node) settlementQueued(session string) bool {
	for _, q := range n.mesh.QueuedNotices("") {
		if kind, s := keystore.NoticeSession(q.GetNotice()); kind == keystore.NoticeSettled &&
			s == session {
			return true
		}
	}

	return false
}

func (n *Node) halfQueued(recipient, session string) bool {
	for _, q := range n.mesh.QueuedNotices(recipient) {
		if kind, s := keystore.NoticeSession(q.GetNotice()); kind == keystore.NoticeIntroduction &&
			s == session {
			return true
		}
	}

	return false
}

// reportRecipients is the machines with an open introduction that report:
// dialled for their reports on the convergence cadence even with nothing
// queued for them, since a report is how the introducer learns anything.
func (n *Node) reportRecipients() []string {
	var out []string

	for _, entry := range n.mesh.Introductions() {
		if !entryOpen(entry) {
			continue
		}

		for _, side := range entry.GetSides() {
			if n.reportsIntroductions(side.GetFingerprint()) &&
				!slices.Contains(out, side.GetFingerprint()) {
				out = append(out, side.GetFingerprint())
			}
		}
	}

	return out
}

// MeshAgain asks one pair again on purpose: its introduction is closed,
// whatever it was closed for, and the two are introduced with a new session
// that overrules a decline either remembers (decision CF).
func (n *Node) MeshAgain(a, b string) (string, error) {
	if n.mesh == nil {
		return "", ErrNoMesh
	}

	one, ok := n.trust.Peer(a)
	if !ok {
		return "", fmt.Errorf("%w: %s", trust.ErrNoSuchPeer, a)
	}

	other, ok := n.trust.Peer(b)
	if !ok {
		return "", fmt.Errorf("%w: %s", trust.ErrNoSuchPeer, b)
	}

	introduced, err := n.introducePair(one, other, true)
	if err != nil {
		return "", err
	}

	if !introduced {
		return "", fmt.Errorf("peer: %s and %s are not a pair this instance introduces",
			one.GetName(), other.GetName())
	}

	n.engine.LogLifecycle("introduced again " + one.GetName() + " ↔ " + other.GetName())
	n.pokeConvergence()

	return one.GetName() + " ↔ " + other.GetName(), nil
}

// deliverReportsTo is a delivery with nothing queued, for a machine whose
// report the ledger wants.
func (n *Node) deliverReportsTo(ctx context.Context, record *storepb.TrustRecord) {
	n.deliverTo(ctx, record, nil)
}
