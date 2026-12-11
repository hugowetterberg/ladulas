package service_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"connectrpc.com/connect"

	"github.com/hugowetterberg/ladulas/internal/child"
	synccli "github.com/hugowetterberg/ladulas/internal/sync/cli"
	"github.com/hugowetterberg/ladulas/internal/sync/config"
	"github.com/hugowetterberg/ladulas/internal/sync/daemon"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/db"
	"github.com/hugowetterberg/ladulas/internal/sync/service"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
)

// routeHandler is ladulasd's sync route for a sync process run as a child:
// an unsealed store with no peers.
func routeHandler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle(ladulasv1connect.NewSyncRouteServiceHandler(routeService{}))

	return mux
}

type routeService struct{}

func (routeService) WatchSyncPeers(
	ctx context.Context, _ *connect.Request[ladulasv1.WatchSyncPeersRequest],
	stream *connect.ServerStream[ladulasv1.WatchSyncPeersResponse],
) error {
	err := stream.Send(&ladulasv1.WatchSyncPeersResponse{
		Self: &ladulasv1.SyncMachine{Fingerprint: "SHA256:cli-test", Name: "cli-test"},
	})
	if err != nil {
		return err //nolint:wrapcheck // a test stream
	}

	<-ctx.Done()

	return nil
}

func (routeService) DecideGitHold(
	context.Context, *connect.Request[ladulasv1.DecideGitHoldRequest],
) (*connect.Response[ladulasv1.DecideGitHoldResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}

func (routeService) DecideRuleProtect(
	context.Context, *connect.Request[ladulasv1.DecideRuleProtectRequest],
) (*connect.Response[ladulasv1.DecideRuleProtectResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, nil)
}

// startChild runs the sync process as a child of a supervisor in this
// process, the way ladulasd does over a pipe.
func startChild(t *testing.T, cfg config.Config, migrations fstest.MapFS) *child.Supervisor {
	t.Helper()

	opts := daemon.Options{Config: cfg}
	if migrations != nil {
		opts.Migrations = migrations
	}

	sup, err := child.New(child.Options{
		Version: "test",
		Launch: child.InProcess("test", func(child.Spec) child.RunFunc {
			return func(ctx context.Context, link *child.Link, log *slog.Logger) error {
				return service.RunChild(ctx, link, log, opts)
			}
		}),
		Environ: []string{},
		Logger:  slog.New(slog.DiscardHandler),
		UnitActive: func(context.Context, string) bool {
			return false
		},
	}, child.Spec{Name: child.Sync, Identifier: "ladulas-sync", Handler: routeHandler()})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)

		sup.Run(ctx)
	}()

	t.Cleanup(func() {
		cancel()
		<-done
	})

	return sup
}

func waitFor(t *testing.T, sup *child.Supervisor, want ladulasv1.ChildState) *ladulasv1.ChildStatus {
	t.Helper()

	deadline := time.Now().Add(15 * time.Second)

	for {
		st := sup.Status()[0]
		if st.GetState() == want {
			return st
		}

		if time.Now().After(deadline) {
			t.Fatalf("sync is %s (%s; last ended %q), want %s",
				st.GetState(), st.GetReason(), st.GetLastExit(), want)
		}

		time.Sleep(20 * time.Millisecond)
	}
}

func migrate(t *testing.T, cfg config.Config) {
	t.Helper()

	cmd := service.Command()
	cmd.Writer = io.Discard

	err := cmd.Run(t.Context(), []string{
		"sync", "migrate", "--no-import",
		"--state-dir", cfg.StateDir,
		"--sync-config-dir", cfg.ConfigDir,
		"--sync-socket", cfg.SocketPath,
		"--psync-state-dir", cfg.PsyncStateDir,
	})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
}

// TestTheChildServesItsClients: the sync process as ladulasd's child opens
// its database once migrated and serves `ladulas sync` on its socket.
func TestTheChildServesItsClients(t *testing.T) {
	cfg := daemontest.NewConfig(t)

	migrate(t, cfg)

	sup := startChild(t, cfg, nil)

	waitFor(t, sup, ladulasv1.ChildState_CHILD_READY)

	var out bytes.Buffer

	code := synccli.Main(t.Context(),
		[]string{"ladulas", "sync", "--sync-socket", cfg.SocketPath, "info"}, &out, &out)
	if code != 0 {
		t.Fatalf("ladulas sync info: exit %d\n%s", code, out.String())
	}

	if !strings.Contains(out.String(), "state dir:      "+cfg.StateDir) {
		t.Errorf("unexpected info output:\n%s", out.String())
	}
}

// TestAnUnmigratedDatabaseBlocks: the daemon does not migrate its own
// schema, so a database that needs it is a blocked child that says what to
// run, and is started again once somebody has.
func TestAnUnmigratedDatabaseBlocks(t *testing.T) {
	cfg := daemontest.NewConfig(t)

	sup := startChild(t, cfg, nil)

	st := waitFor(t, sup, ladulasv1.ChildState_CHILD_BLOCKED)
	if !strings.Contains(st.GetReason(), "ladulasd sync migrate") {
		t.Errorf("blocked because %q", st.GetReason())
	}

	migrate(t, cfg)

	if _, err := sup.Control(child.Sync, ladulasv1.ChildAction_CHILD_ACTION_START); err != nil {
		t.Fatal(err)
	}

	waitFor(t, sup, ladulasv1.ChildState_CHILD_READY)
}

// TestANewerSchemaBlocks: a database a newer build wrote is refused, and
// the refusal is a blocked child rather than a restart loop.
func TestANewerSchemaBlocks(t *testing.T) {
	current, err := db.LoadMigrations(db.Migrations())
	if err != nil {
		t.Fatal(err)
	}

	newer := fstest.MapFS{
		"29990101000000_new.sql": {Data: []byte(`CREATE TABLE b(x INTEGER) STRICT;`)},
	}

	for _, m := range current {
		newer[m.ID+".sql"] = &fstest.MapFile{Data: []byte(m.SQL)}
	}

	inst := daemontest.Start(t, "newer", daemontest.WithMigrations(newer))

	if err := inst.Stop(); err != nil {
		t.Fatal(err)
	}

	sup := startChild(t, inst.Config, nil)

	st := waitFor(t, sup, ladulasv1.ChildState_CHILD_BLOCKED)
	if !strings.Contains(st.GetReason(), "newer Ladulås") {
		t.Errorf("blocked because %q", st.GetReason())
	}
}

// TestCommandShape: `ladulasd sync` has migrate and nothing that runs the
// daemon, which is the child's alone.
func TestCommandShape(t *testing.T) {
	var names []string

	for _, c := range service.Command().Commands {
		names = append(names, c.Name)
	}

	if strings.Join(names, ",") != "migrate" {
		t.Errorf("ladulasd sync has %v", names)
	}

	if service.ChildCommand().Name != child.Sync {
		t.Errorf("the child command is %q", service.ChildCommand().Name)
	}
}
