package integration_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/child"
	"github.com/hugowetterberg/ladulas/internal/sync/chat"
	"github.com/hugowetterberg/ladulas/internal/sync/config"
	"github.com/hugowetterberg/ladulas/internal/sync/daemon"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	"github.com/hugowetterberg/ladulas/internal/sync/gitsync"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/internal/sync/rulesync"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
	"github.com/hugowetterberg/ladulas/internal/sync/service"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/replica"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// syncBox is a sync process beside a peer instance, wired the way ladulasd
// wires it: a child of the instance, on a channel to it (decision BO). The
// child runs in this process, over pipes rather than its standard input and
// output, so that the test can reach the daemon it opened.
type syncBox struct {
	daemon *daemon.Daemon
	folder index.Folder
	root   string
	sup    *child.Supervisor
}

// startSync attaches a sync process to inst and waits for it to open.
func startSync(t *testing.T, inst *peerInstance) *syncBox {
	t.Helper()

	box := &syncBox{}
	opened := make(chan *daemon.Daemon, 1)

	runtime := filepath.Dir(inst.control)
	base := t.TempDir()

	cfg, err := config.Config{
		StateDir:   filepath.Join(base, "state"),
		ConfigDir:  filepath.Join(base, "config"),
		SocketPath: filepath.Join(runtime, "sync.sock"),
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

	opts := daemon.Options{
		Config: cfg,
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
		Opened: func(d *daemon.Daemon) {
			select {
			case opened <- d:
			default:
			}
		},
	}

	box.sup = attachChildren(t, inst, map[string]child.RunFunc{
		child.Sync: func(ctx context.Context, link *child.Link, log *slog.Logger) error {
			return service.RunChild(ctx, link, log, opts)
		},
	})

	select {
	case box.daemon = <-opened:
	case <-time.After(15 * time.Second):
		t.Fatalf("%s: sync never opened: %+v", inst.name, box.sup.Status())
	}

	box.root = filepath.Join(base, "tree")

	if err := os.MkdirAll(box.root, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := scanner.PrepareFolder(box.root); err != nil {
		t.Fatal(err)
	}

	box.folder, err = box.daemon.Index().AddFolder(t.Context(), "shared", box.root)
	if err != nil {
		t.Fatal(err)
	}

	return box
}

// attachChildren gives inst a supervisor whose children run in this
// process: the ones named in runs, each served with what the instance
// serves that child's calls with.
func attachChildren(t *testing.T, inst *peerInstance, runs map[string]child.RunFunc) *child.Supervisor {
	t.Helper()

	var specs []child.Spec

	for _, spec := range inst.app.ChildSpecs() {
		if runs[spec.Name] != nil {
			spec.Unit = ""
			specs = append(specs, spec)
		}
	}

	sup, err := child.New(child.Options{
		Version: "test",
		Launch: child.InProcess("test", func(spec child.Spec) child.RunFunc {
			return runs[spec.Name]
		}),
		Environ: []string{},
		Logger:  slog.New(slog.DiscardHandler),
	}, specs...)
	if err != nil {
		t.Fatal(err)
	}

	inst.app.SetChildren(sup)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)

		sup.Run(ctx)
	}()

	t.Cleanup(func() {
		cancel()

		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Errorf("%s: the children did not stop", inst.name)
		}
	})

	return sup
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
// reaches its sync process, and a sync process started while it is sealed
// waits for the unlock.
func TestSealingStopsSync(t *testing.T) {
	desk := startPeerInstance(t, "desk")

	if err := desk.app.Seal("test"); err != nil {
		t.Fatal(err)
	}

	sup := attachChildren(t, desk, map[string]child.RunFunc{
		child.Sync: func(ctx context.Context, link *child.Link, log *slog.Logger) error {
			return service.RunChild(ctx, link, log, daemon.Options{Config: config.Config{
				StateDir: t.TempDir(), ConfigDir: t.TempDir(),
			}})
		},
	})

	waitFor(t, "sync to wait for the unlock", func() bool {
		st := sup.Status()[0]

		return st.GetState() == ladulasv1.ChildState_CHILD_WAITING &&
			strings.Contains(st.GetReason(), "unlocked")
	})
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
