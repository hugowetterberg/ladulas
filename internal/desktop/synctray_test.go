package desktop_test

import (
	"errors"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	syncapp "github.com/hugowetterberg/ladulas/internal/sync/app"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// Sync's part ranks by the decided precedence against the approvals' part:
// below an approval waiting and a sealed store, above a soft lock.
func TestSyncTrayRanks(t *testing.T) {
	conflicts := desktop.SyncTray(syncapp.TrayOf(&localv1.GetSyncSummaryResponse{
		State: localv1.SyncState_SYNC_STATE_CONFLICTS, Conflicts: 2,
	}, nil))
	if conflicts.Rank != desktop.RankSyncConflict || conflicts.Title != "Sync — 2 conflicts" {
		t.Errorf("conflicts: %+v", conflicts)
	}

	if r := conflicts.Items[0].Route; r != (desktop.Route{Name: desktop.RouteSync, ID: desktop.SyncConflicts}) {
		t.Errorf("a conflict opens %+v, not sync's conflicts", r)
	}

	behind := desktop.SyncTray(syncapp.TrayOf(&localv1.GetSyncSummaryResponse{
		State: localv1.SyncState_SYNC_STATE_SYNCING, SyncingProjects: 1,
	}, nil))
	if behind.Rank != desktop.RankPeerBehind {
		t.Errorf("syncing: %+v", behind)
	}

	if r := behind.Items[0].Route; r.Name != desktop.RouteSync {
		t.Errorf("a peer behind opens %+v, not sync's pages", r)
	}

	off := desktop.SyncTray(syncapp.TrayOf(nil, errors.New("no daemon")))
	if off.Rank != desktop.RankAllWell || len(off.Items) != 0 {
		t.Errorf("a sync process that is not running says something: %+v", off)
	}

	locked := desktop.CoreTray(true, bridge.LockView{State: bridge.StateLocked}, false, nil)
	if tray := desktop.Combine(locked, conflicts); tray.Rank != desktop.RankSyncConflict {
		t.Errorf("a soft lock outranks a conflict: %+v", tray)
	}

	sealed := desktop.CoreTray(true, bridge.LockView{State: bridge.StateSealed}, false, nil)
	if tray := desktop.Combine(sealed, conflicts); tray.Rank != desktop.RankSealed {
		t.Errorf("a conflict outranks a sealed store: %+v", tray)
	}

	if tray := desktop.Combine(desktop.CoreTray(true, bridge.LockView{}, false, nil), off); tray.Title != desktop.TrayTitle {
		t.Errorf("all well reads %q", tray.Title)
	}
}
