package desktop

import (
	"fmt"

	syncapp "github.com/hugowetterberg/ladulas/internal/sync/app"
)

// SyncTray is ladulas-sync's part of the one tray (decided 2026-12-08): an
// unresolved conflict outranks a peer that is behind, and both sit below an
// approval waiting and a sealed or unattached store, which stops sync
// anyway. A sync process that is not running says nothing: a machine
// without sync installed is not a machine with a problem, and a sealed one
// already says so in the approvals' part.
//
// The items open the window's Home until sync's pages are mounted in it.
func SyncTray(t syncapp.Tray) TrayPart {
	sum := t.Summary

	switch t.State {
	case syncapp.TrayConflicts:
		n := sum.GetConflicts()

		return TrayPart{
			Rank:  RankSyncConflict,
			Title: "Sync — " + plural(int(n), "conflict", "conflicts"),
			Items: []TrayItem{{
				Label: "Resolve sync conflicts (ladulas sync conflict list)",
				Route: Route{Name: RouteHome},
			}},
		}
	case syncapp.TraySyncing:
		label := "Syncing " + plural(int(sum.GetSyncingProjects()), "project", "projects")
		if sum.GetSyncingProjects() == 0 && sum.GetFirstScanFolders() > 0 {
			label = "First scan of " + plural(int(sum.GetFirstScanFolders()), "parent folder", "parent folders")
		}

		return TrayPart{
			Rank:  RankPeerBehind,
			Title: "Sync — " + label,
			Items: []TrayItem{{Label: label, Route: Route{Name: RouteHome}}},
		}
	case syncapp.TrayOffline, syncapp.TraySynced:
	}

	return TrayPart{Rank: RankAllWell, Title: TrayTitle}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}

	return fmt.Sprintf("%d %s", n, many)
}

// SetSync puts sync's part on the tray.
func (d *Desktop) SetSync(part TrayPart) {
	d.mu.Lock()
	d.sync = part
	d.mu.Unlock()

	d.refreshTray()
}
