package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// shimEndpoint is the URL the shim asks for. The host is a name only: the
// transport dials the socket whatever the URL says.
const shimEndpoint = "http://localhost" + Path

// ClientTransport reaches the MCP endpoint served on socket.
func ClientTransport(socket string) *mcp.StreamableClientTransport {
	return &mcp.StreamableClientTransport{
		Endpoint: shimEndpoint,
		HTTPClient: &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer

				return d.DialContext(ctx, "unix", socket)
			},
		}},
		// The server is stateless, so there is no event stream to keep.
		DisableStandaloneSSE: true,
	}
}

// Shim carries an MCP session between an agent's standard input and output
// and the endpoint on socket, message for message: the tools, and every
// decision about them, are the daemon's. It returns when either side ends.
func Shim(ctx context.Context, socket string, in io.ReadCloser, out io.WriteCloser) error {
	down, err := (&mcp.IOTransport{Reader: in, Writer: out}).Connect(ctx)
	if err != nil {
		return fmt.Errorf("open standard input and output: %w", err)
	}

	defer func() { _ = down.Close() }()

	up, err := ClientTransport(socket).Connect(ctx)
	if err != nil {
		return fmt.Errorf("reach ladulas-sync's MCP socket %s: %w", socket, err)
	}

	defer func() { _ = up.Close() }()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	errc := make(chan error, 2)

	pipe := func(from, to mcp.Connection) {
		for {
			msg, err := from.Read(ctx)
			if err != nil {
				errc <- err

				return
			}

			err = to.Write(ctx, msg)
			if err != nil {
				errc <- err

				return
			}
		}
	}

	go pipe(down, up)
	go pipe(up, down)

	err = <-errc

	cancel()

	if errors.Is(err, io.EOF) || errors.Is(err, context.Canceled) {
		return nil
	}

	return err
}
