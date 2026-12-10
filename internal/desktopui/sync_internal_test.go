package desktopui

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/sync/appui"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// The tray names sync's conflicts page by the sync pages' own name for it.
func TestSyncConflictsIsTheSyncPagesName(t *testing.T) {
	if desktop.SyncConflicts != appui.PageConflicts {
		t.Errorf("the tray opens %q, the sync pages call it %q", desktop.SyncConflicts, appui.PageConflicts)
	}
}

// TestSyncPageWithoutSync: a window that does not watch ladulas-sync says
// so on the Sync page rather than drawing pages with nothing behind them.
func TestSyncPageWithoutSync(t *testing.T) {
	u, _, onUI := newUI(t, bridge.Options{Lock: &fakeLock{state: bridge.StateUnlocked}})
	poll(u)

	onUI(func() { u.navigate(desktop.Route{Name: desktop.RouteSync}) })

	if got := read(onUI, func() string { return texts(u.page) }); !strings.Contains(got, "not watching ladulas-sync") {
		t.Errorf("the Sync page reads %q", got)
	}

	if !read(onUI, u.nav.sync.Selected) {
		t.Error("the sidebar does not mark Sync")
	}
}

// TestSyncPagesMount: sync's pages are drawn in the pane, on the page the
// route names, and kept when the window goes elsewhere and back.
func TestSyncPagesMount(t *testing.T) {
	inst := daemontest.Start(t, "workstation", daemontest.WithLogLevel(slog.LevelWarn))

	u, _, onUI := newUI(t, bridge.Options{Lock: &fakeLock{state: bridge.StateUnlocked}})
	u.syncSocket = inst.Config.SocketPath

	t.Cleanup(func() {
		if u.syncUI != nil {
			u.syncUI.Wait()
		}
	})

	poll(u)

	onUI(func() { u.navigate(desktop.Route{Name: desktop.RouteSync, ID: desktop.SyncConflicts}) })

	first := read(onUI, func() *appui.UI { return u.syncUI })
	if first == nil {
		t.Fatal("the sync pages were not built")
	}

	first.Wait()

	if got := read(onUI, func() string { return texts(u.page) }); !strings.Contains(got, "Conflicts") {
		t.Errorf("the conflicts page reads %q", got)
	}

	onUI(func() { u.navigate(desktop.Route{Name: desktop.RouteKeys}) })
	onUI(func() { u.navigate(desktop.Route{Name: desktop.RouteSync}) })

	if again := read(onUI, func() *appui.UI { return u.syncUI }); again != first {
		t.Error("going to Keys and back built the sync pages again")
	}

	first.Wait()
}
