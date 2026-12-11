package desktopui

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	syncapp "github.com/hugowetterberg/ladulas/internal/sync/app"
	"github.com/hugowetterberg/ladulas/internal/sync/appui"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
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

	// Sync is the sync pages' Home, with no sidebar of their own.
	if got := read(onUI, func() string { return texts(u.page) }); !strings.Contains(got, "Everything is in sync") {
		t.Errorf("the Sync page reads %q", got)
	}
}

// syncWindow is a window watching a sync daemon that has one parent
// folder, work, with a project in it.
func syncWindow(t *testing.T, opts bridge.Options) (*UI, func(func()), *daemontest.Instance, string) {
	t.Helper()

	inst := daemontest.Start(t, "workstation", daemontest.WithLogLevel(slog.LevelWarn))

	root := filepath.Join(t.TempDir(), "work")
	if err := os.MkdirAll(filepath.Join(root, "proj"), 0o755); err != nil {
		t.Fatal(err)
	}

	res, err := inst.Client.Folders.AddFolder(t.Context(), &localv1.AddFolderRequest{Path: root})
	if err != nil {
		t.Fatal(err)
	}

	if opts.Lock == nil {
		opts.Lock = &fakeLock{state: bridge.StateUnlocked}
	}

	u, _, onUI := newUI(t, opts)
	u.syncSocket = inst.Config.SocketPath

	t.Cleanup(func() {
		if u.syncUI != nil {
			u.syncUI.Wait()
		}
	})

	poll(u)

	return u, onUI, inst, res.GetFolder().GetFolderId()
}

// TestSyncFoldersInSidebar: sync's parent folders are listed in the
// sidebar below the machines, each opening its folder's page; the folder
// stays marked on its projects' pages, and Sync on the pages it links to.
func TestSyncFoldersInSidebar(t *testing.T) {
	u, onUI, _, id := syncWindow(t, bridge.Options{})

	onUI(u.refreshSync)

	eventually(t, "the sidebar lists the folder", func() bool {
		u.syncUI.Wait()

		return read(onUI, func() bool { return u.nav.folderItems[id] != nil })
	})

	item := read(onUI, func() *kit.NavItem { return u.nav.folderItems[id] })
	if item.Text() != "work" {
		t.Errorf("the folder is listed as %q", item.Text())
	}

	if !read(onUI, u.nav.foldersLabel.Visible) || !read(onUI, u.nav.addFolder.Visible) {
		t.Error("the folders section has no label or no Add a folder")
	}

	onUI(func() { item.Tapped(nil) })
	u.syncUI.Wait()

	if r := read(onUI, func() desktop.Route { return u.route }); r.Name != desktop.RouteSync || r.ID != appui.FolderPlace(id) {
		t.Errorf("the folder opened %+v", r)
	}

	if got := read(onUI, func() string { return texts(u.page) }); !strings.Contains(got, "work") ||
		strings.Contains(got, "Everything is in sync") {
		t.Errorf("the folder page reads %q", got)
	}

	if !read(onUI, item.Selected) || read(onUI, u.nav.sync.Selected) {
		t.Error("the sidebar does not mark the folder, or marks Sync too")
	}

	// A project's page, reached from the folder's: the folder stays marked.
	onUI(func() { u.syncUI.ShowProject(id, "proj", false) })
	u.syncUI.Wait()

	if !read(onUI, item.Selected) {
		t.Error("the folder is not marked on its project's page")
	}

	// Conflicts, linked from Home: Sync is marked.
	onUI(func() { u.syncUI.Show(appui.PageConflicts) })
	u.syncUI.Wait()

	if read(onUI, item.Selected) || !read(onUI, u.nav.sync.Selected) {
		t.Error("on Conflicts, the folder is still marked or Sync is not")
	}

	// Add a folder opens Settings on its folders tab, and stays marked.
	onUI(func() { u.nav.addFolder.Tapped(nil) })
	u.syncUI.Wait()

	if !read(onUI, u.nav.addFolder.Selected) || read(onUI, u.nav.sync.Selected) {
		t.Error("Add a folder is not marked on the tab it opened")
	}

	if got := read(onUI, func() string { return texts(u.page) }); !strings.Contains(got, "Join a folder") {
		t.Errorf("Add a folder opened %q", got)
	}
}

// TestSyncOnMachinePage: a paired machine's page says how sync stands with
// it, which is where sync's own list of devices went, and manages its sync
// when its tier lets this machine.
func TestSyncOnMachinePage(t *testing.T) {
	h := daemontest.Start(t, "headless", daemontest.WithLogLevel(slog.LevelWarn))

	var fingerprint string

	u, onUI, w, _ := syncWindow(t, bridge.Options{
		Peers: func() []bridge.PeerView {
			return []bridge.PeerView{{Name: "headless", Fingerprint: fingerprint, State: "connected"}}
		},
	})

	fingerprint = h.ID()

	daemontest.Pair(t, w, h)
	daemontest.Administers(t, h, w, true)

	poll(u)

	eventually(t, "sync can manage headless", func() bool {
		onUI(u.refreshSync)
		u.syncUI.Wait()

		m, ok := u.syncUI.Machine(fingerprint)

		return ok && m.Manageable && m.Online
	})

	onUI(func() { u.navigate(desktop.Route{Name: desktop.RoutePeer, ID: fingerprint}) })

	got := read(onUI, func() string { return texts(u.page) })
	if !strings.Contains(got, "Sync") || !strings.Contains(got, "Online.") {
		t.Fatalf("the machine page reads %q", got)
	}

	manage := read(onUI, func() *widget.Button { return button(u.page, "Manage its sync") })
	if manage == nil {
		t.Fatal("no Manage its sync")
	}

	onUI(func() { test.Tap(manage) })
	u.syncUI.Wait()

	if u.syncUI.Target() != syncapp.Target(fingerprint) {
		t.Errorf("managing %q", u.syncUI.Target())
	}

	if r := read(onUI, func() desktop.Route { return u.route }); r.Name != desktop.RouteSync {
		t.Errorf("Manage opened %+v", r)
	}

	if got := read(onUI, func() string { return texts(u.page) }); !strings.Contains(got, "Managing headless's sync") {
		t.Errorf("the Sync page reads %q", got)
	}

	// The route stays Sync's while the pages manage the peer, and a
	// repaint of it — the gate passing, say — leaves them there.
	if r := read(onUI, func() desktop.Route { return u.route }); r != (desktop.Route{Name: desktop.RouteSync}) {
		t.Errorf("managing the peer, the route is %+v", r)
	}

	onUI(func() { u.paint(true) })
	u.syncUI.Wait()

	if u.syncUI.Target() != syncapp.Target(fingerprint) {
		t.Errorf("a repaint left the pages on %q", u.syncUI.Target())
	}

	if !read(onUI, u.nav.sync.Selected) {
		t.Error("managing the peer, the sidebar does not mark Sync")
	}

	// The sidebar's folders are this machine's: opening one leaves the
	// peer's sync.
	eventually(t, "the sidebar lists the folder", func() bool {
		return read(onUI, func() bool { return len(u.nav.folderItems) == 1 })
	})

	onUI(func() {
		for _, item := range u.nav.folderItems {
			item.Tapped(nil)
		}
	})
	u.syncUI.Wait()

	if u.syncUI.Target() != syncapp.Local {
		t.Errorf("a folder in the sidebar left the pages on %q", u.syncUI.Target())
	}
}
