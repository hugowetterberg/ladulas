package mcpserver_test

import (
	"sync"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/mcpserver"
)

// scanGate holds a daemon's first scan of its folder until it is opened.
type scanGate struct {
	started     chan struct{}
	release     chan struct{}
	startOnce   sync.Once
	releaseOnce sync.Once
}

func newScanGate() *scanGate {
	return &scanGate{started: make(chan struct{}), release: make(chan struct{})}
}

func (g *scanGate) hold(string) {
	g.startOnce.Do(func() { close(g.started) })
	<-g.release
}

func (g *scanGate) open() {
	g.releaseOnce.Do(func() { close(g.release) })
}

// startHeldPeer starts a peer whose first scan waits for the gate. The
// gate opens at the latest when the test ends, before the daemon stops.
func startHeldPeer(t *testing.T, name string, gate *scanGate, opts filesync.Options) *peer {
	t.Helper()

	opts.BeforeFirstScan = gate.hold

	p := startPeerWith(t, name, true, daemontest.WithSync(opts))

	t.Cleanup(gate.open)

	select {
	case <-gate.started:
	case <-time.After(20 * time.Second):
		t.Fatalf("%s's first scan did not start", name)
	}

	return p
}

// projectStatus reads a peer's status of the test's folder and project.
func projectStatus(t *testing.T, p *peer) (*localv1.FolderStatus, *localv1.ProjectStatus) {
	t.Helper()

	res, err := p.Client.Status.GetStatus(t.Context(), &localv1.GetStatusRequest{})
	must(t, err)

	for _, f := range res.GetFolders() {
		if f.GetFolderId() != folderID {
			continue
		}

		for _, pr := range f.GetProjects() {
			if pr.GetName() == project {
				return f, pr
			}
		}

		t.Fatalf("%s: no project %s in %v", p.name, project, f)
	}

	t.Fatalf("%s: no folder %s", p.name, folderID)

	return nil, nil
}

// projectPeerOf is how a peer reports another with the test's project.
func projectPeerOf(t *testing.T, p *peer, id string) *localv1.ProjectPeer {
	t.Helper()

	_, pr := projectStatus(t, p)

	for _, pp := range pr.GetPeers() {
		if pp.GetId() == id {
			return pp
		}
	}

	t.Fatalf("%s: no peer %s in %v", p.name, id, pr.GetPeers())

	return nil
}

func summary(t *testing.T, p *peer) *localv1.GetSyncSummaryResponse {
	t.Helper()

	res, err := p.Client.Status.GetSyncSummary(t.Context(), &localv1.GetSyncSummaryRequest{})
	must(t, err)

	return res
}

// TestFirstScanIsNotInSync: while a peer's first scan of a parent folder
// runs, nothing reports it as in sync with the folder's projects: not the
// status, not the sync summary, not the in-sync check, on the peer that
// scans (the local side) nor on the other (the peer side). The in-sync
// check's wait keeps going through the end of the scan and the reopened
// streams that follow, until the peer has the files.
func TestFirstScanIsNotInSync(t *testing.T) {
	testFirstScanIsNotInSync(t, 0)
}

// TestFirstScanReconnectsAtOnce: the streams that the end of a first scan
// closes are opened again at once, not at the next dial interval, which
// here is longer than the in-sync check waits.
func TestFirstScanReconnectsAtOnce(t *testing.T) {
	testFirstScanIsNotInSync(t, 10*time.Minute)
}

func testFirstScanIsNotInSync(t *testing.T, dialInterval time.Duration) {
	t.Helper()

	gate := newScanGate()
	opts := filesync.Options{DialInterval: dialInterval}

	a := startPeerWith(t, "a", false, daemontest.WithSync(opts))
	b := startHeldPeer(t, "b", gate, opts)

	daemontest.Pair(t, a.Instance, b.Instance)

	// Pairing does not wake the sync engines.
	a.Daemon.Sync().Wake()
	b.Daemon.Sync().Wake()

	connected(t, a, b)

	a.write("hello.txt", "hello from a")

	// The peer side: a learns from b's hello that b is scanning.
	st := call[mcpserver.SyncStatus](a, "sync_status", map[string]any{
		"path": a.path(""), "wait_seconds": 0.5,
	})
	if st.InSync || !st.TimedOut || st.FirstScan {
		t.Errorf("a's in-sync check during b's first scan = %+v", st)
	}

	if got := peerState(st, b.ID()); got != mcpserver.PeerFirstScan {
		t.Errorf("a's in-sync check: b is %s, want %s", got, mcpserver.PeerFirstScan)
	}

	pp := projectPeerOf(t, a, b.ID())
	if pp.GetState() != localv1.ProjectPeerState_PROJECT_PEER_STATE_FIRST_SCAN ||
		pp.GetInSync() || !pp.GetShares() || !pp.GetConnected() {
		t.Errorf("a's status of b during b's first scan = %v", pp)
	}

	if f, _ := projectStatus(t, a); f.GetFirstScan() {
		t.Error("a reports its own first scan of the folder as running")
	}

	sum := summary(t, a)
	if sum.GetState() != localv1.SyncState_SYNC_STATE_SYNCING ||
		sum.GetSyncingProjects() != 1 || sum.GetFirstScanFolders() != 0 {
		t.Errorf("a's summary during b's first scan = %v", sum)
	}

	// The local side: b knows its own scan is running. The in-sync check
	// scans the project, which puts it in b's index.
	st = call[mcpserver.SyncStatus](b, "sync_status", map[string]any{"path": b.path("")})
	if st.InSync || !st.FirstScan {
		t.Errorf("b's in-sync check during its first scan = %+v", st)
	}

	if got := peerState(st, a.ID()); got != mcpserver.PeerFirstScan {
		t.Errorf("b's in-sync check: a is %s, want %s", got, mcpserver.PeerFirstScan)
	}

	pp = projectPeerOf(t, b, a.ID())
	if pp.GetState() != localv1.ProjectPeerState_PROJECT_PEER_STATE_FIRST_SCAN || pp.GetInSync() {
		t.Errorf("b's status of a during b's first scan = %v", pp)
	}

	if f, _ := projectStatus(t, b); !f.GetFirstScan() {
		t.Error("b does not report its first scan of the folder")
	}

	sum = summary(t, b)
	if sum.GetState() != localv1.SyncState_SYNC_STATE_SYNCING || sum.GetFirstScanFolders() != 1 {
		t.Errorf("b's summary during its first scan = %v", sum)
	}

	if _, ok := b.read("hello.txt"); ok {
		t.Fatal("a's file reached b before b's first scan was done")
	}

	// The scan ends while a waits. b reopens its streams, so b is gone
	// for a moment; the wait must not take that for the end.
	time.AfterFunc(300*time.Millisecond, gate.open)

	st = call[mcpserver.SyncStatus](a, "sync_status", map[string]any{
		"path": a.path(""), "wait_seconds": 20,
	})
	if !st.InSync || st.TimedOut || peerState(st, b.ID()) != mcpserver.PeerInSync {
		t.Fatalf("a's in-sync check after b's first scan = %+v", st)
	}

	if got, _ := b.read("hello.txt"); got != "hello from a" {
		t.Errorf("a reports b in sync, but b has %q", got)
	}

	st = call[mcpserver.SyncStatus](b, "sync_status", map[string]any{
		"path": b.path(""), "wait_seconds": 20,
	})
	if !st.InSync || st.TimedOut || st.FirstScan || peerState(st, a.ID()) != mcpserver.PeerInSync {
		t.Errorf("b's in-sync check after its first scan = %+v", st)
	}

	if pp := projectPeerOf(t, a, b.ID()); pp.GetState() != localv1.ProjectPeerState_PROJECT_PEER_STATE_IN_SYNC ||
		!pp.GetInSync() {
		t.Errorf("a's status of b after b's first scan = %v", pp)
	}

	if f, _ := projectStatus(t, b); f.GetFirstScan() {
		t.Error("b still reports its first scan")
	}

	for _, p := range []*peer{a, b} {
		eventually(t, p.name+"'s summary to say synced", func() bool {
			sum := summary(t, p)

			return sum.GetState() == localv1.SyncState_SYNC_STATE_SYNCED &&
				sum.GetFirstScanFolders() == 0
		})
	}
}
