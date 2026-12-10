package service_test

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"connectrpc.com/connect"

	"github.com/hugowetterberg/ladulas/internal/localapi"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
)

// fakeRoute serves ladulasd's sync route for a daemon run through the
// command line: an unsealed store with no peers. It returns the route socket
// and a peer socket for the daemon to listen on.
func fakeRoute(t *testing.T) (route, peerSocket string) {
	t.Helper()

	dir, err := os.MkdirTemp("", "sync-route-") //nolint:usetesting // A unix socket path must fit in 107 bytes.
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	route = filepath.Join(dir, "route.sock")

	mux := http.NewServeMux()
	mux.Handle(ladulasv1connect.NewSyncRouteServiceHandler(routeService{}))

	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan struct{})

	go func() {
		defer close(done)

		_ = localapi.ServeUnix(ctx, route, mux, slog.New(slog.DiscardHandler))
	}()

	t.Cleanup(func() {
		cancel()
		<-done
	})

	return route, filepath.Join(dir, "peer.sock")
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
