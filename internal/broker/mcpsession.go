package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/hugowetterberg/ladulas/internal/mcpproxy"
)

// replayInitializeID is the JSON-RPC id the broker uses for the initialize it
// sends on its own behalf when a re-homed session's handshake is replayed.
// It is a string so that it cannot collide with the client's own numeric
// ids, and it is distinctive so that a server's logs say where it came from.
const replayInitializeID = "ladulas-replay-initialize"

// The JSON-RPC methods of the handshake replay.
const (
	methodInitialize  = mcpproxy.MethodInitialize
	methodInitialized = mcpproxy.MethodInitialized
)

// pipe is the transport half of an MCP session: raw JSON-RPC in both
// directions and nothing else. A stdio child and a Streamable HTTP session
// each provide one.
type pipe interface {
	send(msg json.RawMessage) error
	recv() (json.RawMessage, error)
	close() error
}

// mcpSession is a [pipe] plus whatever the handshake replay had to read past
// while waiting for its own initialize response. It is the [Session] every
// executor in this package returns.
//
// Send and Recv may each be called from their own goroutine, which is what
// the two directions of a proxied session do. Send is also safe to call
// concurrently with itself, since the broker decides calls off its read
// loop and a decision that came back while another is still pending
// forwards its own call; Recv is not, and one goroutine owns it.
type mcpSession struct {
	pipe pipe

	// sendMu serialises the writes, so that two forwarded calls cannot
	// interleave on the pipe.
	sendMu sync.Mutex

	mu     sync.Mutex
	queued []json.RawMessage
	closed bool
}

// newMCPSession wraps a pipe and, when the caller recorded the client's
// initialize params, replays the handshake to the fresh server before the
// session carries anything else.
//
// Anything the server sends before it answers the replayed initialize is
// held and handed to the first [mcpSession.Recv] calls, so a server that
// starts by logging does not lose those messages.
func newMCPSession(ctx context.Context, p pipe, o openOptions) (*mcpSession, error) {
	s := &mcpSession{pipe: p}

	if len(o.initializeParams) == 0 {
		return s, nil
	}

	if err := s.replay(ctx, o); err != nil {
		_ = p.close()

		return nil, err
	}

	return s, nil
}

// replay sends the recorded initialize, waits for its response and sends
// notifications/initialized, so that a re-homed session's server is in the
// same state the one it replaces was in.
func (s *mcpSession) replay(ctx context.Context, o openOptions) error {
	req, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      replayInitializeID,
		"method":  methodInitialize,
		"params":  o.initializeParams,
	})
	if err != nil {
		return fmt.Errorf("marshal replayed initialize: %w", err)
	}

	if sendErr := s.pipe.send(req); sendErr != nil {
		return fmt.Errorf("replay initialize: %w", sendErr)
	}

	if waitErr := s.awaitReplay(ctx); waitErr != nil {
		return waitErr
	}

	if !o.initialized {
		return nil
	}

	note, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  methodInitialized,
	})
	if err != nil {
		return fmt.Errorf("marshal replayed initialized notification: %w", err)
	}

	if err := s.pipe.send(note); err != nil {
		return fmt.Errorf("replay initialized notification: %w", err)
	}

	return nil
}

// awaitReplay waits for the response to the replayed initialize, giving up
// when the context does.
//
// The read runs on its own goroutine because a server that never answers
// would otherwise block for ever: closing the pipe is what unblocks it, and
// the caller closes the pipe on every error from here.
func (s *mcpSession) awaitReplay(ctx context.Context) error {
	done := make(chan error, 1)

	go func() {
		done <- s.awaitReplayResponse()
	}()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return fmt.Errorf("await replayed initialize response: %w", ctx.Err())
	}
}

// awaitReplayResponse reads until the response to the replayed initialize
// arrives, queueing everything else for the session's reader.
func (s *mcpSession) awaitReplayResponse() error {
	for {
		msg, err := s.pipe.recv()
		if err != nil {
			return fmt.Errorf("await replayed initialize response: %w", err)
		}

		if isReplayResponse(msg) {
			return nil
		}

		s.mu.Lock()
		s.queued = append(s.queued, msg)
		s.mu.Unlock()
	}
}

// isReplayResponse reports whether msg answers the broker's own replayed
// initialize.
func isReplayResponse(msg json.RawMessage) bool {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}

	if err := json.Unmarshal(msg, &m); err != nil {
		return false
	}

	if m.Method != "" {
		return false
	}

	var id string

	if err := json.Unmarshal(m.ID, &id); err != nil {
		return false
	}

	return id == replayInitializeID
}

// Send implements [Session].
func (s *mcpSession) Send(msg json.RawMessage) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()

	return s.pipe.send(msg)
}

// Recv implements [Session], handing out the messages the handshake replay
// read past before anything new.
func (s *mcpSession) Recv() (json.RawMessage, error) {
	s.mu.Lock()

	if len(s.queued) > 0 {
		msg := s.queued[0]
		s.queued = s.queued[1:]

		s.mu.Unlock()

		return msg, nil
	}

	s.mu.Unlock()

	return s.pipe.recv()
}

// Close implements [Session]. It is safe to call more than once.
func (s *mcpSession) Close() error {
	s.mu.Lock()

	if s.closed {
		s.mu.Unlock()

		return nil
	}

	s.closed = true
	s.mu.Unlock()

	return s.pipe.close()
}

// ErrSessionClosed is returned by a session's Send once it has been closed.
var ErrSessionClosed = errors.New("broker: the MCP session is closed")
