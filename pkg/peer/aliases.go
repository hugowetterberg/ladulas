package peer

import (
	"fmt"
	"slices"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// An introduced pairing is identified by the two machines, not by a session
// (decision CF). On the recipient's side that is the pending pairing with the
// subject, and each introducer's word for it is an alias: the introducer, the
// session it minted, and whether it keeps a ledger and will settle what it
// introduced. One alias per introducer; a newer session from the same
// introducer replaces its own older one.
//
// The pending pairing's own session_id is the first alias's and never
// changes, because the prompt, the watchers and a held refusal are keyed on
// it. What the pairing answers to is the union: its own session and every
// alias's.

// maxAliases bounds the introducers one pending pairing records. Eight is
// more introducers than any household has trusted machines that would mesh
// the same pair.
const maxAliases = 8

// IntroductionExpiry is how long an introduced pairing waits, on either side,
// before it is let go with nothing settled.
const IntroductionExpiry = 30 * 24 * time.Hour

// introduced says whether a pending pairing stands on somebody's
// introduction rather than a code.
func introduced(pending *storepb.PendingPairing) bool {
	return pending.GetIntroducedBy() != nil || len(pending.GetAliases()) > 0
}

// aliasesOf is a pending pairing's aliases, with the one a pairing written
// before the aliases implies.
func aliasesOf(pending *storepb.PendingPairing) []*storepb.IntroductionAlias {
	if len(pending.GetAliases()) > 0 || pending.GetIntroducedBy() == nil {
		return pending.GetAliases()
	}

	return []*storepb.IntroductionAlias{{
		Introducer:     pending.GetIntroducedBy().GetFingerprint(),
		IntroducerName: pending.GetIntroducedBy().GetName(),
		SessionId:      pending.GetSessionId(),
		ReceivedAt:     pending.GetStartedAt(),
	}}
}

// aliasFrom is one introducer's alias on a pending pairing.
func aliasFrom(pending *storepb.PendingPairing, introducer string) *storepb.IntroductionAlias {
	for _, alias := range aliasesOf(pending) {
		if alias.GetIntroducer() == introducer {
			return alias
		}
	}

	return nil
}

// sessionsOf is every session a pending pairing answers to, its own first.
func sessionsOf(pending *storepb.PendingPairing) []string {
	sessions := []string{pending.GetSessionId()}

	for _, alias := range aliasesOf(pending) {
		if !slices.Contains(sessions, alias.GetSessionId()) {
			sessions = append(sessions, alias.GetSessionId())
		}
	}

	return sessions
}

// pendingTier is the tier a pending pairing will record its subject at.
func pendingTier(pending *storepb.PendingPairing) trust.Tier {
	return trust.TierOf(pending.GetMayApprove(), pending.GetMayRequest())
}

// pendingBySession finds the pending pairing that answers to a session, its
// own or an alias's. Exact: a name never matches here.
func (n *Node) pendingBySession(session string) (*storepb.PendingPairing, bool) {
	if session == "" {
		return nil, false
	}

	for _, pending := range n.trust.PendingPairings() {
		if slices.Contains(sessionsOf(pending), session) {
			return pending, true
		}
	}

	return nil, false
}

// pendingWith finds the pending pairing with one machine, by its exact
// fingerprint.
func (n *Node) pendingWith(fingerprint string) (*storepb.PendingPairing, bool) {
	for _, pending := range n.trust.PendingPairings() {
		if pending.GetFingerprint() == fingerprint {
			return pending, true
		}
	}

	return nil, false
}

// withAlias returns a copy of a pending pairing with one introducer's alias
// added, or replacing that introducer's older one.
func withAlias(
	pending *storepb.PendingPairing, alias *storepb.IntroductionAlias,
) *storepb.PendingPairing {
	updated := proto.CloneOf(pending)

	aliases := make([]*storepb.IntroductionAlias, 0, len(aliasesOf(pending))+1)

	for _, existing := range aliasesOf(pending) {
		if existing.GetIntroducer() != alias.GetIntroducer() {
			aliases = append(aliases, proto.CloneOf(existing))
		}
	}

	aliases = append(aliases, alias)

	// The oldest go when there are too many; the pending pairing's own
	// session stays its key whichever alias it came from.
	if len(aliases) > maxAliases {
		aliases = aliases[len(aliases)-maxAliases:]
	}

	updated.Aliases = aliases

	return updated
}

// withoutAlias returns a copy with one introducer's alias taken off, and how
// many are left.
func withoutAlias(
	pending *storepb.PendingPairing, introducer string,
) (*storepb.PendingPairing, int) {
	updated := proto.CloneOf(pending)

	aliases := make([]*storepb.IntroductionAlias, 0, len(aliasesOf(pending)))

	for _, existing := range aliasesOf(pending) {
		if existing.GetIntroducer() != introducer {
			aliases = append(aliases, proto.CloneOf(existing))
		}
	}

	updated.Aliases = aliases

	// A pairing written before the aliases stood on introduced_by alone, so
	// an empty list would read as that one alias again.
	if len(aliases) == 0 {
		updated.IntroducedBy = nil
	}

	return updated, len(aliases)
}

// introducerWillSettle says whether some introducer behind a pending pairing
// will settle it, so a direct "no record of that pairing" from the subject is
// not the end of it (decision CF): the introducer keeps a ledger, said the
// subject reports to it, and is still paired here and still administers this
// machine.
func (n *Node) introducerWillSettle(pending *storepb.PendingPairing) bool {
	for _, alias := range aliasesOf(pending) {
		if !alias.GetLedger() || !alias.GetPartnerReports() {
			continue
		}

		record, ok := n.trust.Peer(alias.GetIntroducer())
		if ok && record.GetFingerprint() == alias.GetIntroducer() &&
			trust.Administers(record) {
			return true
		}
	}

	return false
}

// declinedSubject is the decline remembered for a subject, if any.
func (n *Node) declinedSubject(fingerprint string) (*storepb.DeclinedIntroduction, bool) {
	if n.mesh == nil {
		return nil, false
	}

	for _, declined := range n.mesh.DeclinedIntroductions() {
		if declined.GetSubject() == fingerprint {
			return declined, true
		}
	}

	return nil, false
}

// rememberDecline writes down that an introduced pairing ended because
// somebody said no, so that nobody's mesh asks again without meaning to.
func (n *Node) rememberDecline(pending *storepb.PendingPairing, answer ladulasv1.PairingAnswer, reason string) {
	if n.mesh == nil || !introduced(pending) {
		return
	}

	declined := &storepb.DeclinedIntroduction{
		Subject: pending.GetFingerprint(),
		Name:    pending.GetName(),
		Answer:  answer,
		Reason:  reason,
		At:      timestamppb.Now(),
	}

	for _, alias := range aliasesOf(pending) {
		declined.Introducers = append(declined.Introducers, alias.GetIntroducer())
	}

	if err := n.mesh.PutDeclinedIntroduction(declined); err != nil {
		n.log.Warn("could not remember a declined introduction",
			"peer", pending.GetName(), "error", err.Error())
	}
}

// dropAliasesOf takes an introducer's word off every pending pairing that
// stood on it, which is what revoking the introducer means; a pairing left
// standing on nobody's word ends.
func (n *Node) dropAliasesOf(introducer string) {
	n.pairingMu.Lock()
	defer n.pairingMu.Unlock()

	for _, pending := range n.trust.PendingPairings() {
		if aliasFrom(pending, introducer) == nil {
			continue
		}

		n.dropAliasLocked(pending, introducer, "the machine that introduced it was revoked")
	}
}

// dropAliasLocked takes one introducer's alias off a pending pairing, ending
// the pairing when it was the last. Callers hold pairingMu.
func (n *Node) dropAliasLocked(pending *storepb.PendingPairing, introducer, reason string) {
	updated, left := withoutAlias(pending, introducer)
	if left > 0 {
		if err := n.trust.PutPendingPairing(updated); err != nil {
			n.log.Warn("could not drop an introducer's word from a pairing",
				"peer", pending.GetName(), "error", err.Error())
		}

		return
	}

	if _, err := n.trust.RemovePendingPairing(pending.GetSessionId()); err != nil {
		n.log.Debug("a pending pairing was already gone",
			"session", pending.GetSessionId(), "error", err.Error())
	}

	n.cancelPrompt(pending.GetSessionId())
	n.forgetPendingTunnel(pending)

	n.engine.LogLifecycle(fmt.Sprintf("the pairing with %q, %s, ended: %s",
		pending.GetName(), pending.GetFingerprint(), reason))

	n.notifyPairing(pending.GetSessionId(), pairingEvent{
		kind:    pairingEnded,
		message: reason,
	})
}
