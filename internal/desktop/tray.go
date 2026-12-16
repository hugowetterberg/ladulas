package desktop

import (
	"fmt"
	"slices"

	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// The tray: what is always visible, and what it says first.
//
// The tray is built from parts. The approvals contribute one and sync
// contributes another; Combine decides
// what the icon shows by precedence and lists every part's items. The window
// draws the result, as icon variants by Rank, and decides nothing.

// Rank is how urgently a tray part wants attention. Higher outranks lower.
type Rank int

// The ranks, least urgent first (decided 2026-12-08). A sealed box stops sync
// and approvals silently, so it outranks sync news; an approval waiting
// outranks everything, because somebody is waiting on it.
const (
	// RankAllWell is nothing to say.
	RankAllWell Rank = iota
	// RankSoftLocked is a locked store: the keys are here and a paired
	// approver can still answer, but nothing at this machine can.
	RankSoftLocked
	// RankPeerBehind is a machine sync is waiting on.
	RankPeerBehind
	// RankSyncConflict is a sync conflict waiting to be resolved.
	RankSyncConflict
	// RankChildDown is one of the daemon's children down (decision BO): the
	// sync process or the broker blocked on something a person has to do,
	// or restarting after it ended. It outranks sync's news, which a sync
	// process that is down cannot give, and ranks below a sealed store,
	// which stops everything.
	RankChildDown
	// RankSealed is a store with no key in it, no store, or no daemon to
	// attach to: nothing here can sign.
	RankSealed
	// RankApproval is a request waiting for an answer.
	RankApproval
)

func (r Rank) String() string {
	switch r {
	case RankAllWell:
		return "all well"
	case RankSoftLocked:
		return "soft-locked"
	case RankPeerBehind:
		return "peer behind"
	case RankSyncConflict:
		return "sync conflict"
	case RankChildDown:
		return "child down"
	case RankSealed:
		return "sealed"
	case RankApproval:
		return "approval waiting"
	default:
		return fmt.Sprintf("Rank(%d)", int(r))
	}
}

// TrayItem is one attention item on the menu, which deep-links into the
// window.
type TrayItem struct {
	Label string
	Route Route
}

// TrayPart is what one section of the application has to say on the tray.
type TrayPart struct {
	Rank  Rank
	Title string
	Items []TrayItem
}

// Tray is what the tray shows: the icon by Rank, the title item, and the
// attention items under it.
type Tray struct {
	Rank  Rank
	Title string
	Items []TrayItem
	// Quiet is do-not-disturb, which the menu offers and says.
	Quiet Quiet
}

// TrayTitle is the title item when nothing has anything to say.
const TrayTitle = "Ladulås"

// Combine folds the parts into one tray. The most urgent part names the
// icon and the title; every part's items are listed, the most urgent part's
// first, and parts of equal rank keep the order they were given in.
func Combine(parts ...TrayPart) Tray {
	ordered := slices.Clone(parts)

	slices.SortStableFunc(ordered, func(a, b TrayPart) int {
		return int(b.Rank) - int(a.Rank)
	})

	tray := Tray{Rank: RankAllWell, Title: TrayTitle}

	if len(ordered) > 0 {
		tray.Rank = ordered[0].Rank
		tray.Title = ordered[0].Title
	}

	for _, part := range ordered {
		tray.Items = append(tray.Items, part.Items...)
	}

	return tray
}

// CoreTray is the approvals' part: whether the front end is attached, what
// the store is doing, and what is waiting.
//
// "Not attached" is a state to draw rather than leave blank, because a
// desktop application that draws nothing while the daemon is down is
// indistinguishable from one that is working and has nothing to say.
//
// Away (decision BC) is said as an item rather than a rank of its own: with
// the window attached it is only ever on behind a soft lock, which already
// has its icon, and what it adds is the consequence — the tool rules have
// stopped answering, and every tool request is going to the phone.
func CoreTray(attached bool, lock bridge.LockView, away bool, waiting []Waiting) TrayPart {
	part := coreTray(attached, lock, waiting)

	if away && attached && lock.State != bridge.StateNotRunning {
		part.Items = append(part.Items, TrayItem{
			Label: AwayLabel,
			Route: Route{Name: RouteRules},
		})
	}

	return part
}

// AwayLabel is the tray's line for away mode.
const AwayLabel = "Away — tool rules are not answering"

func coreTray(attached bool, lock bridge.LockView, waiting []Waiting) TrayPart {
	if !attached || lock.State == bridge.StateNotRunning {
		return TrayPart{Rank: RankSealed, Title: "Ladulås — not attached"}
	}

	if len(waiting) > 0 {
		part := TrayPart{
			Rank:  RankApproval,
			Title: fmt.Sprintf("Ladulås — %d waiting", len(waiting)),
		}

		for _, req := range waiting {
			part.Items = append(part.Items, TrayItem{
				Label: req.Title,
				Route: Route{Name: RouteRequest, ID: req.ID},
			})
		}

		return part
	}

	unlock := []TrayItem{{Label: "Unlock…", Route: Route{Name: RouteSettings}}}

	switch lock.State {
	case bridge.StateSealed:
		return TrayPart{Rank: RankSealed, Title: "Ladulås — sealed", Items: unlock}
	case bridge.StateNoStore:
		return TrayPart{
			Rank:  RankSealed,
			Title: "Ladulås — no store yet",
			Items: []TrayItem{{Label: "Set up…", Route: Route{Name: RouteSettings}}},
		}
	case bridge.StateLocked:
		return TrayPart{Rank: RankSoftLocked, Title: "Ladulås — locked", Items: unlock}
	default:
		return TrayPart{Rank: RankAllWell, Title: TrayTitle}
	}
}

// ChildrenTray is the daemon's children's part (decision BO): nothing while
// they run, and the most urgent of them when one is blocked or restarting.
// A child stopped by hand says nothing: somebody stopped it on purpose.
func ChildrenTray(children []bridge.ChildView) TrayPart {
	part := TrayPart{Rank: RankAllWell, Title: TrayTitle}

	for _, c := range children {
		var label string

		switch c.State {
		case bridge.ChildBlocked:
			label = childLabel(c.Name) + " is blocked"
		case bridge.ChildRestarting:
			label = childLabel(c.Name) + " is restarting"
		default:
			continue
		}

		if part.Rank != RankChildDown || c.State == bridge.ChildBlocked {
			part.Rank = RankChildDown
			part.Title = "Ladulås — " + label
		}

		part.Items = append(part.Items, TrayItem{
			Label: label,
			Route: Route{Name: RouteSettings},
		})
	}

	return part
}

func childLabel(name string) string {
	switch name {
	case "sync":
		return "Sync"
	case "broker":
		return "The broker"
	default:
		return name
	}
}
