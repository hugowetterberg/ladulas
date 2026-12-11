package localapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
)

// The broker's socket (decision BD). It is a door of its own beside the
// control socket, with the same access control: a 0700 directory, a 0600
// socket and the peer uid check.

// BrokerSocketEnv overrides where the broker listens.
const BrokerSocketEnv = "LADULAS_BROKER_SOCK"

// DefaultBrokerSocketPath is where the broker listens: beside the control
// socket.
func DefaultBrokerSocketPath() string {
	if path := os.Getenv(BrokerSocketEnv); path != "" {
		return path
	}

	return filepath.Join(filepath.Dir(DefaultSocketPath()), "broker.sock")
}

// ServeUnix serves handler on a unix socket at path, for this user only,
// until ctx is done.
func ServeUnix(ctx context.Context, path string, handler http.Handler, log *slog.Logger) error {
	listener, err := listen(path)
	if err != nil {
		return err
	}

	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		Protocols:         socketProtocols(),
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return withPeer(ctx, c)
		},
	}

	stop := context.AfterFunc(ctx, func() {
		_ = server.Close()
		_ = os.Remove(path)
	})
	defer stop()

	log.Info("listening", "socket", path)

	err = server.Serve(&guardListener{
		Listener: listener,
		allowUID: uint32(os.Getuid()), //nolint:gosec // a uid fits.
		log:      log,
	})
	if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
		return fmt.Errorf("serve %s: %w", path, err)
	}

	return nil
}

// NewBrokerClient is a client of the broker at path; empty is the default.
func NewBrokerClient(path string) ladulasv1connect.BrokerServiceClient {
	if path == "" {
		path = DefaultBrokerSocketPath()
	}

	httpClient := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var dialer net.Dialer

				conn, err := dialer.DialContext(ctx, "unix", path)
				if err != nil {
					return nil, fmt.Errorf("no broker is listening (ladulasd starts it; `ladulas child` says how it is): %w", err)
				}

				return conn, nil
			},
		},
	}

	return ladulasv1connect.NewBrokerServiceClient(httpClient, "http://ladulas.local")
}
