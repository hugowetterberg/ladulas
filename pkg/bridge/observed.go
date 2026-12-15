package bridge

import (
	"time"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// The views of an Observe stream's topics (decision CE).
//
// A shell that reads the daemon's Observe stream rather than the instance
// view draws the same views from it, so that a page drawn from a pushed topic
// and one drawn from GET /api/v1/instance say the same thing in the same
// words. These are the conversions the instance view makes, exported one per
// list; each is the function handleInstance uses, not a second copy of it.
// Each returns nil for an empty list, which is what an empty list in the
// instance view decodes to.

// KeyViews is the stored keys as the instance view lists them.
func KeyViews(keys []*ladulasv1.KeyInfo) []KeyView {
	var out []KeyView

	for _, key := range keys {
		out = append(out, storedKeyView(key))
	}

	return out
}

// BorrowedKeyViews is the keys paired machines hold for this one.
func BorrowedKeyViews(keys []*ladulasv1.BorrowedKeyStatus) []BorrowedKeyView {
	var out []BorrowedKeyView

	for _, key := range keys {
		out = append(out, borrowedKeyView(key))
	}

	return out
}

// KeyOfferViews is the keys paired machines have offered and nobody has
// answered (decision S).
func KeyOfferViews(offers []*ladulasv1.KeyOfferInfo) []KeyOfferView {
	var out []KeyOfferView

	for _, offer := range offers {
		out = append(out, keyOfferView(offer))
	}

	return out
}

// LocalKeyViews is the keys programs have parked in the agent (decision AU),
// with their remaining lifetimes said as of now.
func LocalKeyViews(keys []*ladulasv1.LocalKeyInfo, now time.Time) []LocalKeyView {
	var out []LocalKeyView

	for _, key := range keys {
		out = append(out, localKeyView(key, now))
	}

	return out
}

// GrantSummaries is the live grants.
func GrantSummaries(grants []*ladulasv1.Grant) []GrantSummaryView {
	var out []GrantSummaryView

	for _, grant := range grants {
		out = append(out, grantSummary(grant))
	}

	return out
}

// EndedGrantSummaries is the grants that ended in the last day (decision CD).
func EndedGrantSummaries(ended []*ladulasv1.EndedGrant) []GrantSummaryView {
	var out []GrantSummaryView

	for _, item := range ended {
		out = append(out, endedGrantSummary(item))
	}

	return out
}

// DelegationsOf is the daemon's account of the delegations it holds, as a host
// reports them.
func DelegationsOf(held []*ladulasv1.HeldDelegationInfo) []Delegation {
	out := make([]Delegation, 0, len(held))

	for _, item := range held {
		view := Delegation{
			Delegation: item.GetDelegation(),
			UseCount:   int(item.GetUseCount()),
			Unreported: int(item.GetUnreportedUses()),
		}

		if received := item.GetReceivedAt(); received != nil {
			view.ReceivedAt = received.AsTime()
		}

		out = append(out, view)
	}

	return out
}

// DelegationSummaries is the delegations as the instance view lists them.
func DelegationSummaries(held []Delegation) []DelegationSummaryView {
	var out []DelegationSummaryView

	for _, item := range held {
		out = append(out, delegationSummary(item))
	}

	return out
}

// EndorsementsOf is the daemon's account of the endorsements it holds, and
// RetractionsOf of the retractions, as a host reports them (decision AG).
func EndorsementsOf(held []*ladulasv1.HeldEndorsementInfo) []Endorsement {
	out := make([]Endorsement, 0, len(held))

	for _, item := range held {
		view := Endorsement{
			Endorsement:  item.GetEndorsement(),
			Published:    item.GetPublished(),
			InertBecause: item.GetInertBecause(),
			UseCount:     int(item.GetUseCount()),
			Unreported:   int(item.GetUnreportedUses()),
		}

		if received := item.GetReceivedAt(); received != nil {
			view.ReceivedAt = received.AsTime()
		}

		out = append(out, view)
	}

	return out
}

// RetractionsOf is the retractions, as a host reports them.
func RetractionsOf(taken []*ladulasv1.RetractionInfo) []Retraction {
	out := make([]Retraction, 0, len(taken))

	for _, item := range taken {
		view := Retraction{Retraction: item.GetRetraction()}

		if received := item.GetReceivedAt(); received != nil {
			view.ReceivedAt = received.AsTime()
		}

		out = append(out, view)
	}

	return out
}

// EndorsementSummaries is the endorsements as the instance view lists them.
func EndorsementSummaries(held []Endorsement) []EndorsementSummaryView {
	var out []EndorsementSummaryView

	for _, item := range held {
		out = append(out, endorsementSummary(item))
	}

	return out
}

// RetractionSummaries is the retractions as the instance view lists them.
func RetractionSummaries(held []Retraction) []RetractionSummaryView {
	var out []RetractionSummaryView

	for _, item := range held {
		out = append(out, retractionSummary(item))
	}

	return out
}

// PendingViewOf is a request waiting for a person, from the pending topic's
// summary of it: the row the instance view lists for a request this session
// was shown, with the address that answers it.
func PendingViewOf(item *ladulasv1.PendingRequestSummary) PendingView {
	view := PendingView{
		ID:      item.GetRequestId(),
		Kind:    kindName(item.GetKind()),
		Title:   item.GetTitle(),
		Subject: item.GetSubject(),
		URL:     "/?request=" + item.GetRequestId(),

		Requester:            item.GetRequester().GetName(),
		RequesterFingerprint: item.GetRequester().GetInstanceId(),
	}

	if created := item.GetCreatedAt(); created != nil {
		view.Since = created.AsTime().Format(time.RFC3339)
	}

	return view
}

// ActivityFromAudit is decision entries as the activity list draws them,
// newest first; entries that are not decisions are left out.
func ActivityFromAudit(entries []*ladulasv1.AuditEntry) []ActivityView {
	if len(entries) == 0 {
		return nil
	}

	return activityFromAudit(entries)
}

// MaxRecent is how many decisions the activity list holds.
const MaxRecent = maxRecent

// ListenViewOf is where the peer channel listens, in words (§8).
func ListenViewOf(state *ladulasv1.PeerListenState) ListenView {
	return listenView(state)
}

// TunnelViewOf is the tunnel upgrade as its switch draws it (decision AX).
func TunnelViewOf(state *ladulasv1.TunnelState) TunnelView {
	return tunnelView(state)
}
