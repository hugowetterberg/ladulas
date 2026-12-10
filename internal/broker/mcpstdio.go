package broker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"

	"github.com/hugowetterberg/ladulas/internal/mcpproxy"
)

// openStdio spawns a stdio server's command for one session and returns the
// session that speaks to its stdin and stdout, with the handshake replayed
// when the session is a re-homing.
//
// The command line and the environment never leave this machine; only the
// server's name and its read-only flag are published.
func openStdio(
	ctx context.Context, server, session string, entry MCPServer, o openOptions, logf Logf,
) (*mcpSession, error) {
	if entry.Command == "" {
		return nil, fmt.Errorf("published MCP server %q has no command", server)
	}

	p, err := startChild(ctx, entry, childLabel(server, session), logf)
	if err != nil {
		return nil, fmt.Errorf("start MCP server %q: %w", server, err)
	}

	startCtx, cancel := context.WithTimeout(ctx, DefaultStartupTimeout)
	defer cancel()

	s, err := newMCPSession(startCtx, p, o)
	if err != nil {
		return nil, fmt.Errorf("MCP server %q: %w", server, err)
	}

	return s, nil
}

// childLabel names a child in the log, so that two sessions against the same
// server can be told apart.
func childLabel(server, session string) string {
	if session == "" {
		return server
	}

	return server + " (" + session + ")"
}

// childPipe is a stdio child process as a [pipe]: its stdin takes
// newline-delimited JSON-RPC and its stdout produces it.
type childPipe struct {
	cmd   *exec.Cmd
	label string
	logf  Logf

	enc *mcpproxy.Encoder
	dec *mcpproxy.Decoder

	stdin io.Closer

	mu     sync.Mutex
	closed bool
	waited bool
	waitCh chan struct{}
}

var _ pipe = (*childPipe)(nil)

// startChild spawns the server's command. The child inherits the operator's
// environment, which is the point of running it here, with the entry's own
// env layered on top.
func startChild(
	ctx context.Context, entry MCPServer, label string, logf Logf,
) (*childPipe, error) {
	// The child is deliberately not bound to the caller's context: it
	// lives as long as the session, which the caller ends with Close, and
	// opening the session may well have a short-lived context of its own.
	// The operator's own mcp.json is the authority on what runs here.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), entry.Command, entry.Args...)
	cmd.Env = childEnv(entry.Env)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("open stdin: %w", err)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("open stdout: %w", err)
	}

	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("open stderr: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", entry.Command, err)
	}

	p := &childPipe{
		cmd:    cmd,
		label:  label,
		logf:   logf,
		enc:    mcpproxy.NewEncoder(stdin),
		dec:    mcpproxy.NewDecoder(stdout),
		stdin:  stdin,
		waitCh: make(chan struct{}),
	}

	if p.logf == nil {
		p.logf = discardLogf
	}

	go p.drainStderr(stderr)

	return p, nil
}

// childEnv is the operator's environment with the entry's own variables
// layered on top, which is how the standard mcpServers format is read.
func childEnv(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}

	out := os.Environ()

	for _, name := range sortedKeys(env) {
		out = append(out, name+"="+env[name])
	}

	return out
}

// maxStderrLine caps how much of one standard error line reaches the log.
// The rest of the line is read and thrown away rather than left in the pipe:
// a child that blocks writing to a full standard error never reads its next
// request, and the session then hangs with nothing in the log to say why.
const maxStderrLine = 1 << 20

// drainStderr keeps the child's standard error moving, so that a server that
// logs there cannot block on a full pipe, and puts what it says in the log.
//
// It reads until the pipe ends, whatever the child writes. A line longer
// than [maxStderrLine] is logged truncated and consumed to its end; the only
// thing that stops the drain is the pipe itself, and that is said out loud.
func (p *childPipe) drainStderr(r io.Reader) {
	br := bufio.NewReaderSize(r, 4096)

	for {
		line, err := readCappedLine(br, maxStderrLine)

		if len(line) > 0 {
			p.logf("%s: %s", p.label, line)
		}

		if err != nil {
			if !errors.Is(err, io.EOF) {
				p.logf("%s: stopped reading standard error: %v", p.label, err)
			}

			return
		}
	}
}

// readCappedLine reads one line, keeping at most max bytes of it and
// discarding the rest. The error is the reader's own, so the caller sees the
// end of the pipe and nothing else.
func readCappedLine(r *bufio.Reader, max int) (string, error) {
	var (
		kept      []byte
		truncated bool
	)

	for {
		chunk, err := r.ReadSlice('\n')

		switch room := max - len(kept); {
		case room <= 0 && len(chunk) > 0:
			truncated = true
		case len(chunk) > room:
			kept = append(kept, chunk[:room]...)
			truncated = true
		default:
			kept = append(kept, chunk...)
		}

		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}

		line := string(trimEOL(kept))

		if truncated {
			line += " (truncated)"
		}

		return line, err
	}
}

// trimEOL drops the line terminator ReadSlice leaves on.
func trimEOL(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}

	return b
}

// send writes one JSON-RPC message to the child's stdin.
func (p *childPipe) send(msg json.RawMessage) error {
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()

	if closed {
		return ErrSessionClosed
	}

	if err := p.enc.Encode(msg); err != nil {
		return fmt.Errorf("write to %s: %w", p.label, err)
	}

	return nil
}

// recv reads the next JSON-RPC message from the child's stdout. It returns
// io.EOF when the child has closed its stdout or died.
func (p *childPipe) recv() (json.RawMessage, error) {
	line, err := p.dec.ReadLine()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, io.EOF
		}

		return nil, fmt.Errorf("read from %s: %w", p.label, err)
	}

	msg := make(json.RawMessage, len(line))
	copy(msg, line)

	return msg, nil
}

// close kills the child. Closing its stdin first gives a server that exits
// on end of input the chance to do so; the kill is what guarantees no child
// outlives its session.
func (p *childPipe) close() error {
	p.mu.Lock()

	if p.closed {
		p.mu.Unlock()
		<-p.waitCh

		return nil
	}

	p.closed = true
	p.mu.Unlock()

	_ = p.stdin.Close()

	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}

	p.mu.Lock()

	if !p.waited {
		p.waited = true

		_ = p.cmd.Wait()

		close(p.waitCh)
	}

	p.mu.Unlock()

	return nil
}
