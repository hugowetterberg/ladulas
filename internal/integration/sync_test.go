package integration_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/chat"
	"github.com/hugowetterberg/ladulas/internal/sync/config"
	"github.com/hugowetterberg/ladulas/internal/sync/daemon"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	"github.com/hugowetterberg/ladulas/internal/sync/gitsync"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/internal/sync/rulesync"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
	"github.com/hugowetterberg/ladulas/pkg/replica"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// syncBox is a ladulas-sync daemon beside a peer instance, wired the way the
// unit wires it: the route and the peer socket beside the control socket.
type syncBox struct {
	daemon *daemon.Daemon
	folder index.Folder
	root   string
}

func startSync(t *testing.T, inst *peerInstance) *syncBox {
	t.Helper()

	runtime := filepath.Dir(inst.control)
	route := peering.NewLadulasdRoute(filepath.Join(runtime, "sync-route.sock"))

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	view, err := peering.FirstView(ctx, route, nil)
	if err != nil {
		t.Fatalf("%s: the sync route: %v", inst.name, err)
	}

	if view.Self.ID != inst.fingerprint() {
		t.Fatalf("%s: sync opens as %s, want the instance's %s", inst.name, view.Self.ID, inst.fingerprint())
	}

	base := t.TempDir()
	cfg, err := config.Config{
		StateDir:   filepath.Join(base, "state"),
		ConfigDir:  filepath.Join(base, "config"),
		SocketPath: filepath.Join(runtime, "sync.sock"),
		PeerSocket: filepath.Join(runtime, "sync-peer.sock"),
		MCPSocket:  filepath.Join(runtime, "sync-mcp.sock"),
		// Never the machine's own psync, which may well be running.
		PsyncStateDir: filepath.Join(base, "psync"),
	}.Resolve()
	if err != nil {
		t.Fatal(err)
	}

	if _, err := daemon.Migrate(t.Context(), daemon.Options{Config: cfg}); err != nil {
		t.Fatalf("%s: migrate sync: %v", inst.name, err)
	}

	d, err := daemon.Open(t.Context(), daemon.Options{
		Config: cfg,
		Logger: slog.New(slog.DiscardHandler),
		Route:  route,
		Self:   view.Self,
		// The intervals daemontest uses: production's dial every fifteen
		// seconds, which a loaded test run cannot wait out.
		Peering:  peering.Options{ConnectInterval: 200 * time.Millisecond},
		Sync:     filesync.Options{DialInterval: 200 * time.Millisecond, PollInterval: 100 * time.Millisecond},
		RuleSync: rulesync.Options{DialInterval: 200 * time.Millisecond},
		Git: gitsync.Options{
			DialInterval: 200 * time.Millisecond, PollInterval: 100 * time.Millisecond,
			RetryInterval: 200 * time.Millisecond,
		},
		ScannerOptions: []scanner.Option{
			scanner.WithByteRate(0), scanner.WithFileRate(0), scanner.WithIdleIO(false),
		},
	})
	if err != nil {
		t.Fatalf("%s: open sync: %v", inst.name, err)
	}

	serveCtx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)

	go func() {
		done <- d.Serve(serveCtx)
	}()

	t.Cleanup(func() {
		stop()

		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("%s: sync: %v", inst.name, err)
		}

		_ = d.Close()
	})

	root := filepath.Join(base, "tree")

	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := scanner.PrepareFolder(root); err != nil {
		t.Fatal(err)
	}

	folder, err := d.Index().AddFolder(t.Context(), "shared", root)
	if err != nil {
		t.Fatal(err)
	}

	return &syncBox{daemon: d, folder: folder, root: root}
}

// TestSyncRidesThePeerChannel: decision BI. Two paired machines sync a file
// through their ladulasd's, which terminate the peer TLS and route sync's
// services to the sync process; neither sync process has a key or a listener
// of its own on the network.
func TestSyncRidesThePeerChannel(t *testing.T) {
	desk := startPeerInstance(t, "desk")
	laptop := startPeerInstance(t, "laptop")
	pairInTier(t, desk, laptop, trust.TierTrusted)

	a := startSync(t, desk)
	b := startSync(t, laptop)

	if err := os.MkdirAll(filepath.Join(a.root, "proj"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(a.root, "proj", "notes.md"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := a.daemon.Scanner().ScanFolder(t.Context(), a.folder); err != nil {
		t.Fatal(err)
	}

	a.daemon.Sync().Notify()

	waitFor(t, "the file on the laptop", func() bool {
		a.daemon.Peers().Wake()
		b.daemon.Peers().Wake()

		got, err := os.ReadFile(filepath.Join(b.root, "proj", "notes.md"))

		return err == nil && string(got) == "hello"
	})

	p, err := b.daemon.Peers().Store().Get(t.Context(), desk.fingerprint())
	if err != nil {
		t.Fatal(err)
	}

	if !p.Trusted || !p.Admin || p.Name != "desk" {
		t.Errorf("the laptop sees the desk as %+v, want a trusted machine that administers it", p)
	}

	// The project's room rides the same route (decision BK): a message the
	// desk posts reaches the laptop, written by the desk as ladulasd
	// identified it.
	room := chat.Room{FolderID: a.folder.FolderID, Project: "proj"}

	waitFor(t, "the laptop to take part in the desk's project", func() bool {
		members, _, err := a.daemon.Sync().Members(t.Context(), room.FolderID, room.Project)

		return err == nil && len(members) == 1
	})

	if _, _, err := a.daemon.Chat().Post(t.Context(), room, "@laptop notes are in"); err != nil {
		t.Fatal(err)
	}

	waitFor(t, "the message on the laptop", func() bool {
		msgs, err := b.daemon.Chat().Read(t.Context(), room, chat.ReadOptions{OthersOnly: true})

		return err == nil && len(msgs) == 1 && msgs[0].Author == desk.fingerprint() &&
			msgs[0].Body == "@laptop notes are in"
	})
}

// TestSealingStopsSync: a sealed instance has no peer channel, so nothing
// reaches its sync process and the route says sealed.
func TestSealingStopsSync(t *testing.T) {
	desk := startPeerInstance(t, "desk")
	route := peering.NewLadulasdRoute(filepath.Join(filepath.Dir(desk.control), "sync-route.sock"))

	if err := desk.app.Seal("test"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var sealed bool

	_ = route.Watch(ctx, func(v peering.View) {
		sealed = v.Sealed && v.Self.ID == "" && len(v.Peers) == 0

		cancel()
	})

	if !sealed {
		t.Error("a sealed instance's route does not say sealed")
	}
}

// TestAPhoneReadsAReplica: decision BL. A machine that runs no sync process —
// a phone — keeps a read-only replica of a trusted machine's markdown by
// calling its sync procedures through its own node, which the trusted
// machine's ladulasd admits and routes like any sync call.
func TestAPhoneReadsAReplica(t *testing.T) {
	desk := startPeerInstance(t, "desk")
	phone := startPeerInstance(t, "phone")
	pairInTier(t, desk, phone, trust.TierTrusted)

	a := startSync(t, desk)

	if err := os.MkdirAll(filepath.Join(a.root, "proj"), 0o755); err != nil {
		t.Fatal(err)
	}

	for name, content := range map[string]string{"notes.md": "hello", "main.go": "package main"} {
		if err := os.WriteFile(filepath.Join(a.root, "proj", name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := a.daemon.Scanner().ScanFolder(t.Context(), a.folder); err != nil {
		t.Fatal(err)
	}

	a.daemon.Sync().Notify()

	r, err := replica.Open(t.Context(), replica.Options{Dir: t.TempDir(), FetchTimeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = r.Close() })

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	t.Cleanup(func() {
		cancel()
		<-done
	})

	node := phone.app.Peer()
	call := func(
		ctx context.Context, bulk bool,
		fn func(ctx context.Context, client *http.Client, baseURL string) error,
	) error {
		return node.CallSync(ctx, desk.fingerprint(), bulk, fn)
	}

	go func() {
		defer close(done)

		for ctx.Err() == nil {
			if err := r.Sync(ctx, call); err != nil {
				time.Sleep(100 * time.Millisecond)
			}
		}
	}()

	waitFor(t, "the markdown on the phone", func() bool {
		got, err := r.Read(t.Context(), a.folder.FolderID, "proj", "notes.md")

		return err == nil && string(got) == "hello"
	})

	if _, err := r.Read(t.Context(), a.folder.FolderID, "proj", "main.go"); !errors.Is(err, replica.ErrNotHeld) {
		t.Errorf("main.go on the phone: %v, want it not held", err)
	}
}
