package localapi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"

	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
)

// HTTP/2 without TLS on the unix sockets (decision BG).
//
// Everything on the sockets was unary or server-streaming Connect, which
// HTTP/1.1 carries. A proxied MCP session is a bidirectional stream, which
// it cannot, so the sockets also speak unencrypted HTTP/2, and the clients
// that open such a session use it. The other clients stay on HTTP/1.1: the
// server accepts both on the same socket, and the uid check is per
// connection either way.

// socketProtocols is what the unix socket servers accept: HTTP/1.1, and
// HTTP/2 with prior knowledge.
func socketProtocols() *http.Protocols {
	var p http.Protocols

	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(true)

	return &p
}

// newStreamingHTTPClient is a client of the unix socket at path that speaks
// HTTP/2 with prior knowledge, for the bidirectional streams. missing is what
// a dial failure is reported as.
func newStreamingHTTPClient(path string, missing error) *http.Client {
	return &http.Client{Transport: NewSocketTransport(path, missing)}
}

// NewSocketTransport is a transport to the unix socket at path that speaks
// HTTP/2 with prior knowledge, whatever the request's URL names. missing is
// what a dial failure is reported as.
func NewSocketTransport(path string, missing error) *http.Transport {
	var protocols http.Protocols

	protocols.SetUnencryptedHTTP2(true)

	return &http.Transport{
		Protocols: &protocols,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer

			conn, err := dialer.DialContext(ctx, "unix", path)
			if err != nil {
				return nil, fmt.Errorf("%w: %w", missing, err)
			}

			return conn, nil
		},
	}
}

// ErrNoBroker is a broker socket nobody is listening on.
var ErrNoBroker = errors.New("localapi: no broker is listening (ladulasd starts it; `ladulas child` says how it is)")

// NewStreamingBrokerClient is a client of the broker at path, empty for the
// default, for its bidirectional streams: MCPSession.
func NewStreamingBrokerClient(path string) ladulasv1connect.BrokerServiceClient {
	if path == "" {
		path = DefaultBrokerSocketPath()
	}

	return ladulasv1connect.NewBrokerServiceClient(
		newStreamingHTTPClient(path, ErrNoBroker), "http://ladulas.local")
}

// NewStreamingControlClient is a client of the control socket at path, empty
// for the default, for its bidirectional streams: RemoteMCPSession.
func NewStreamingControlClient(path string) ladulasv1connect.ControlServiceClient {
	if path == "" {
		path = DefaultSocketPath()
	}

	return ladulasv1connect.NewControlServiceClient(
		newStreamingHTTPClient(path, ErrNoInstance), "http://ladulas.local")
}
