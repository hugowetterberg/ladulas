// Package child is ladulasd's half and its children's half of one unit
// (decision BO): ladulasd starts the sync process and the broker by running
// its own executable again in a hidden child mode, and talks to each over
// its standard input and output.
//
// The channel is a yamux session on the pipe pair. Either side opens
// streams, and the first byte of a stream says which of the other side's
// listeners it is for; on each listener is an HTTP server speaking HTTP/1.1
// and HTTP/2 with prior knowledge, which is what the unix sockets the
// channel replaced spoke, so the Connect handlers and clients that served
// and called those sockets serve and call the streams unchanged. Standard
// error stays the child's log, which the parent copies to the journal under
// the child's own name.
package child

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hashicorp/yamux"
)

// Tag is the first byte of a stream, naming the listener it is for.
type Tag byte

const (
	// TagSupervise is the child's ChildService, which only the parent
	// calls.
	TagSupervise Tag = 's'
	// TagCalls is each side's services to the other: ladulasd's sync route
	// and broker decisions to a child, and a child's own services — sync's
	// peer services, the broker's runs — to ladulasd.
	TagCalls Tag = 'c'
)

// tagTimeout bounds how long an accepted stream may take to say what it is
// for.
const tagTimeout = 10 * time.Second

// Channel is one end of a parent and child's channel.
type Channel struct {
	session   *yamux.Session
	listeners map[Tag]*streamListener
	log       *slog.Logger
}

// pipe joins a read half and a write half into the one connection yamux
// runs over. Closing it closes both, which is what tells the other end the
// channel is gone.
type pipe struct {
	io.Reader
	io.Writer

	closers []io.Closer
}

func (p pipe) Close() error {
	var errs []error

	for _, c := range p.closers {
		errs = append(errs, c.Close())
	}

	return errors.Join(errs...)
}

// Open runs a channel over r and w. The parent is yamux's client and the
// child its server; nothing else differs between the two ends. Closing the
// channel closes r and w where they are closers.
func Open(r io.Reader, w io.Writer, parent bool, log *slog.Logger) (*Channel, error) {
	conn := pipe{Reader: r, Writer: w}

	for _, half := range []any{r, w} {
		if c, ok := half.(io.Closer); ok {
			conn.closers = append(conn.closers, c)
		}
	}

	cfg := yamux.DefaultConfig()
	cfg.LogOutput = io.Discard
	// A local pipe has no latency to cover, but sync moves whole trees
	// through it: a stream window of a few megabytes keeps a bulk transfer
	// from waiting on window updates.
	cfg.MaxStreamWindowSize = 4 << 20

	var (
		session *yamux.Session
		err     error
	)

	if parent {
		session, err = yamux.Client(conn, cfg)
	} else {
		session, err = yamux.Server(conn, cfg)
	}

	if err != nil {
		return nil, fmt.Errorf("start the channel: %w", err)
	}

	c := &Channel{
		session: session,
		listeners: map[Tag]*streamListener{
			TagSupervise: newStreamListener(),
			TagCalls:     newStreamListener(),
		},
		log: log,
	}

	go c.accept()

	return c, nil
}

// accept hands each stream the other side opens to the listener its tag
// names.
func (c *Channel) accept() {
	defer func() {
		for _, l := range c.listeners {
			_ = l.Close()
		}
	}()

	for {
		stream, err := c.session.AcceptStream()
		if err != nil {
			return
		}

		go c.route(stream)
	}
}

func (c *Channel) route(stream *yamux.Stream) {
	_ = stream.SetReadDeadline(time.Now().Add(tagTimeout))

	var tag [1]byte

	if _, err := io.ReadFull(stream, tag[:]); err != nil {
		_ = stream.Close()

		return
	}

	_ = stream.SetReadDeadline(time.Time{})

	l, ok := c.listeners[Tag(tag[0])]
	if !ok {
		c.log.Warn("a stream on the channel named no listener", "tag", tag[0])

		_ = stream.Close()

		return
	}

	l.deliver(stream)
}

// Dial opens a stream to the other side's listener for tag.
func (c *Channel) Dial(ctx context.Context, tag Tag) (net.Conn, error) {
	type opened struct {
		stream *yamux.Stream
		err    error
	}

	done := make(chan opened, 1)

	go func() {
		stream, err := c.session.OpenStream()
		if err == nil {
			_, err = stream.Write([]byte{byte(tag)})
		}

		done <- opened{stream, err}
	}()

	select {
	case o := <-done:
		if o.err != nil {
			if o.stream != nil {
				_ = o.stream.Close()
			}

			return nil, fmt.Errorf("open a stream on the channel: %w", o.err)
		}

		return o.stream, nil
	case <-ctx.Done():
		go func() {
			if o := <-done; o.stream != nil {
				_ = o.stream.Close()
			}
		}()

		return nil, fmt.Errorf("open a stream on the channel: %w", ctx.Err())
	}
}

// Listener is where the streams the other side opens for tag arrive.
func (c *Channel) Listener(tag Tag) net.Listener {
	return c.listeners[tag]
}

// Transport is an HTTP/2 transport to the other side's listener for tag,
// whatever a request's URL names.
func (c *Channel) Transport(tag Tag) *http.Transport {
	var protocols http.Protocols

	protocols.SetUnencryptedHTTP2(true)

	return &http.Transport{
		Protocols: &protocols,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return c.Dial(ctx, tag)
		},
	}
}

// Serve serves handler on the listener for tag until ctx is done or the
// channel closes. base, when set, decorates each stream's context, which is
// how the parent says which process a call came from.
func (c *Channel) Serve(
	ctx context.Context, tag Tag, handler http.Handler,
	base func(context.Context) context.Context,
) error {
	var protocols http.Protocols

	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)

	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		Protocols:         &protocols,
		ConnContext: func(ctx context.Context, _ net.Conn) context.Context {
			if base != nil {
				return base(ctx)
			}

			return ctx
		},
	}

	served := make(chan struct{})
	defer close(served)

	go func() {
		select {
		case <-ctx.Done():
		case <-c.Done():
		case <-served:
			return
		}

		_ = server.Close()
	}()

	err := server.Serve(c.listeners[tag])
	if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
		return fmt.Errorf("serve the channel: %w", err)
	}

	return nil
}

// Done is closed when the channel is: either side closed it, or the pipe
// under it broke.
func (c *Channel) Done() <-chan struct{} {
	return c.session.CloseChan()
}

// Close closes the channel and the pipe under it.
func (c *Channel) Close() error {
	err := c.session.Close()
	if err != nil {
		return fmt.Errorf("close the channel: %w", err)
	}

	return nil
}

// streamListener is a net.Listener fed by the channel's accept loop.
type streamListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newStreamListener() *streamListener {
	return &streamListener{
		conns:  make(chan net.Conn),
		closed: make(chan struct{}),
	}
}

func (l *streamListener) deliver(conn net.Conn) {
	select {
	case l.conns <- conn:
	case <-l.closed:
		_ = conn.Close()
	}
}

// Accept implements net.Listener.
func (l *streamListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

// Close implements net.Listener.
func (l *streamListener) Close() error {
	l.once.Do(func() {
		close(l.closed)
	})

	return nil
}

// Addr implements net.Listener.
func (l *streamListener) Addr() net.Addr {
	return channelAddr{}
}

type channelAddr struct{}

func (channelAddr) Network() string {
	return "ladulas-child"
}

func (channelAddr) String() string {
	return "stdio"
}

// maxReasonLine is the most of a line the ring keeps.
const maxReasonLine = 1024

// lineRing keeps the last few lines a child wrote to standard error, which
// is what says why it ended when it did not say so itself.
type lineRing struct {
	mu    sync.Mutex
	lines []string
	max   int
}

func (r *lineRing) add(line string) {
	// The last line ends up in `ladulas child` and the status, which want a
	// reason, not a megabyte of one, and which are protobuf strings: a line
	// that is not UTF-8 would make the whole status fail to marshal.
	line = strings.ToValidUTF8(line, "\uFFFD")

	if len(line) > maxReasonLine {
		cut := maxReasonLine
		for cut > 0 && !utf8.RuneStart(line[cut]) {
			cut--
		}

		line = line[:cut] + "…"
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	r.lines = append(r.lines, line)
	if len(r.lines) > r.max {
		r.lines = r.lines[len(r.lines)-r.max:]
	}
}

func (r *lineRing) last() string {
	r.mu.Lock()
	defer r.mu.Unlock()

	if len(r.lines) == 0 {
		return ""
	}

	return r.lines[len(r.lines)-1]
}

// maxLogLine is the most of one line of a child's standard error that is
// kept. The rest of a longer line is read and dropped, never left in the
// pipe: a copy that stopped at a long line, as a bufio.Scanner does, would
// leave nobody reading, and the child's next log line would block it for
// good once the pipe filled — while its heartbeat, which logs nothing, went
// on answering.
const maxLogLine = 1 << 20

// readLines calls fn with each line of r, without its newline and cut to
// maxLogLine, until r ends.
func readLines(r io.Reader, fn func(line string)) {
	br := bufio.NewReaderSize(r, 64<<10)

	var (
		line []byte
		seen int
	)

	for {
		chunk, err := br.ReadSlice('\n')
		chunk = bytes.TrimSuffix(chunk, []byte{'\n'})
		seen += len(chunk)

		if room := maxLogLine - len(line); room > 0 {
			line = append(line, chunk[:min(len(chunk), room)]...)
		}

		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}

		if seen > 0 {
			text := string(line)
			if seen > len(line) {
				text += fmt.Sprintf(" [cut short: %d bytes]", seen)
			}

			fn(text)
		}

		line, seen = line[:0], 0

		if err != nil {
			return
		}
	}
}
