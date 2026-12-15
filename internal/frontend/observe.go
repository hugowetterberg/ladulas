package frontend

import (
	"github.com/hugowetterberg/ladulas/internal/child"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// LockViewOf is the lock topic of an Observe stream (decision CE) as the
// window draws a store state: the same view Status gives the gate, so that a
// state pushed and a state asked for read alike.
func LockViewOf(lock *ladulasv1.ObservedLock) bridge.LockView {
	return bridge.LockView{
		State:           bridge.StateWord(lock.GetState()),
		Reason:          lock.GetReason(),
		Passphrase:      lock.GetPassphraseWrapping(),
		KeyringEnrolled: lock.GetKeyringEnrolled(),
	}
}

// ChildViews is the daemon's children as the window and the tray draw them
// (decision BO), from Status or from the children topic.
func ChildViews(children []*ladulasv1.ChildStatus) []bridge.ChildView {
	var out []bridge.ChildView

	for _, c := range children {
		out = append(out, bridge.ChildView{
			Name:     c.GetName(),
			State:    child.StateWord(c.GetState()),
			Reason:   c.GetReason(),
			Pid:      c.GetPid(),
			Restarts: c.GetRestarts(),
			LastExit: c.GetLastExit(),
		})
	}

	return out
}

// ToolCounts is the tools topic as the sidebar draws it: how many MCP
// servers, published commands and secrets there are, and how many tool rules
// the daemon does not believe (decision BP). Sealed is a store that cannot
// say.
type ToolCounts struct {
	Sealed       bool
	Servers      int
	Commands     int
	Secrets      int
	RuleProblems int
}

// ToolCountsOf is the tools topic's counts.
func ToolCountsOf(tools *ladulasv1.ObservedTools) ToolCounts {
	return ToolCounts{
		Sealed:       tools.GetSealed(),
		Servers:      int(tools.GetMcpServers()),
		Commands:     int(tools.GetPublishedCommands()),
		Secrets:      int(tools.GetSecrets()),
		RuleProblems: len(tools.GetRules().GetProblems()),
	}
}

// ApplyObserved puts an Observe event's topic into view (decision CE): the
// fields of the instance view that topic carries are replaced, and the rest
// left as they were. It is GET /api/v1/instance assembled a topic at a time,
// from the same conversions, so that a window drawing from the stream draws
// what it drew from the instance view.
//
// A topic that needs the store and says it is sealed empties its fields, as a
// sealed instance's listings did. Activity is the one topic that is added to
// rather than replaced: its first event is the latest decisions and the ones
// after it only the new ones. The tools topic carries nothing the instance
// view holds; ToolCountsOf reads it.
//
// Nothing here reads the clock (decision CE): the view carries instants and
// the words that do not go stale, and the window says how long ago or how
// long left when it draws. A view that said "in 4h 31m" or "last seen 4m
// ago" would be wrong a minute after the event that brought it, and the same
// topic applied again would differ with nothing having happened.
func ApplyObserved(view *bridge.InstanceView, event *ladulasv1.ObserveEvent) {
	switch state := event.GetState().(type) {
	case *ladulasv1.ObserveEvent_Lock:
		lock := LockViewOf(state.Lock)

		view.Lock = &lock
		view.Away = state.Lock.GetAway()
		view.Name = state.Lock.GetInstanceName()
		view.Fingerprint = state.Lock.GetFingerprint()

		// What Status-reading hosts call an instance that cannot yet say.
		if view.Name == "" {
			view.Name = "Ladulås"
		}
	case *ladulasv1.ObserveEvent_Children:
		view.Children = ChildViews(state.Children.GetChildren())
	case *ladulasv1.ObserveEvent_Pending:
		view.Pending = nil

		for _, item := range state.Pending.GetRequests() {
			view.Pending = append(view.Pending, bridge.PendingViewOf(item))
		}
	case *ladulasv1.ObserveEvent_Peers:
		view.Peers = nil

		for _, peer := range state.Peers.GetPeers() {
			view.Peers = append(view.Peers, peerView(peer))
		}
	case *ladulasv1.ObserveEvent_Pairings:
		view.Pairings = nil

		if pairings := state.Pairings.GetPairings(); len(pairings) > 0 {
			view.Pairings = bridge.PairingSummaries(pairings)
		}
	case *ladulasv1.ObserveEvent_Keys:
		keys := state.Keys

		view.Keys = bridge.KeyViews(keys.GetStored())
		view.Borrowed = bridge.BorrowedKeyViews(keys.GetBorrowed())
		view.Offers = bridge.KeyOfferViews(keys.GetOffers())
		view.LocalKeys = bridge.LocalKeyViews(keys.GetLocal())
	case *ladulasv1.ObserveEvent_Grants:
		grants := state.Grants

		view.Grants = bridge.GrantSummaries(grants.GetGrants())
		view.EndedGrants = bridge.EndedGrantSummaries(grants.GetEnded())
		view.Delegations = bridge.DelegationSummaries(
			bridge.DelegationsOf(grants.GetDelegations()))
	case *ladulasv1.ObserveEvent_Endorsements:
		held := state.Endorsements

		view.Endorsements = bridge.EndorsementSummaries(
			bridge.EndorsementsOf(held.GetEndorsements()))
		view.Retractions = bridge.RetractionSummaries(
			bridge.RetractionsOf(held.GetRetractions()))
	case *ladulasv1.ObserveEvent_Activity:
		applyActivity(view, state.Activity)
	case *ladulasv1.ObserveEvent_Settings:
		applySettings(view, state.Settings)
	case *ladulasv1.ObserveEvent_GrantUses, *ladulasv1.ObserveEvent_Tools:
		// Nothing in the instance view: a grant's own uses are its
		// summary's, and the tools counts are ToolCountsOf's.
	}
}

// applyActivity puts the latest decisions in front of the list, newest first,
// and keeps as many as the instance view does.
func applyActivity(view *bridge.InstanceView, activity *ladulasv1.ObservedActivity) {
	fresh := bridge.ActivityFromAudit(activity.GetEntries())

	if activity.GetSnapshot() {
		view.Recent = fresh

		return
	}

	if len(fresh) == 0 {
		return
	}

	recent := append(fresh, view.Recent...)
	if len(recent) > bridge.MaxRecent {
		recent = recent[:bridge.MaxRecent]
	}

	view.Recent = recent
}

// applySettings is the settings topic. What needs the store — the tunnel and
// unlock at login — is left out while it is sealed, as the instance view left
// out what it could not read; the policy, where the channel listens and where
// the files are are answered in every state.
func applySettings(view *bridge.InstanceView, settings *ladulasv1.ObservedSettings) {
	view.Settings = nil
	view.Listen = nil
	view.Tunnel = nil
	view.UnlockAtLogin = nil
	view.Locations = nil

	if policy := settings.GetPolicy(); policy != nil {
		drawn := settingsView(policy)
		view.Settings = &drawn
	}

	if listen := settings.GetListen(); listen != nil {
		drawn := bridge.ListenViewOf(listen)
		view.Listen = &drawn
	}

	if tunnel := settings.GetTunnel(); tunnel != nil && !settings.GetSealed() {
		drawn := bridge.TunnelViewOf(tunnel)
		view.Tunnel = &drawn
	}

	if keyring := settings.GetKeyring(); keyring != nil {
		view.UnlockAtLogin = &bridge.UnlockAtLoginView{
			Enrolled:           keyring.GetEnrolled(),
			PassphraseWrapping: keyring.GetPassphraseWrapping(),
		}
	}

	for _, location := range locationsOf(settings.GetLocations()) {
		view.Locations = append(view.Locations, bridge.LocationView(location))
	}
}

// ForgetStore empties what the instance view holds from the store, for a
// host that hears the store was sealed. The stream says sealed for every
// store topic it watches, but a host watching only some of them (a hidden
// window watches the lock and its children) would otherwise keep the rest
// in memory through the seal, and a sealed instance holds nothing from its
// store (§10).
func ForgetStore(view *bridge.InstanceView) {
	view.Peers = nil
	view.Pairings = nil
	view.Keys = nil
	view.Borrowed = nil
	view.Offers = nil
	view.LocalKeys = nil
	view.Grants = nil
	view.EndedGrants = nil
	view.Delegations = nil
	view.Endorsements = nil
	view.Retractions = nil
}
