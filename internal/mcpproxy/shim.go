package mcpproxy

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

// DefaultRequestTimeout is how long a tools/call blocks waiting for an executing machine
// to attach before it fails with a JSON-RPC error saying no executing machine was
// attached. The CPC's request_timeout overrides it.
const DefaultRequestTimeout = 10 * time.Minute

// DefaultHandshakeWait is how long the methods that describe the server,
// initialize, tools/list and ping, wait for an executing machine before the shim answers
// them itself from its cache. It is short on purpose: Claude treats a server
// whose initialize does not complete as unhealthy, so a detached CPC has to
// answer the handshake rather than block on it.
const DefaultHandshakeWait = 2 * time.Second

// DefaultAttachInterval is how often the shim retries opening its session
// while no executing machine is attached.
const DefaultAttachInterval = time.Second

// DefaultMaxRefusalWait is the longest the shim waits between attempts once
// an executing machine has refused its session outright, as opposed to no executing machine being
// there to ask. The wait starts at the attach interval and doubles with
// every consecutive refusal, because the answer does not change until the
// operator changes something, and every attempt is a round trip to the executing machine
// and a line in its log.
const DefaultMaxRefusalWait = time.Minute

// FallbackProtocolVersion is the MCP protocol version the shim reports in an
// initialize result it answers itself, when the client's own initialize
// named no version to echo back.
const FallbackProtocolVersion = "2025-06-18"

// ErrUpstreamExhausted is returned by an [Upstream] that can serve no
// further session. The shim stops trying to re-home when it sees it.
var ErrUpstreamExhausted = errors.New("mcpproxy: the upstream can open no further session")

// Upstream opens the shim's proxied MCP session towards the executing machine. It
// is opened once per home: a session that is re-homed, because its executing machine
// detached or another took over, is opened again with the same session id
// and the recorded handshake in the header.
type Upstream interface {
	// Open opens one proxied MCP session. The returned stream carries raw
	// newline-delimited JSON-RPC in both directions. An error means no
	// executing machine could be reached; the shim retries until [ErrUpstreamExhausted].
	// An error that is a [RefusedError] is an executing machine's own no, and the
	// shim backs off before asking it again.
	Open(ctx context.Context, session string, s Stream) (io.ReadWriteCloser, error)
}

// ShimOption configures a [Shim].
type ShimOption func(*Shim)

// WithRequestTimeout overrides [DefaultRequestTimeout].
func WithRequestTimeout(d time.Duration) ShimOption {
	return func(s *Shim) { s.timeout = d }
}

// WithHandshakeWait overrides [DefaultHandshakeWait].
func WithHandshakeWait(d time.Duration) ShimOption {
	return func(s *Shim) { s.handshakeWait = d }
}

// WithAttachInterval overrides [DefaultAttachInterval].
func WithAttachInterval(d time.Duration) ShimOption {
	return func(s *Shim) { s.attachInterval = d }
}

// WithMaxRefusalWait overrides [DefaultMaxRefusalWait].
func WithMaxRefusalWait(d time.Duration) ShimOption {
	return func(s *Shim) { s.maxRefusalWait = d }
}

// WithStdio replaces the client-facing pipes, for tests. The default is the
// process's own stdin and stdout, which is what Claude spawned the shim
// with.
func WithStdio(in io.Reader, out io.Writer) ShimOption {
	return func(s *Shim) {
		s.in = in
		s.out = out
	}
}

// WithCache gives the shim the handshake cache it answers initialize and
// tools/list from when no executing machine is attached, and writes a fresh handshake to.
// Without one the shim keeps the handshake only for the life of the process.
func WithCache(c Cache) ShimOption {
	return func(s *Shim) { s.cache = c }
}

// WithUpstream replaces the daemon connection the shim forwards over. It is
// how a shim is given an upstream that can re-home, see
// [NewSocketUpstream], and how a test substitutes a fake MCP server.
func WithUpstream(u Upstream) ShimOption {
	return func(s *Shim) { s.up = u }
}

// WithSession sets the session id, which is stable across a re-homing so
// that the new executing machine spawns the child for the same session the old one had.
// The default is a fresh random id.
func WithSession(session string) ShimOption {
	return func(s *Shim) { s.session = session }
}

// WithLogf sets where the shim reports what it is doing. The default
// discards it. Nothing the shim logs is on the client-facing pipes, which
// carry JSON-RPC alone.
func WithLogf(logf func(format string, args ...any)) ShimOption {
	return func(s *Shim) { s.logf = logf }
}

// Shim is one stdio MCP server as far as Claude is concerned: it owns the
// client-facing session for one published server and forwards JSON-RPC to
// the executing machine through the daemon.
//
// The server name and the daemon connection have no sensible defaults and
// are required; everything else is an option.
type Shim struct {
	server string

	timeout        time.Duration
	handshakeWait  time.Duration
	attachInterval time.Duration
	maxRefusalWait time.Duration
	in             io.Reader
	out            io.Writer
	cache          Cache
	up             Upstream
	session        string
	logf           func(format string, args ...any)

	// mu guards the recorded handshake, which the event loop writes and
	// the connecting goroutine reads.
	mu            sync.Mutex
	initParams    json.RawMessage
	initialized   bool
	handshakeDone bool
}

// NewShim returns the shim for one published server. The upstream has no
// default and is required: [WithUpstream].
func NewShim(server string, opts ...ShimOption) *Shim {
	s := &Shim{
		server:         server,
		timeout:        DefaultRequestTimeout,
		handshakeWait:  DefaultHandshakeWait,
		attachInterval: DefaultAttachInterval,
		maxRefusalWait: DefaultMaxRefusalWait,
		in:             os.Stdin,
		out:            os.Stdout,
		session:        newSessionID(),
		logf:           func(string, ...any) {},
	}

	for _, opt := range opts {
		opt(s)
	}

	if s.cache == nil {
		s.cache = nopCache{}
	}

	return s
}

// Server returns the published server name the shim proxies.
func (s *Shim) Server() string {
	return s.server
}

// Session returns the session id the shim opens its streams with. It is
// stable across a re-homing.
func (s *Shim) Session() string {
	return s.session
}

// newSessionID returns a random session id. The id is only ever compared,
// never parsed.
func newSessionID() string {
	var b [8]byte

	// rand.Read is documented never to fail.
	_, _ = rand.Read(b[:])

	return hex.EncodeToString(b[:])
}

func (s *Shim) recordInitialize(params json.RawMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.initParams = bytes.Clone(params)
}

func (s *Shim) recordInitialized() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.initialized = true
}

// markHandshakeDone records that the client's initialize has been answered.
// From then on the client will not send it again, so every further home has
// to be opened with the recorded handshake for the executing machine to replay.
func (s *Shim) markHandshakeDone() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.handshakeDone = true
}

func (s *Shim) needsReplay() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.handshakeDone
}

// handshakeState returns what a stream header needs: the recorded
// initialize params, whether notifications/initialized was seen, and
// whether this home has to replay them.
func (s *Shim) handshakeState() (json.RawMessage, bool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.initParams, s.initialized, s.handshakeDone
}

// protocolVersion is the version the client asked for in its initialize, or
// [FallbackProtocolVersion].
func (s *Shim) protocolVersion() string {
	params, _, _ := s.handshakeState()

	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}

	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err == nil && p.ProtocolVersion != "" {
			return p.ProtocolVersion
		}
	}

	return FallbackProtocolVersion
}

// syntheticInitialize is the initialize result the shim answers with when it
// has neither an executing machine nor a cached handshake: enough for Claude to consider
// the server healthy, and honest about the tool list being unavailable.
func (s *Shim) syntheticInitialize() json.RawMessage {
	result, err := json.Marshal(map[string]any{
		"protocolVersion": s.protocolVersion(),
		"capabilities": map[string]any{
			"tools": map[string]any{"listChanged": true},
		},
		"serverInfo": map[string]any{
			"name":    "ladulas/" + s.server,
			"version": "0",
		},
		"instructions": "Proxied by Ladulås. No machine that runs it can be reached, " +
			"so this server's tools are not listed yet; they appear when one can.",
	})
	if err != nil {
		// The value is a literal map of strings; it cannot fail to
		// marshal.
		panic(fmt.Sprintf("marshal synthetic initialize result: %v", err))
	}

	return result
}

func (s *Shim) cacheInitialize(result json.RawMessage) {
	h, _ := s.cache.Get(s.server)
	h.Initialize = bytes.Clone(result)
	h.UpdatedAt = time.Now()

	if err := s.cache.Put(s.server, h); err != nil {
		s.logf("cache the %s initialize result: %v", s.server, err)
	}
}

func (s *Shim) cacheTools(result json.RawMessage) {
	h, _ := s.cache.Get(s.server)
	h.Tools = bytes.Clone(result)
	h.UpdatedAt = time.Now()

	if err := s.cache.Put(s.server, h); err != nil {
		s.logf("cache the %s tool list: %v", s.server, err)
	}
}

// Run serves the client-facing session until Claude closes its stdin or the
// context is cancelled.
//
// Run records Claude's initialize params and whether it sent
// notifications/initialized, so that a re-homed session can be replayed to a
// fresh child: they travel in [Stream].
//
// The first home is opened with an empty [Stream.InitializeParams],
// because the client's own initialize is forwarded and does the handshake.
// Every home after the client's initialize has been answered carries the
// recorded params, because the client will not send them again and the fresh
// child has to be handshaked by the executing machine.
func (s *Shim) Run(ctx context.Context) error {
	if s.up == nil {
		return errors.New("mcpproxy: the shim has no upstream to forward to")
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	r := &shimRun{
		s:        s,
		ctx:      ctx,
		inflight: make(map[string]inflightCall),
		probes:   make(map[string]bool),
		openCh:   make(chan openResult, 1),
		sealedCh: make(chan string, 1),
		upLines:  make(chan upMessage, 64),
		upDown:   make(chan upEvent, 8),
	}

	defer r.closeUpstream()

	clientLines := make(chan []byte)
	clientDone := make(chan error, 1)

	go readLines(ctx, s.in, clientLines, clientDone)

	timer := time.NewTimer(time.Hour)
	timer.Stop()

	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("serve the %s session: %w", s.server, ctx.Err())
		case err := <-clientDone:
			if err != nil && !errors.Is(err, io.EOF) {
				return fmt.Errorf("read from the MCP client: %w", err)
			}

			return nil
		case line := <-clientLines:
			if err := r.handleClient(line); err != nil {
				return err
			}
		case m := <-r.upLines:
			if m.gen != r.gen {
				continue
			}

			if err := r.handleUpstream(m.line); err != nil {
				return err
			}
		case e := <-r.upDown:
			if e.gen != r.gen {
				continue
			}

			if err := r.lost(e.err); err != nil {
				return err
			}
		case res := <-r.openCh:
			if err := r.installed(res); err != nil {
				return err
			}
		case reason := <-r.sealedCh:
			if err := r.sealedChanged(reason); err != nil {
				return err
			}
		case <-timer.C:
		}

		if err := r.expire(time.Now()); err != nil {
			return err
		}

		r.resetTimer(timer)
	}
}

// inflightCall is a client request forwarded to the current home and not
// yet answered.
type inflightCall struct {
	id     any
	method string
}

// fallback is what the shim answers a call with when no executing machine attached in
// time.
type fallback int

const (
	// fallbackDrop discards the message. Notifications are dropped.
	fallbackDrop fallback = iota
	// fallbackError answers with a no_approver JSON-RPC error.
	fallbackError
	// fallbackInitialize answers from the cached initialize result.
	fallbackInitialize
	// fallbackToolsList answers from the cached tool list.
	fallbackToolsList
	// fallbackPing answers the ping itself; the shim is alive even when
	// no executing machine is.
	fallbackPing
)

// waiter is a client message held until an executing machine attaches or its deadline
// passes.
type waiter struct {
	call     Call
	deadline time.Time
	fallback fallback
}

type upMessage struct {
	gen  uint64
	line []byte
}

type upEvent struct {
	gen uint64
	err error
}

type openResult struct {
	conn io.ReadWriteCloser
	// replay is whether the header this home was opened with carried the
	// recorded handshake.
	replay bool
	err    error
}

// shimRun is one Run's state. Every field is owned by the event loop; the
// goroutines communicate over the channels alone.
type shimRun struct {
	s   *Shim
	ctx context.Context

	// conn is the current home, nil while detached, and gen counts the
	// homes so that a message from a previous one can be dropped.
	conn io.ReadWriteCloser
	gen  uint64

	inflight map[string]inflightCall
	waiters  []*waiter
	// probes are the ids of the tools/list requests the shim makes on its
	// own behalf after a re-homing.
	probes   map[string]bool
	probeSeq int
	// lastTools is the tools/list result the client was last given, which
	// is what a re-homed server's tool list is compared against.
	lastTools json.RawMessage

	connecting bool
	// sealed is the reason no session can open while the machine that
	// would decide is sealed, "" otherwise. Action calls are answered with
	// it at once rather than held for their timeout: nothing changes until
	// somebody unlocks, and an agent waiting ten minutes to be told so is
	// the hang this exists to prevent.
	sealed   string
	sealedCh chan string
	openCh   chan openResult
	upLines  chan upMessage
	upDown   chan upEvent
}

// handleClient forwards or holds one message from the MCP client.
func (r *shimRun) handleClient(line []byte) error {
	c, err := ParseCall(line)
	if err != nil {
		// Everything the shim cannot inspect is dropped rather than
		// forwarded, an id-less action method included: it cannot
		// say what it would do with it, and an unapprovable call is a
		// denied one.
		r.s.logf("dropping a message from the client: %v", err)

		return nil
	}

	// The first client message is what starts the search for an executing machine: an
	// idle shim needs no child spawned on the operator's machine.
	r.ensureConnecting()

	switch {
	case c.Response:
		return r.forwardOrDrop(c)
	case c.Method == MethodInitialize:
		r.s.recordInitialize(c.Params)

		return r.forwardOrWait(c, r.s.handshakeWait, fallbackInitialize)
	case c.Method == MethodInitialized:
		r.s.recordInitialized()

		// Not held: a home opened after the handshake was recorded
		// replays it from the stream header.
		return r.forwardOrDrop(c)
	case c.Method == MethodToolsList:
		return r.forwardOrWait(c, r.s.handshakeWait, fallbackToolsList)
	case c.Method == MethodPing:
		return r.forwardOrWait(c, r.s.handshakeWait, fallbackPing)
	case c.Notification:
		// A real notification, by method and not merely by a missing
		// id: [ParseCall] refused the id-less action methods before
		// this.
		return r.forwardOrWait(c, r.s.timeout, fallbackDrop)
	default:
		if r.conn == nil && r.sealed != "" {
			return r.answerLocally(&waiter{call: c, fallback: fallbackError})
		}

		return r.forwardOrWait(c, r.s.timeout, fallbackError)
	}
}

// sealedChanged records whether the machine that would decide is sealed, and
// answers the action calls waiting for a session when it is.
func (r *shimRun) sealedChanged(reason string) error {
	r.sealed = reason

	if reason == "" {
		return nil
	}

	kept := r.waiters[:0]

	for _, w := range r.waiters {
		if w.fallback != fallbackError {
			kept = append(kept, w)

			continue
		}

		if err := r.answerLocally(w); err != nil {
			return err
		}
	}

	r.waiters = kept

	return nil
}

// forwardOrWait forwards the call to the current home, or holds it until one
// attaches or the deadline passes. A call whose write fails never reached
// the child, so it goes back to waiting rather than failing: the home it
// was written to has just gone away, and the next one will serve it.
func (r *shimRun) forwardOrWait(c Call, wait time.Duration, fb fallback) error {
	if r.conn != nil {
		forwarded, err := r.tryForward(c)
		if err != nil {
			return err
		}

		if forwarded {
			return nil
		}
	}

	r.waiters = append(r.waiters, &waiter{
		call:     c,
		deadline: time.Now().Add(wait),
		fallback: fb,
	})

	return nil
}

// forwardOrDrop forwards the call if there is a home, and drops it
// otherwise. It is for the messages that only make sense to whoever is
// listening now: the client's responses to a server-initiated request, and
// the initialized notification a fresh child is handshaked with instead.
func (r *shimRun) forwardOrDrop(c Call) error {
	if r.conn == nil {
		return nil
	}

	_, err := r.tryForward(c)

	return err
}

// tryForward writes the call to the current home unmodified. It reports
// whether the write landed; a failure has already torn the home down.
func (r *shimRun) tryForward(c Call) (bool, error) {
	var key string

	if !c.Response && !c.Notification && c.ID != nil {
		key = idKey(c.ID)
		r.inflight[key] = inflightCall{id: c.ID, method: c.Method}
	}

	if err := writeLine(r.conn, c.Raw); err != nil {
		// Not in flight after all: the caller decides whether to hold
		// it for the next home.
		if key != "" {
			delete(r.inflight, key)
		}

		return false, r.lost(fmt.Errorf("write to the executing machine: %w", err))
	}

	return true, nil
}

// handleUpstream passes one message from the executing machine on to the client. Traffic
// the other way, notifications, logging, sampling/createMessage and
// elicitation/create requests, is forwarded unmodified too.
func (r *shimRun) handleUpstream(line []byte) error {
	c, err := ParseCall(line)
	if err != nil {
		r.s.logf("dropping a message from the executing machine: %v", err)

		return nil
	}

	if c.Response {
		key := idKey(c.ID)

		if r.probes[key] {
			delete(r.probes, key)

			return r.handleProbe(c)
		}

		if inf, ok := r.inflight[key]; ok {
			delete(r.inflight, key)

			if inf.method == MethodInitialize {
				// Even a failed initialize is the client's only
				// one, so every home after this replays it.
				r.s.markHandshakeDone()
			}

			r.observeResult(inf.method, c.Result)
		}
	}

	return r.writeClient(c.Raw)
}

// observeResult caches the handshake results as they pass through, so that
// the next shim to start with no executing machine attached has something to answer with.
func (r *shimRun) observeResult(method string, result json.RawMessage) {
	if len(result) == 0 {
		return
	}

	switch method {
	case MethodInitialize:
		r.s.cacheInitialize(result)
	case MethodToolsList:
		r.lastTools = bytes.Clone(result)
		r.s.cacheTools(result)
	}
}

// handleProbe answers the tools/list the shim issued itself after a
// re-homing: if the fresh child's tools differ from what the client was last
// given, the client is told to refresh.
func (r *shimRun) handleProbe(c Call) error {
	if len(c.Result) == 0 {
		r.s.logf("the re-homed %s server did not list its tools", r.s.server)

		return nil
	}

	differ, err := toolsDiffer(r.lastTools, c.Result)
	if err != nil {
		r.s.logf("compare the re-homed %s tool list: %v", r.s.server, err)
	}

	r.lastTools = bytes.Clone(c.Result)
	r.s.cacheTools(c.Result)

	if !differ {
		return nil
	}

	msg, err := notificationMessage(MethodToolsListChanged, nil)
	if err != nil {
		return err
	}

	return r.writeClient(msg)
}

// probeTools asks a freshly re-homed server for its tool list, on the shim's
// own behalf and in its own id namespace, so that the answer is not
// mistaken for one of the client's.
func (r *shimRun) probeTools() error {
	r.probeSeq++

	id := fmt.Sprintf("ladulas/tools-list/%d", r.probeSeq)

	msg, err := requestMessage(id, MethodToolsList, struct{}{})
	if err != nil {
		return err
	}

	r.probes[idKey(id)] = true

	if err := writeLine(r.conn, msg); err != nil {
		return r.lost(fmt.Errorf("probe the re-homed tool list: %w", err))
	}

	return nil
}

// installed takes the result of an open attempt.
func (r *shimRun) installed(res openResult) error {
	r.connecting = false

	if res.conn != nil {
		r.sealed = ""
	}

	// An upstream that will open no further session is not the shim's
	// error to return: the requests that were waiting for it fail on their
	// own deadlines with the source that says nobody was there.
	if res.conn == nil {
		r.s.logf("giving up on attaching the %s session: %v", r.s.server, res.err)

		return nil
	}

	if r.conn != nil {
		// Nothing opens a second home while one is up, but a closed
		// stream is better than a leaked one.
		_ = res.conn.Close()

		return nil
	}

	r.conn = res.conn
	r.gen++

	go readUpstream(r.ctx, res.conn, r.gen, r.upLines, r.upDown)

	// The handshake may have been answered from the cache while this open
	// was in flight, in which case the header did not carry the replay and
	// the executing machine's child has not been handshaked. Start over.
	if r.s.needsReplay() && !res.replay {
		return r.lost(errors.New("attached before the handshake was recorded"))
	}

	if res.replay {
		if err := r.probeTools(); err != nil {
			return err
		}

		if r.conn == nil {
			// The probe failed and lost() has already re-queued the
			// reconnect.
			return nil
		}
	}

	return r.flush()
}

// flush forwards everything that was waiting for a home.
func (r *shimRun) flush() error {
	waiters := r.waiters
	r.waiters = nil

	for _, w := range waiters {
		if r.conn == nil {
			// The home went away mid-flush; the rest go back to
			// waiting.
			r.waiters = append(r.waiters, w)

			continue
		}

		forwarded, err := r.tryForward(w.call)
		if err != nil {
			return err
		}

		if !forwarded {
			r.waiters = append(r.waiters, w)
		}
	}

	return nil
}

// expire answers the waiters whose deadline has passed.
func (r *shimRun) expire(now time.Time) error {
	if len(r.waiters) == 0 {
		return nil
	}

	kept := r.waiters[:0]

	for _, w := range r.waiters {
		if w.deadline.After(now) {
			kept = append(kept, w)

			continue
		}

		if err := r.answerLocally(w); err != nil {
			return err
		}
	}

	r.waiters = kept

	return nil
}

// answerLocally is what the shim says when no executing machine attached in time.
func (r *shimRun) answerLocally(w *waiter) error {
	switch w.fallback {
	case fallbackDrop:
		r.s.logf("dropping %s: no executing machine attached", w.call.Method)

		return nil
	case fallbackError:
		words := "no operator machine was attached to this CPC"
		if r.sealed != "" {
			words = r.sealed
		}

		d := Deny("", SourceNoApprover, words)

		raw, err := ErrorResponse(w.call.ID, d)
		if err != nil {
			return err
		}

		return r.writeClient(raw)
	case fallbackPing:
		raw, err := resultResponse(w.call.ID, json.RawMessage(`{}`))
		if err != nil {
			return err
		}

		return r.writeClient(raw)
	case fallbackInitialize:
		h, _ := r.s.cache.Get(r.s.server)

		result := h.Initialize
		if len(result) == 0 {
			result = r.s.syntheticInitialize()
		}

		raw, err := resultResponse(w.call.ID, result)
		if err != nil {
			return err
		}

		if err := r.writeClient(raw); err != nil {
			return err
		}

		r.s.markHandshakeDone()

		return nil
	case fallbackToolsList:
		h, _ := r.s.cache.Get(r.s.server)

		result := h.Tools
		if len(result) == 0 {
			result = json.RawMessage(`{"tools":[]}`)
		}

		// Recorded as what the client was given, so that a later
		// re-homing can tell whether the real list differs from it.
		r.lastTools = bytes.Clone(result)

		raw, err := resultResponse(w.call.ID, result)
		if err != nil {
			return err
		}

		return r.writeClient(raw)
	default:
		return fmt.Errorf("mcpproxy: unknown fallback %d", w.fallback)
	}
}

// lost tears the current home down: everything in flight on the old child
// fails with an error naming the cause, and the shim starts looking for the
// next executing machine.
func (r *shimRun) lost(cause error) error {
	if r.conn == nil {
		return nil
	}

	r.s.logf("the %s session lost its executing machine: %v", r.s.server, cause)

	r.closeUpstream()

	inflight := r.inflight
	r.inflight = make(map[string]inflightCall)
	r.probes = make(map[string]bool)

	for _, inf := range inflight {
		d := Deny("", SourceCancelled,
			"the operator machine handling this session detached")

		raw, err := ErrorResponse(inf.id, d)
		if err != nil {
			return err
		}

		if err := r.writeClient(raw); err != nil {
			return err
		}
	}

	r.ensureConnecting()

	return nil
}

func (r *shimRun) closeUpstream() {
	if r.conn == nil {
		return
	}

	_ = r.conn.Close()
	r.conn = nil
	r.gen++
}

// ensureConnecting starts the search for an executing machine unless one is attached or a
// search is already running.
func (r *shimRun) ensureConnecting() {
	if r.conn != nil || r.connecting {
		return
	}

	r.connecting = true

	go r.connect()
}

// connect opens the session, retrying until an executing machine accepts it. Waiting
// requests time out on their own deadlines, so the retry loop has no
// deadline of its own.
//
// No executing machine being attached is retried at the attach interval: the daemon
// answers that itself, and the executing machine that shows up next may well accept. An
// executing machine that refused the session is asked again with a wait that doubles on
// every consecutive refusal, up to the maximum, and drops back to the
// attach interval as soon as an attempt is not refused — a change of executing machine is
// worth asking about promptly.
func (r *shimRun) connect() {
	wait := r.s.attachInterval
	sealed := ""

	for {
		params, initialized, replay := r.s.handshakeState()

		h := Stream{Server: r.s.server}
		if replay {
			h.InitializeParams = params
			h.Initialized = initialized
		}

		conn, err := r.s.up.Open(r.ctx, r.s.session, h)
		if err == nil {
			select {
			case r.openCh <- openResult{conn: conn, replay: replay}:
			case <-r.ctx.Done():
				_ = conn.Close()
			}

			return
		}

		if r.ctx.Err() != nil || errors.Is(err, ErrUpstreamExhausted) {
			select {
			case r.openCh <- openResult{err: err}:
			case <-r.ctx.Done():
			}

			return
		}

		var refused *RefusedError

		isSealed := errors.As(err, &refused) && refused.Sealed

		// Sealed is said to the event loop when it starts and when it
		// ends, and asked about again at the attach interval rather than
		// backed off from: unlocking is the one change that matters, and it
		// should open the session within a second.
		now := ""
		if isSealed {
			now = refused.Reason
			if refused.By != "" {
				now = refused.By + ": " + refused.Reason
			}
		}

		if now != sealed {
			sealed = now

			select {
			case r.sealedCh <- now:
			case <-r.ctx.Done():
				return
			}
		}

		if isSealed {
			r.s.logf("sealed, asking again in %s: %s", r.s.attachInterval, now)

			select {
			case <-r.ctx.Done():
				return
			case <-time.After(r.s.attachInterval):
			}

			continue
		}

		if errors.As(err, &refused) {
			r.s.logf("%s refused the %s session, asking again in %s: %s",
				refused.By, r.s.server, wait, refused.Reason)
		} else {
			wait = r.s.attachInterval

			r.s.logf("no executing machine for the %s session yet: %v", r.s.server, err)
		}

		select {
		case <-r.ctx.Done():
			return
		case <-time.After(wait):
		}

		if refused != nil {
			wait = min(wait*2, max(r.s.maxRefusalWait, r.s.attachInterval))
		}
	}
}

// resetTimer arms the timer for the earliest waiting deadline.
func (r *shimRun) resetTimer(t *time.Timer) {
	t.Stop()

	if len(r.waiters) == 0 {
		return
	}

	earliest := r.waiters[0].deadline

	for _, w := range r.waiters[1:] {
		if w.deadline.Before(earliest) {
			earliest = w.deadline
		}
	}

	d := time.Until(earliest)
	if d < 0 {
		d = 0
	}

	t.Reset(d)
}

// writeClient writes one JSON-RPC message to the client. A failure there is
// fatal: the shim has nowhere left to answer.
func (r *shimRun) writeClient(raw json.RawMessage) error {
	if err := writeLine(r.s.out, raw); err != nil {
		return fmt.Errorf("write to the MCP client: %w", err)
	}

	return nil
}

// writeLine writes one newline-delimited JSON message.
func writeLine(w io.Writer, raw []byte) error {
	line := make([]byte, 0, len(raw)+1)
	line = append(line, raw...)
	line = append(line, '\n')

	if _, err := w.Write(line); err != nil {
		return fmt.Errorf("write line: %w", err)
	}

	return nil
}

// readLines pumps newline-delimited JSON from r, reporting why it stopped on
// done.
func readLines(ctx context.Context, r io.Reader, lines chan<- []byte, done chan<- error) {
	dec := NewDecoder(r)

	for {
		line, err := dec.ReadLine()
		if err != nil {
			select {
			case done <- err:
			case <-ctx.Done():
			}

			return
		}

		select {
		case lines <- bytes.Clone(line):
		case <-ctx.Done():
			return
		}
	}
}

// readUpstream pumps one home's messages into the event loop, tagged with
// the generation, so that a message from a home that has already been torn
// down is dropped rather than answered.
func readUpstream(
	ctx context.Context, conn io.Reader, gen uint64,
	lines chan<- upMessage, down chan<- upEvent,
) {
	dec := NewDecoder(conn)

	for {
		line, err := dec.ReadLine()
		if err != nil {
			select {
			case down <- upEvent{gen: gen, err: err}:
			case <-ctx.Done():
			}

			return
		}

		select {
		case lines <- upMessage{gen: gen, line: bytes.Clone(line)}:
		case <-ctx.Done():
			return
		}
	}
}

// nopCache is the cache of a shim that was given none: every lookup misses
// and nothing is recorded.
type nopCache struct{}

func (nopCache) Get(string) (ServerHandshake, bool) {
	return ServerHandshake{}, false
}

func (nopCache) Put(string, ServerHandshake) error {
	return nil
}

// interface checks.
var (
	_ Cache = nopCache{}
	_ Cache = (*FileCache)(nil)
	_ Cache = (*MemoryCache)(nil)
)
