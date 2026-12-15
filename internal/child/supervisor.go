package child

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/pkg/peercred"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
)

// The children's names.
const (
	Sync   = "sync"
	Broker = "broker"
)

// Spec is a child ladulasd starts.
type Spec struct {
	// Name is which child: Sync or Broker.
	Name string
	// Identifier is its journal identifier: "ladulas-sync".
	Identifier string
	// Args follow the executable: "child", "sync".
	Args []string
	// Env is added to the environment the child inherits.
	Env []string
	// Unit is the systemd user unit this child used to run as. ladulasd
	// refuses to start the child while that unit is active: two sync
	// processes on one parent folder lose data, and two brokers would race
	// for the socket.
	Unit string
	// Handler is what ladulasd serves this child's calls with.
	Handler http.Handler
}

// Options configure a Supervisor. Everything has a default.
type Options struct {
	// Version is the parent's, which a child's hello has to match.
	Version string
	// Launch starts a child. The default runs SelfExecutable.
	Launch Launcher
	// Environ is what a child's environment is made from; the default is
	// this process's.
	Environ []string
	Logger  *slog.Logger
	// Logs is where a child's log lines go: DefaultLogSink by default.
	Logs LogSink
	// UnitActive reports whether a systemd user unit is active; the default
	// asks systemctl.
	UnitActive func(ctx context.Context, unit string) bool
	// UnitPoll is how often a blocked child's old unit is looked at again.
	UnitPoll time.Duration
	// Heartbeat is how often a child is asked how it is, and
	// HeartbeatTimeout how long it may go without answering before it is
	// taken for hung.
	Heartbeat        time.Duration
	HeartbeatTimeout time.Duration
	// HelloTimeout bounds a new child's first answer.
	HelloTimeout time.Duration
	// StopTimeout is how long a child asked to stop is given before it is
	// killed.
	StopTimeout time.Duration
	// MinBackoff and MaxBackoff bound the wait before a child that ended is
	// started again; the wait doubles with each quick failure, and a child
	// that ran for HealthyRun starts the count again.
	MinBackoff time.Duration
	MaxBackoff time.Duration
	HealthyRun time.Duration
	// OnChange is told after any child's status changes: its state, its
	// pid, its restarts or how it last ended. It is how the daemon's Observe
	// stream hears of a child going down at once (decision CE). It is
	// called with no lock held and must not block.
	OnChange func()
}

// The defaults.
const (
	DefaultHeartbeat        = 5 * time.Second
	DefaultHeartbeatTimeout = 30 * time.Second
	DefaultHelloTimeout     = 30 * time.Second
	DefaultStopTimeout      = 10 * time.Second
	DefaultMinBackoff       = time.Second
	DefaultMaxBackoff       = time.Minute
	DefaultHealthyRun       = time.Minute
	DefaultUnitPoll         = 10 * time.Second
)

func (o Options) withDefaults() (Options, error) {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}

	if o.Launch == nil {
		exe, err := SelfExecutable()
		if err != nil {
			return o, err
		}

		o.Launch = ExecLauncher(exe)
	}

	if o.Environ == nil {
		o.Environ = os.Environ()
	}

	if o.Logs == nil {
		o.Logs = DefaultLogSink(o.Logger)
	}

	if o.UnitActive == nil {
		o.UnitActive = SystemdUnitActive
	}

	defaults := []struct {
		field *time.Duration
		value time.Duration
	}{
		{&o.Heartbeat, DefaultHeartbeat},
		{&o.HeartbeatTimeout, DefaultHeartbeatTimeout},
		{&o.HelloTimeout, DefaultHelloTimeout},
		{&o.StopTimeout, DefaultStopTimeout},
		{&o.MinBackoff, DefaultMinBackoff},
		{&o.MaxBackoff, DefaultMaxBackoff},
		{&o.HealthyRun, DefaultHealthyRun},
		{&o.UnitPoll, DefaultUnitPoll},
	}

	for _, d := range defaults {
		if *d.field <= 0 {
			*d.field = d.value
		}
	}

	return o, nil
}

// SystemdUnitActive asks systemctl whether a user unit is active. A machine
// without systemctl has no unit to be active.
func SystemdUnitActive(ctx context.Context, unit string) bool {
	path, err := exec.LookPath("systemctl")
	if err != nil {
		return false
	}

	err = exec.CommandContext(ctx, path, "--user", "is-active", "--quiet", unit).Run()

	return err == nil
}

// Supervisor starts ladulasd's children, keeps them running and says how
// they are. A child that dies takes nothing from ladulasd with it.
type Supervisor struct {
	opts    Options
	entries []*entry
}

// ErrNotRunning is a call for a child that is not up.
var ErrNotRunning = errors.New("not running")

// ErrUnknownChild is a name that is not one of the children.
var ErrUnknownChild = errors.New("no such child")

// New builds a supervisor for specs. Nothing starts until Run.
func New(opts Options, specs ...Spec) (*Supervisor, error) {
	opts, err := opts.withDefaults()
	if err != nil {
		return nil, err
	}

	s := &Supervisor{opts: opts}

	for _, spec := range specs {
		s.entries = append(s.entries, &entry{
			spec: spec,
			status: &ladulasv1.ChildStatus{
				Name:  spec.Name,
				State: ladulasv1.ChildState_CHILD_STOPPED,
				Since: timestamppb.Now(),
			},
			actions: make(chan ladulasv1.ChildAction, 1),
			changed: opts.OnChange,
		})
	}

	return s, nil
}

// Run supervises every child until ctx is done, then stops them, the last
// started first, and returns once they have all ended.
func (s *Supervisor) Run(ctx context.Context) {
	stops := make([]chan struct{}, len(s.entries))
	ctxs := make([]context.CancelFunc, len(s.entries))

	for i, e := range s.entries {
		ectx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		ctxs[i] = cancel
		stops[i] = make(chan struct{})

		go func() {
			defer close(stops[i])

			s.supervise(ectx, e)
		}()
	}

	<-ctx.Done()

	for i := len(s.entries) - 1; i >= 0; i-- {
		ctxs[i]()
		<-stops[i]
	}
}

// Status is every child as it is now, in the order they were given.
func (s *Supervisor) Status() []*ladulasv1.ChildStatus {
	out := make([]*ladulasv1.ChildStatus, 0, len(s.entries))

	for _, e := range s.entries {
		out = append(out, e.snapshot())
	}

	return out
}

// Control asks a child to stop, or to start (again).
func (s *Supervisor) Control(name string, action ladulasv1.ChildAction) (*ladulasv1.ChildStatus, error) {
	e := s.find(name)
	if e == nil {
		return nil, fmt.Errorf("%w: %q", ErrUnknownChild, name)
	}

	// The newest request wins: a stop and then a start before either was
	// acted on is a start. Never a blocking send: two callers that both
	// emptied the slot and then both filled it left the second waiting
	// until the supervisor next looked, which it does not while it stops a
	// child, nor at all once the daemon is stopping.
	for {
		select {
		case e.actions <- action:
			return e.snapshot(), nil
		default:
		}

		select {
		case <-e.actions:
		default:
		}
	}
}

// Transport carries ladulasd's calls to the named child's own services,
// over whichever process is current; a call while there is none fails with
// ErrNotRunning.
func (s *Supervisor) Transport(name string) http.RoundTripper {
	return routed{entry: s.find(name), name: name}
}

func (s *Supervisor) find(name string) *entry {
	for _, e := range s.entries {
		if e.spec.Name == name {
			return e
		}
	}

	return nil
}

type entry struct {
	spec    Spec
	actions chan ladulasv1.ChildAction
	// changed is Options.OnChange, nil for none.
	changed func()

	mu        sync.Mutex
	status    *ladulasv1.ChildStatus
	transport *http.Transport
}

func (e *entry) snapshot() *ladulasv1.ChildStatus {
	e.mu.Lock()
	defer e.mu.Unlock()

	return proto.CloneOf(e.status)
}

func (e *entry) set(state ladulasv1.ChildState, reason string) {
	e.mu.Lock()

	moved := e.status.GetState() != state || e.status.GetReason() != reason

	if e.status.GetState() != state {
		e.status.Since = timestamppb.Now()
	}

	e.status.State = state
	e.status.Reason = reason

	e.mu.Unlock()

	// A heartbeat that reports the same state again is not news.
	if moved {
		e.notify()
	}
}

func (e *entry) update(fn func(st *ladulasv1.ChildStatus)) {
	e.mu.Lock()
	fn(e.status)
	e.mu.Unlock()

	e.notify()
}

// notify says the child's status moved.
func (e *entry) notify() {
	if e.changed != nil {
		e.changed()
	}
}

func (e *entry) link(t *http.Transport) {
	e.mu.Lock()
	old := e.transport
	e.transport = t
	e.mu.Unlock()

	if old != nil {
		old.CloseIdleConnections()
	}
}

type routed struct {
	entry *entry
	name  string
}

func (r routed) RoundTrip(req *http.Request) (*http.Response, error) {
	if r.entry == nil {
		return nil, fmt.Errorf("%w: %q", ErrUnknownChild, r.name)
	}

	r.entry.mu.Lock()
	t := r.entry.transport
	state := r.entry.status.GetState()
	reason := r.entry.status.GetReason()
	r.entry.mu.Unlock()

	if t == nil {
		if reason != "" {
			return nil, fmt.Errorf("%s is %w (%s: %s)", r.name, ErrNotRunning, StateWord(state), reason)
		}

		return nil, fmt.Errorf("%s is %w (%s)", r.name, ErrNotRunning, StateWord(state))
	}

	return t.RoundTrip(req) //nolint:wrapcheck // a transport passes the error through as it came
}

// StateWord is a state as `ladulas status` says it.
func StateWord(state ladulasv1.ChildState) string {
	switch state {
	case ladulasv1.ChildState_CHILD_STARTING:
		return "starting"
	case ladulasv1.ChildState_CHILD_WAITING:
		return "waiting"
	case ladulasv1.ChildState_CHILD_READY:
		return "running"
	case ladulasv1.ChildState_CHILD_DEGRADED:
		return "degraded"
	case ladulasv1.ChildState_CHILD_BLOCKED:
		return "blocked"
	case ladulasv1.ChildState_CHILD_RESTARTING:
		return "restarting"
	case ladulasv1.ChildState_CHILD_STOPPED:
		return "stopped"
	case ladulasv1.ChildState_CHILD_STATE_UNSPECIFIED:
	}

	return "unknown"
}

// supervise is one child's life: start it, watch it, start it again.
func (s *Supervisor) supervise(ctx context.Context, e *entry) {
	backoff := s.opts.MinBackoff
	held := false
	first := true

	for {
		if ctx.Err() != nil {
			e.set(ladulasv1.ChildState_CHILD_STOPPED, "the daemon is stopping")

			return
		}

		if held {
			e.set(ladulasv1.ChildState_CHILD_STOPPED, "stopped by hand; `ladulas child start "+e.spec.Name+"` starts it")

			held = s.wait(ctx, e, 0, true)

			continue
		}

		if e.spec.Unit != "" && s.opts.UnitActive(ctx, e.spec.Unit) {
			e.set(ladulasv1.ChildState_CHILD_BLOCKED, fmt.Sprintf(
				"the old unit %s is still running, and ladulasd starts %s itself now: "+
					"run `systemctl --user disable --now %s` and remove its unit file; "+
					"%s starts within %s of that",
				e.spec.Unit, e.spec.Name, e.spec.Unit, e.spec.Name, s.opts.UnitPoll))

			held = s.wait(ctx, e, s.opts.UnitPoll, false)

			continue
		}

		if !first {
			e.update(func(st *ladulasv1.ChildStatus) {
				st.Restarts++
			})
		}

		first = false
		started := time.Now()
		end := s.runOnce(ctx, e)

		e.update(func(st *ladulasv1.ChildStatus) {
			st.Pid = 0

			if end.why != "" {
				st.LastExit = end.why
			}
		})

		switch {
		case ctx.Err() != nil:
			continue
		case end.action == ladulasv1.ChildAction_CHILD_ACTION_STOP:
			held = true

			continue
		case end.action == ladulasv1.ChildAction_CHILD_ACTION_START:
			backoff = s.opts.MinBackoff

			continue
		case end.blocked != "":
			s.opts.Logger.Warn("a child is blocked, and is not started again until asked to",
				"child", e.spec.Name, "reason", end.blocked)
			e.set(ladulasv1.ChildState_CHILD_BLOCKED, end.blocked)

			held = s.wait(ctx, e, 0, false)
			backoff = s.opts.MinBackoff

			continue
		}

		if time.Since(started) >= s.opts.HealthyRun {
			backoff = s.opts.MinBackoff
		}

		s.opts.Logger.Warn("a child ended, and is started again",
			"child", e.spec.Name, "why", end.why, "after", backoff)
		e.set(ladulasv1.ChildState_CHILD_RESTARTING,
			fmt.Sprintf("%s; starting again in %s", end.why, backoff))

		held = s.wait(ctx, e, backoff, false)
		backoff = min(backoff*2, s.opts.MaxBackoff)
	}
}

// wait waits for d, an action or ctx, and says whether the child is to be
// held stopped. d of zero waits for an action alone.
func (s *Supervisor) wait(ctx context.Context, e *entry, d time.Duration, held bool) bool {
	var timer <-chan time.Time

	if d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()

		timer = t.C
	}

	select {
	case <-ctx.Done():
		return held
	case <-timer:
		return held
	case a := <-e.actions:
		return a == ladulasv1.ChildAction_CHILD_ACTION_STOP
	}
}

// ending is why a child's process ended.
type ending struct {
	// why is the exit, or what the supervisor did, for status and the log.
	why string
	// blocked is the reason a person has to act, when restarting cannot
	// fix it.
	blocked string
	// action is a person's request that ended it.
	action ladulasv1.ChildAction
}

// runOnce starts the child and stays with it until it ends.
func (s *Supervisor) runOnce(ctx context.Context, e *entry) ending {
	log := s.opts.Logger.With("child", e.spec.Name)

	e.set(ladulasv1.ChildState_CHILD_STARTING, "")

	env := ChildEnv(s.opts.Environ, e.spec.Env...)

	proc, err := s.opts.Launch(ctx, e.spec, env)
	if err != nil {
		return ending{why: fmt.Sprintf("could not start: %v", err)}
	}

	e.update(func(st *ladulasv1.ChildStatus) {
		st.Pid = int32(proc.Pid) //nolint:gosec // a pid fits.
	})

	log.Info("started a child", "pid", proc.Pid)

	ring := &lineRing{max: 20}
	handler, closeLogs := s.opts.Logs(e.spec, proc.Pid)
	logsDone := make(chan struct{})

	go func() {
		defer close(logsDone)
		defer closeLogs()

		forward(proc.Err, handler, ring)
	}()

	exit := &exitWatch{done: make(chan struct{})}

	go func() {
		exit.status = proc.Wait()
		close(exit.done)
	}()

	var end watched

	ch, err := Open(proc.Out, proc.In, true, log)
	if err != nil {
		end = watched{why: fmt.Sprintf("could not open the channel: %v", err)}
	} else {
		end = s.serve(ctx, e, ch, proc, exit, log)
	}

	if !end.exited {
		select {
		case <-exit.done:
		case <-time.After(s.opts.StopTimeout):
			log.Warn("a child did not stop when asked, and is killed", "after", s.opts.StopTimeout)

			proc.Kill()
			<-exit.done
		}
	}

	if ch != nil {
		_ = ch.Close()
	}

	// The log ends with the process; a grandchild holding standard error
	// open is not waited for. Either way the read end is closed here, which
	// ends a copy that is still waiting: left open, every restart would
	// keep a descriptor and a goroutine for as long as the grandchild
	// lived, or until the collector got round to the descriptor.
	select {
	case <-logsDone:
	case <-time.After(s.opts.StopTimeout):
	}

	_ = proc.Err.Close()

	out := ending{why: end.why, blocked: end.blocked, action: end.action}

	if out.why == "" || end.exited {
		out.why = exitWords(exit.status)
	}

	if exit.status == ExitBlocked && out.blocked == "" {
		out.blocked = blockedFromExit(e.snapshot(), ring.last())
	}

	if last := ring.last(); last != "" && out.blocked == "" {
		out.why += ": " + last
	}

	return out
}

// exitWatch is a process's exit, once it has happened.
type exitWatch struct {
	done   chan struct{}
	status int
}

// serve serves the child's calls and watches it until it ends, and asks it
// to stop when anything but its own exit ended it.
func (s *Supervisor) serve(
	ctx context.Context, e *entry, ch *Channel, proc *Process, exit *exitWatch, log *slog.Logger,
) watched {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	caller, _ := peercred.ProcessOf(int32(proc.Pid)) //nolint:gosec // a pid fits.

	go func() {
		err := ch.Serve(runCtx, TagCalls, e.spec.Handler, func(ctx context.Context) context.Context {
			return localapi.WithPeerProcess(ctx, caller)
		})
		if err != nil {
			log.Warn("serving a child's calls stopped", "err", err)
		}
	}()

	supervise := ch.Transport(TagSupervise)
	defer supervise.CloseIdleConnections()

	client := ladulasv1connect.NewChildServiceClient(
		&http.Client{Transport: supervise}, "http://child.ladulas.local")

	end := s.watch(runCtx, e, client, ch.Transport(TagCalls), exit)

	e.link(nil)

	if end.exited {
		return end
	}

	sctx, scancel := context.WithTimeout(context.Background(), 2*time.Second)
	_, err := client.Shutdown(sctx, connect.NewRequest(&ladulasv1.ShutdownRequest{}))

	scancel()

	if err != nil {
		log.Debug("a child did not take its shutdown", "err", err)
	}

	return end
}

func blockedFromExit(st *ladulasv1.ChildStatus, last string) string {
	if st.GetState() == ladulasv1.ChildState_CHILD_BLOCKED && st.GetReason() != "" {
		return st.GetReason()
	}

	if last != "" {
		return last
	}

	return "it stopped on a state restarting cannot fix (exit status 3)"
}

// watched is how watch saw a child end.
type watched struct {
	why     string
	blocked string
	action  ladulasv1.ChildAction
	exited  bool
}

// watch is a running child: its hello, its health, its heartbeat, its exit
// and what a person asks of it.
func (s *Supervisor) watch(
	ctx context.Context, e *entry, client ladulasv1connect.ChildServiceClient,
	calls *http.Transport, exit *exitWatch,
) watched {
	type helloResult struct {
		msg *ladulasv1.HelloResponse
		err error
	}

	hello := make(chan helloResult, 1)

	go func() {
		hctx, cancel := context.WithTimeout(ctx, s.opts.HelloTimeout)
		defer cancel()

		resp, err := client.Hello(hctx, connect.NewRequest(&ladulasv1.HelloRequest{Version: s.opts.Version}))
		if err != nil {
			hello <- helloResult{err: err}

			return
		}

		hello <- helloResult{msg: resp.Msg}
	}()

	select {
	case h := <-hello:
		if h.err != nil {
			// A child that ended before it could answer is an exit, and
			// its status says more than the channel's end does.
			select {
			case <-exit.done:
				return watched{exited: true}
			case <-time.After(time.Second):
			}

			return watched{why: fmt.Sprintf("did not answer its hello: %v", h.err)}
		}

		if h.msg.GetVersion() != s.opts.Version || h.msg.GetName() != e.spec.Name {
			return watched{blocked: fmt.Sprintf(
				"it is %s %s, and ladulasd is %s: restart ladulas.service to run one build",
				h.msg.GetName(), h.msg.GetVersion(), s.opts.Version)}
		}
	case <-exit.done:
		return watched{exited: true}
	case a := <-e.actions:
		return watched{why: "asked to " + actionWord(a), action: a}
	case <-ctx.Done():
		return watched{}
	}

	e.link(calls)

	health := make(chan *ladulasv1.ChildHealth)

	go func() {
		stream, err := client.WatchHealth(ctx, connect.NewRequest(&ladulasv1.WatchHealthRequest{}))
		if err != nil {
			return
		}

		defer func() {
			_ = stream.Close()
		}()

		for stream.Receive() {
			select {
			case health <- stream.Msg().GetHealth():
			case <-ctx.Done():
				return
			}
		}
	}()

	type beat struct {
		health *ladulasv1.ChildHealth
		err    error
	}

	beats := make(chan beat, 1)
	ticker := time.NewTicker(s.opts.Heartbeat)

	defer ticker.Stop()

	lastBeat := time.Now()
	inFlight := false

	for {
		select {
		case h := <-health:
			if h.GetState() == ladulasv1.ChildState_CHILD_BLOCKED {
				return watched{why: "blocked", blocked: h.GetReason()}
			}

			e.set(h.GetState(), h.GetReason())
		case <-ticker.C:
			if since := time.Since(lastBeat); since > s.opts.HeartbeatTimeout {
				return watched{why: fmt.Sprintf("stopped answering its heartbeat for %s",
					since.Round(time.Second))}
			}

			if inFlight {
				continue
			}

			inFlight = true

			go func() {
				bctx, cancel := context.WithTimeout(ctx, s.opts.HeartbeatTimeout)
				defer cancel()

				resp, err := client.Heartbeat(bctx, connect.NewRequest(&ladulasv1.HeartbeatRequest{}))
				if err != nil {
					beats <- beat{err: err}

					return
				}

				beats <- beat{health: resp.Msg.GetHealth()}
			}()
		case b := <-beats:
			inFlight = false

			if b.err != nil {
				continue
			}

			lastBeat = time.Now()

			if b.health.GetState() == ladulasv1.ChildState_CHILD_BLOCKED {
				return watched{why: "blocked", blocked: b.health.GetReason()}
			}
		case <-exit.done:
			return watched{exited: true}
		case a := <-e.actions:
			return watched{why: "asked to " + actionWord(a), action: a}
		case <-ctx.Done():
			return watched{why: "the daemon is stopping"}
		}
	}
}

func exitWords(status int) string {
	switch status {
	case -1:
		return "killed by a signal"
	case 0:
		return "exited"
	default:
		return fmt.Sprintf("exited with status %d", status)
	}
}

func actionWord(a ladulasv1.ChildAction) string {
	switch a {
	case ladulasv1.ChildAction_CHILD_ACTION_STOP:
		return "stop"
	case ladulasv1.ChildAction_CHILD_ACTION_START:
		return "restart"
	case ladulasv1.ChildAction_CHILD_ACTION_UNSPECIFIED:
	}

	return "act"
}
