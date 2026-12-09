package desktop_test

import (
	"slices"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

func TestCombinePrecedence(t *testing.T) {
	// Least urgent first, as decided: an approval waiting > sealed or not
	// attached > a sync conflict > a peer behind > soft-locked > all well.
	order := []desktop.Rank{
		desktop.RankAllWell,
		desktop.RankSoftLocked,
		desktop.RankPeerBehind,
		desktop.RankSyncConflict,
		desktop.RankSealed,
		desktop.RankApproval,
	}

	for i := 1; i < len(order); i++ {
		low := desktop.TrayPart{Rank: order[i-1], Title: order[i-1].String()}
		high := desktop.TrayPart{Rank: order[i], Title: order[i].String()}

		for _, parts := range [][]desktop.TrayPart{{low, high}, {high, low}} {
			tray := desktop.Combine(parts...)

			if tray.Rank != high.Rank || tray.Title != high.Title {
				t.Errorf("%s did not outrank %s: %+v", high.Rank, low.Rank, tray)
			}
		}
	}
}

func TestCombineListsEveryPartsItems(t *testing.T) {
	sync := desktop.TrayPart{
		Rank:  desktop.RankSyncConflict,
		Title: "psync — a conflict",
		Items: []desktop.TrayItem{{Label: "conflict", Route: desktop.Route{Name: "conflicts"}}},
	}
	core := desktop.TrayPart{
		Rank:  desktop.RankApproval,
		Title: "Ladulås — 1 waiting",
		Items: []desktop.TrayItem{{Label: "Sign a commit", Route: desktop.Route{Name: desktop.RouteRequest, ID: "a"}}},
	}

	tray := desktop.Combine(sync, core)

	labels := []string{}
	for _, item := range tray.Items {
		labels = append(labels, item.Label)
	}

	if !slices.Equal(labels, []string{"Sign a commit", "conflict"}) {
		t.Errorf("items: %v", labels)
	}

	if empty := desktop.Combine(); empty.Rank != desktop.RankAllWell || empty.Title != desktop.TrayTitle {
		t.Errorf("nothing to say: %+v", empty)
	}
}

func TestCoreTray(t *testing.T) {
	unlocked := bridge.LockView{State: bridge.StateUnlocked}
	waiting := []desktop.Waiting{{ID: "a", Title: "Sign a commit"}}

	cases := map[string]struct {
		attached bool
		lock     bridge.LockView
		waiting  []desktop.Waiting
		rank     desktop.Rank
	}{
		"not attached":    {false, unlocked, nil, desktop.RankSealed},
		"daemon gone":     {true, bridge.LockView{State: bridge.StateNotRunning}, nil, desktop.RankSealed},
		"sealed":          {true, bridge.LockView{State: bridge.StateSealed}, nil, desktop.RankSealed},
		"no store":        {true, bridge.LockView{State: bridge.StateNoStore}, nil, desktop.RankSealed},
		"locked":          {true, bridge.LockView{State: bridge.StateLocked}, nil, desktop.RankSoftLocked},
		"all well":        {true, unlocked, nil, desktop.RankAllWell},
		"waiting":         {true, unlocked, waiting, desktop.RankApproval},
		"waiting, locked": {true, bridge.LockView{State: bridge.StateLocked}, waiting, desktop.RankApproval},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			part := desktop.CoreTray(tc.attached, tc.lock, false, tc.waiting)

			if part.Rank != tc.rank || part.Title == "" {
				t.Errorf("%+v", part)
			}
		})
	}

	part := desktop.CoreTray(true, unlocked, false, waiting)
	if len(part.Items) != 1 || part.Items[0].Route != (desktop.Route{Name: desktop.RouteRequest, ID: "a"}) {
		t.Errorf("a waiting request does not deep-link: %+v", part.Items)
	}
}

// Away is said on the menu, linking to the rules, whatever the icon says.
func TestCoreTrayAway(t *testing.T) {
	locked := bridge.LockView{State: bridge.StateLocked}

	part := desktop.CoreTray(true, locked, true, nil)
	if part.Rank != desktop.RankSoftLocked {
		t.Errorf("rank %v", part.Rank)
	}

	last := part.Items[len(part.Items)-1]
	if last.Label != desktop.AwayLabel || last.Route.Name != desktop.RouteRules {
		t.Errorf("the last item is %+v", last)
	}

	if part := desktop.CoreTray(false, locked, true, nil); len(part.Items) != 0 {
		t.Errorf("a detached tray says away: %+v", part.Items)
	}
}
