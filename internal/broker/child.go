package broker

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"

	"connectrpc.com/connect"

	"github.com/hugowetterberg/ladulas/internal/child"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	syncapp "github.com/hugowetterberg/ladulas/internal/sync/app"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
)

// ChildOptions are what the broker needs that its link to ladulasd does not
// provide.
type ChildOptions struct {
	// ConfigDir is Ladulås's configuration directory; the published
	// commands and servers are in its broker/.
	ConfigDir string
	// Socket is where the broker listens for its clients: `ladulas exec`,
	// `ladulas commands list` and the `ladulas mcp serve` shims. Empty is
	// the default beside the control socket.
	Socket string
	// SyncSocket is the sync process's local API, which places a
	// requester's project on this machine (decision BK). Empty is the
	// default beside the control socket.
	SyncSocket string
	// Name is what a decision names this machine when ladulasd cannot say.
	Name string
}

// RunChild runs the broker as ladulasd's child (decision BO) until ladulasd
// stops it. Every decision, and every run this machine does not publish, is
// asked of ladulasd over the link; ladulasd hands it an agent machine's runs
// over the same link, and the broker's own clients reach it on its socket.
func RunChild(ctx context.Context, link *child.Link, log *slog.Logger, opts ChildOptions) error {
	ctx, stop := link.Context(ctx)
	defer stop()

	// One HTTP/2 client for every call to ladulasd, the bidirectional
	// RemoteMCPSession included.
	parent := ladulasv1connect.NewControlServiceClient(
		&http.Client{Transport: link.Transport()}, "http://ladulasd.local")

	service := NewService(filepath.Join(opts.ConfigDir, "broker"), parent, opts.Name)
	service.Log = log
	service.RemoteMCP = parent.RemoteMCPSession

	// A requester's working directory is its project, placed on this
	// machine by the sync process (decision BK).
	syncSocket := opts.SyncSocket
	if syncSocket == "" {
		syncSocket = localapi.DefaultSyncSocketPath()
	}

	service.Projects = syncapp.Locator{Backend: syncapp.NewBackend(syncSocket)}

	// The channel and the socket serve the same service, but only the
	// channel's callers are ladulasd relaying for a paired agent machine:
	// on the socket, an agent machine named on a request is the caller's
	// word, and its proof is cleared on the way in.
	mux := http.NewServeMux()
	mux.Handle(ladulasv1connect.NewBrokerServiceHandler(service,
		connect.WithReadMaxBytes(2*MaxStdin)))

	socketMux := http.NewServeMux()
	socketMux.Handle(ladulasv1connect.NewBrokerServiceHandler(service,
		connect.WithReadMaxBytes(2*MaxStdin), connect.WithInterceptors(Unproven{})))

	socket := opts.Socket
	if socket == "" {
		socket = localapi.DefaultBrokerSocketPath()
	}

	errc := make(chan error, 2)

	go func() {
		errc <- link.Serve(ctx, mux)
	}()

	go func() {
		err := localapi.ServeUnix(ctx, socket, socketMux, log)
		if err != nil {
			err = fmt.Errorf("serve the broker's socket: %w", err)
		}

		errc <- err
	}()

	link.Report(ladulasv1.ChildState_CHILD_READY, "")

	select {
	case <-ctx.Done():
		return nil
	case err := <-errc:
		if ctx.Err() != nil {
			return nil
		}

		if err == nil {
			return fmt.Errorf("the broker stopped serving")
		}

		return err
	}
}
