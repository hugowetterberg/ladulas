package app_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/app"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// trayBound is how soon the tray must show a change: within seconds, as
// the design asks, with the default poll interval.
const trayBound = app.DefaultPollInterval + 3*time.Second

// gate holds file sync's apply at a failpoint while it is closed.
type gate struct {
	mu   sync.Mutex
	open chan struct{}
}

func newGate() *gate {
	g := gate{open: make(chan struct{})}
	close(g.open)

	return &g
}

func (g *gate) failpoint(point string) error {
	if point != filesync.FailAfterIntent {
		return nil
	}

	g.mu.Lock()
	ch := g.open
	g.mu.Unlock()

	<-ch

	return nil
}

func (g *gate) close() {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.open = make(chan struct{})
}

func (g *gate) release() {
	g.mu.Lock()
	defer g.mu.Unlock()

	close(g.open)
}

// trays records what a monitor reports.
type trays struct {
	t  *testing.T
	ch chan app.Tray
}

func watchTray(t *testing.T, b *app.Backend) *trays {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	tr := trays{t: t, ch: make(chan app.Tray, 100)}

	go func() {
		defer close(done)

		app.NewMonitor(b, 0).Run(ctx, func(x app.Tray) { tr.ch <- x })
	}()

	t.Cleanup(func() {
		cancel()
		<-done
	})

	return &tr
}

// await waits for the tray to satisfy cond, at most trayBound from now.
func (tr *trays) await(what string, cond func(app.Tray) bool) app.Tray {
	tr.t.Helper()

	start := time.Now()
	timeout := time.After(trayBound)

	for {
		select {
		case x := <-tr.ch:
			if cond(x) {
				tr.t.Logf("tray shows %s after %v: %s %q", what, time.Since(start).Round(time.Millisecond),
					x.Title(), x.Lines())

				return x
			}
		case <-timeout:
			tr.t.Fatalf("the tray did not show %s within %v", what, trayBound)
		}
	}
}

func state(s app.TrayState) func(app.Tray) bool {
	return func(x app.Tray) bool { return x.State == s }
}

// TestTrayFollowsState: the tray reflects the sync state within seconds
// of a change, and survives the daemon stopping.
func TestTrayFollowsState(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the tray's poll interval")
	}

	g := newGate()
	d := newDeskWith(t, filesync.Options{Failpoint: g.failpoint})
	w, h := d.workstation, d.headless
	tr := watchTray(t, d.backend)

	tr.await("synced", state(app.TraySynced))

	// The headless peer is held before it puts the file in place, so the
	// workstation's project is syncing until it is let go.
	g.close()
	w.write("a.txt", "a")
	w.scan()

	x := tr.await("syncing", state(app.TraySyncing))
	if x.Summary.GetSyncingProjects() != 1 {
		t.Errorf("summary = %v", x.Summary)
	}

	g.release()
	tr.await("synced again", state(app.TraySynced))
	eventually(t, "the headless peer has a.txt", hasContent(h, "a.txt", "a"))

	// A pairing request is listed while the state stays synced.
	c := startPeer(t, "newcomer")
	_, err := c.Client.Peers.AddPeer(t.Context(), &localv1.AddPeerRequest{
		Addresses: []string{w.PeerAddr()}, Id: w.ID(),
	})
	must(t, err)

	tr.await("the pairing request", func(x app.Tray) bool {
		return x.State == app.TraySynced && slices.Contains(x.Lines(), "1 pairing request")
	})

	// A conflict, which takes stopping both daemons: the tray is offline
	// meanwhile, and recovers.
	makeConflict(t, w, h)

	x = tr.await("the conflict", state(app.TrayConflicts))
	if x.Title() != "psync: 1 conflict" {
		t.Errorf("title = %q", x.Title())
	}

	list, err := d.backend.Session(app.Local).Conflicts(t.Context(), false)
	must(t, err)

	_, err = d.backend.Session(app.Local).ResolveConflict(t.Context(), list[0].GetId(),
		localv1.ConflictResolution_CONFLICT_RESOLUTION_KEEP_CURRENT)
	must(t, err)

	tr.await("the conflict resolved", state(app.TraySynced))

	w.stop()

	x = tr.await("the daemon stopped", state(app.TrayOffline))
	if x.Title() != "psync: daemon not running" {
		t.Errorf("title = %q", x.Title())
	}

	w.resume()
	tr.await("the daemon back", state(app.TraySynced))
}

func TestTrayOf(t *testing.T) {
	cases := []struct {
		sum   *localv1.GetSyncSummaryResponse
		state app.TrayState
		title string
	}{
		{nil, app.TrayOffline, "psync: daemon not running"},
		{&localv1.GetSyncSummaryResponse{State: localv1.SyncState_SYNC_STATE_SYNCED}, app.TraySynced, "psync: synced"},
		{
			&localv1.GetSyncSummaryResponse{State: localv1.SyncState_SYNC_STATE_SYNCING, SyncingProjects: 2},
			app.TraySyncing, "psync: syncing 2 projects",
		},
		{
			&localv1.GetSyncSummaryResponse{State: localv1.SyncState_SYNC_STATE_SYNCING, FirstScanFolders: 1},
			app.TraySyncing, "psync: first scan of 1 parent folder",
		},
		{&localv1.GetSyncSummaryResponse{
			State: localv1.SyncState_SYNC_STATE_SYNCING, SyncingProjects: 1, FirstScanFolders: 2,
		}, app.TraySyncing, "psync: syncing 1 project"},
		{
			&localv1.GetSyncSummaryResponse{State: localv1.SyncState_SYNC_STATE_CONFLICTS, Conflicts: 3},
			app.TrayConflicts, "psync: 3 conflicts",
		},
	}

	for _, c := range cases {
		x := app.TrayOf(c.sum, nil)
		if x.State != c.state || x.Title() != c.title {
			t.Errorf("%v: %v %q", c.sum, x.State, x.Title())
		}
	}

	x := app.TrayOf(&localv1.GetSyncSummaryResponse{
		PendingPeers: 1, PendingLargeFiles: 2, PairedPeers: 3, ConnectedPeers: 2,
	}, nil)

	want := []string{"1 pairing request", "2 large files waiting for approval", "2 of 3 peers connected"}
	if !slices.Equal(x.Lines(), want) {
		t.Errorf("lines = %q", x.Lines())
	}

	if !x.Equal(app.TrayOf(&localv1.GetSyncSummaryResponse{
		PendingPeers: 1, PendingLargeFiles: 2, PairedPeers: 3, ConnectedPeers: 2,
	}, nil)) || x.Equal(app.TrayOf(nil, nil)) {
		t.Error("Equal")
	}
}
