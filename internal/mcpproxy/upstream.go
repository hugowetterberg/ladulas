package mcpproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	"connectrpc.com/connect"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// SessionOpener opens the bidirectional MCPSession stream: the broker's, the
// control socket's RemoteMCPSession or the peer channel's — the three have
// the same shape.
type SessionOpener func(ctx context.Context) *connect.BidiStreamForClient[
	ladulasv1.MCPSessionRequest, ladulasv1.MCPSessionResponse]

// StreamUpstream is an [Upstream] that opens a fresh MCPSession stream for
// every home, which is what re-homing needs.
type StreamUpstream struct {
	open SessionOpener
}

// NewStreamUpstream returns the upstream that opens its sessions with open.
func NewStreamUpstream(open SessionOpener) *StreamUpstream {
	return &StreamUpstream{open: open}
}

// Open implements [Upstream]. It waits for the far side's opened or refused
// before returning, so that a refusal is an error here rather than a stream
// that ends.
func (u *StreamUpstream) Open(
	ctx context.Context, session string, s Stream,
) (io.ReadWriteCloser, error) {
	ctx, cancel := context.WithCancel(ctx)

	stream := u.open(ctx)

	err := stream.Send(&ladulasv1.MCPSessionRequest{Frame: &ladulasv1.MCPSessionRequest_Open{
		Open: &ladulasv1.MCPSessionOpen{
			Server:           s.Server,
			Session:          session,
			InitializeParams: s.InitializeParams,
			Initialized:      s.Initialized,
		},
	}})
	if err != nil && !errors.Is(err, io.EOF) {
		cancel()

		return nil, fmt.Errorf("open the %s session: %w", s.Server, err)
	}

	first, err := stream.Receive()
	if err != nil {
		cancel()

		return nil, fmt.Errorf("open the %s session: %w", s.Server, err)
	}

	if refused := first.GetRefused(); refused != nil {
		cancel()

		return nil, &RefusedError{
			By: refused.GetBy(), Reason: refused.GetReason(), Sealed: refused.GetSealed(),
		}
	}

	if first.GetOpened() == nil {
		cancel()

		return nil, fmt.Errorf("open the %s session: the far side answered with data before opening it",
			s.Server)
	}

	return NewFrameConn(
		func(data []byte) error {
			return stream.Send(&ladulasv1.MCPSessionRequest{
				Frame: &ladulasv1.MCPSessionRequest_Data{Data: data},
			})
		},
		func() ([]byte, error) {
			for {
				msg, err := stream.Receive()
				if err != nil {
					return nil, err //nolint:wrapcheck // io.EOF is compared by identity.
				}

				if data := msg.GetData(); data != nil {
					return data, nil
				}
			}
		},
		func() error {
			cancel()

			return errors.Join(stream.CloseRequest(), stream.CloseResponse())
		},
	), nil
}

// FrameConn is a stream of byte frames as an io.ReadWriteCloser: every Write
// is one frame out, and Read hands out the frames that came in, in order,
// split however the reader asks. A frame stream carries newline-delimited
// JSON-RPC, so where one frame ends says nothing.
type FrameConn struct {
	send  func([]byte) error
	recv  func() ([]byte, error)
	close func() error

	readMu sync.Mutex
	buf    []byte

	writeMu sync.Mutex

	closeOnce sync.Once
	closeErr  error
}

// NewFrameConn builds a FrameConn from the stream's three operations.
func NewFrameConn(send func([]byte) error, recv func() ([]byte, error), closeFn func() error) *FrameConn {
	return &FrameConn{send: send, recv: recv, close: closeFn}
}

// Read implements io.Reader.
func (c *FrameConn) Read(p []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()

	for len(c.buf) == 0 {
		data, err := c.recv()
		if err != nil {
			return 0, err
		}

		c.buf = data
	}

	n := copy(p, c.buf)
	c.buf = c.buf[n:]

	return n, nil
}

// Write implements io.Writer.
func (c *FrameConn) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	if err := c.send(append([]byte(nil), p...)); err != nil {
		return 0, err
	}

	return len(p), nil
}

// Close implements io.Closer. It is safe to call more than once.
func (c *FrameConn) Close() error {
	c.closeOnce.Do(func() {
		c.closeErr = c.close()
	})

	return c.closeErr
}

var _ Upstream = (*StreamUpstream)(nil)
