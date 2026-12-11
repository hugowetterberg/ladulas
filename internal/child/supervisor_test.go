package child_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"github.com/hugowetterberg/ladulas/internal/child"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
)

const testVersion = "test-1"

// echoChild serves a BrokerService whose PublishedCommands answers with
// the caller's word for it, and asks the parent's Status first, so that a
// call crosses the channel in both directions.
type echoChild struct {
	ladulasv1connect.UnimplementedBrokerServiceHandler

	parent ladulasv1connect.ControlServiceClient
}

func (e echoChild) PublishedCommands(
	ctx context.Context, _ *connect.Request[ladulasv1.PublishedCommandsRequest],
) (*connect.Response[ladulasv1.PublishedCommandsResponse], error) {
	st, err := e.parent.Status(ctx, connect.NewRequest(&ladulasv1.StatusRequest{}))
	if err != nil {
		return nil, err
	}

	return connect.NewResponse(&ladulasv1.PublishedCommandsResponse{
		Commands: []*ladulasv1.PublishedCommand{{Name: st.Msg.GetInstanceName()}},
	}), nil
}

// parentControl is the parent's side: a Status naming the process that
// asked.
type parentControl struct {
	ladulasv1connect.UnimplementedControlServiceHandler
}

func (parentControl) Status(
	ctx context.Context, _ *connect.Request[ladulasv1.StatusRequest],
) (*connect.Response[ladulasv1.StatusResponse], error) {
	name := "nobody"
	if p := localapi.PeerFrom(ctx); p != nil && p.GetPid() != 0 {
		name = "a process"
	}

	return connect.NewResponse(&ladulasv1.StatusResponse{InstanceName: name}), nil
}

func parentHandler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle(ladulasv1connect.NewControlServiceHandler(parentControl{}))

	return mux
}

// serveEcho is a child that serves echoChild and reports ready.
func serveEcho(ctx context.Context, link *child.Link, _ *slog.Logger) error {
	parent := ladulasv1connect.NewControlServiceClient(
		&http.Client{Transport: link.Transport()}, "http://ladulasd.local")

	mux := http.NewServeMux()
	mux.Handle(ladulasv1connect.NewBrokerServiceHandler(echoChild{parent: parent}))

	link.Report(ladulasv1.ChildState_CHILD_READY, "")

	return link.Serve(ctx, mux)
}

func fastOptions(launch child.Launcher) child.Options {
	return child.Options{
		Version: testVersion,
		Launch:  launch,
		Environ: []string{},
		Logger:  slog.New(slog.DiscardHandler),
		UnitActive: func(context.Context, string) bool {
			return false
		},
		UnitPoll:         50 * time.Millisecond,
		Heartbeat:        50 * time.Millisecond,
		HeartbeatTimeout: 300 * time.Millisecond,
		HelloTimeout:     2 * time.Second,
		StopTimeout:      2 * time.Second,
		MinBackoff:       20 * time.Millisecond,
		MaxBackoff:       100 * time.Millisecond,
		HealthyRun:       time.Hour,
	}
}

func start(t *testing.T, opts child.Options, specs ...child.Spec) *child.Supervisor {
	t.Helper()

	sup, err := child.New(opts, specs...)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)

		sup.Run(ctx)
	}()

	t.Cleanup(func() {
		cancel()

		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("the supervisor did not stop")
		}
	})

	return sup
}

func waitState(t *testing.T, sup *child.Supervisor, want ladulasv1.ChildState) *ladulasv1.ChildStatus {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for {
		st := sup.Status()[0]
		if st.GetState() == want {
			return st
		}

		if time.Now().After(deadline) {
			t.Fatalf("the child is %s (%s), want %s", st.GetState(), st.GetReason(), want)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

func spec() child.Spec {
	return child.Spec{Name: child.Broker, Identifier: "ladulas-broker", Handler: parentHandler()}
}

// TestCallsCrossTheChannel: a child up and ready is reached through the
// supervisor's transport, and its own call back to the parent arrives
// naming the child's process.
func TestCallsCrossTheChannel(t *testing.T) {
	sup := start(t, fastOptions(child.InProcess(testVersion, func(child.Spec) child.RunFunc {
		return serveEcho
	})), spec())

	waitState(t, sup, ladulasv1.ChildState_CHILD_READY)

	client := ladulasv1connect.NewBrokerServiceClient(
		&http.Client{Transport: sup.Transport(child.Broker)}, "http://broker.local")

	resp, err := client.PublishedCommands(t.Context(), connect.NewRequest(&ladulasv1.PublishedCommandsRequest{}))
	if err != nil {
		t.Fatal(err)
	}

	if got := resp.Msg.GetCommands()[0].GetName(); got != "a process" {
		t.Errorf("the parent saw the child's call as from %q", got)
	}
}

// TestACrashedChildIsStartedAgain: a child that ends is started again,
// and the count says so.
func TestACrashedChildIsStartedAgain(t *testing.T) {
	var runs atomic.Int32

	sup := start(t, fastOptions(child.InProcess(testVersion, func(child.Spec) child.RunFunc {
		return func(ctx context.Context, link *child.Link, log *slog.Logger) error {
			if runs.Add(1) < 3 {
				return errors.New("crashed")
			}

			return serveEcho(ctx, link, log)
		}
	})), spec())

	st := waitState(t, sup, ladulasv1.ChildState_CHILD_READY)

	if st.GetRestarts() != 2 {
		t.Errorf("restarts %d, want 2", st.GetRestarts())
	}

	if !strings.Contains(st.GetLastExit(), "status 1") {
		t.Errorf("last exit %q, want the crash", st.GetLastExit())
	}
}

// TestABlockedChildWaitsForAPerson: a child that reports a state
// restarting cannot fix is stopped and not started again, until somebody
// asks.
func TestABlockedChildWaitsForAPerson(t *testing.T) {
	var (
		runs  atomic.Int32
		fixed atomic.Bool
	)

	sup := start(t, fastOptions(child.InProcess(testVersion, func(child.Spec) child.RunFunc {
		return func(ctx context.Context, link *child.Link, log *slog.Logger) error {
			runs.Add(1)

			if !fixed.Load() {
				return link.Block(ctx, errors.New("needs migrating"), "run the migration")
			}

			return serveEcho(ctx, link, log)
		}
	})), spec())

	st := waitState(t, sup, ladulasv1.ChildState_CHILD_BLOCKED)
	if st.GetReason() != "run the migration" {
		t.Errorf("reason %q", st.GetReason())
	}

	time.Sleep(300 * time.Millisecond)

	if n := runs.Load(); n != 1 {
		t.Fatalf("a blocked child was started %d times", n)
	}

	client := ladulasv1connect.NewBrokerServiceClient(
		&http.Client{Transport: sup.Transport(child.Broker)}, "http://broker.local")

	_, err := client.PublishedCommands(t.Context(), connect.NewRequest(&ladulasv1.PublishedCommandsRequest{}))
	if err == nil || !strings.Contains(err.Error(), "run the migration") {
		t.Errorf("a call to a blocked child: %v", err)
	}

	fixed.Store(true)

	if _, err := sup.Control(child.Broker, ladulasv1.ChildAction_CHILD_ACTION_START); err != nil {
		t.Fatal(err)
	}

	waitState(t, sup, ladulasv1.ChildState_CHILD_READY)
}

// TestAHungChildIsKilledAndStartedAgain: a child whose channel stops
// moving misses its heartbeat, and is killed and started again.
func TestAHungChildIsKilledAndStartedAgain(t *testing.T) {
	var (
		mu     sync.Mutex
		stalls []*stallReader
	)

	inner := child.InProcess(testVersion, func(child.Spec) child.RunFunc {
		return serveEcho
	})

	launch := func(ctx context.Context, spec child.Spec, env []string) (*child.Process, error) {
		p, err := inner(ctx, spec, env)
		if err != nil {
			return nil, err
		}

		s := &stallReader{r: p.Out, release: make(chan struct{})}
		p.Out = s

		kill := p.Kill
		p.Kill = func() {
			s.unstall()
			kill()
		}

		mu.Lock()
		stalls = append(stalls, s)
		mu.Unlock()

		return p, nil
	}

	sup := start(t, fastOptions(launch), spec())

	waitState(t, sup, ladulasv1.ChildState_CHILD_READY)

	mu.Lock()
	stalls[0].stall()
	mu.Unlock()

	st := waitState(t, sup, ladulasv1.ChildState_CHILD_RESTARTING)
	if !strings.Contains(st.GetReason(), "heartbeat") {
		t.Errorf("restarting because %q, want the heartbeat", st.GetReason())
	}

	st = waitState(t, sup, ladulasv1.ChildState_CHILD_READY)
	if st.GetRestarts() != 1 {
		t.Errorf("restarts %d, want 1", st.GetRestarts())
	}
}

// stallReader is a child's standard output that can be made to stop
// delivering, which is what a hung child looks like from the parent.
type stallReader struct {
	r       io.ReadCloser
	stalled atomic.Bool
	release chan struct{}
	once    sync.Once
}

func (s *stallReader) stall() {
	s.stalled.Store(true)
}

func (s *stallReader) unstall() {
	s.once.Do(func() {
		close(s.release)
	})
}

func (s *stallReader) Read(p []byte) (int, error) {
	if s.stalled.Load() {
		<-s.release

		return 0, io.EOF
	}

	return s.r.Read(p) //nolint:wrapcheck // a test reader
}

func (s *stallReader) Close() error {
	s.unstall()

	return s.r.Close() //nolint:wrapcheck // a test reader
}

// TestAnOldUnitKeepsTheChildFromStarting: while the unit the child used to
// run as is active, the child is blocked and not started, and once it is
// not, the child starts by itself.
func TestAnOldUnitKeepsTheChildFromStarting(t *testing.T) {
	var (
		active atomic.Bool
		runs   atomic.Int32
	)

	active.Store(true)

	opts := fastOptions(child.InProcess(testVersion, func(child.Spec) child.RunFunc {
		return func(ctx context.Context, link *child.Link, log *slog.Logger) error {
			runs.Add(1)

			return serveEcho(ctx, link, log)
		}
	}))
	opts.UnitActive = func(_ context.Context, unit string) bool {
		return unit == "ladulas-broker.service" && active.Load()
	}

	sp := spec()
	sp.Unit = "ladulas-broker.service"

	sup := start(t, opts, sp)

	st := waitState(t, sup, ladulasv1.ChildState_CHILD_BLOCKED)
	if !strings.Contains(st.GetReason(), "systemctl --user disable --now ladulas-broker.service") {
		t.Errorf("the refusal says %q", st.GetReason())
	}

	time.Sleep(200 * time.Millisecond)

	if runs.Load() != 0 {
		t.Fatal("the child started beside its old unit")
	}

	active.Store(false)

	waitState(t, sup, ladulasv1.ChildState_CHILD_READY)
}

// TestAVersionMismatchIsBlocked: a child that is not the parent's build is
// refused, and not started again.
func TestAVersionMismatchIsBlocked(t *testing.T) {
	sup := start(t, fastOptions(child.InProcess("other", func(child.Spec) child.RunFunc {
		return serveEcho
	})), spec())

	st := waitState(t, sup, ladulasv1.ChildState_CHILD_BLOCKED)
	if !strings.Contains(st.GetReason(), "restart ladulas.service") {
		t.Errorf("reason %q", st.GetReason())
	}
}

// TestStopHoldsAChild: a child stopped by hand stays stopped until it is
// started.
func TestStopHoldsAChild(t *testing.T) {
	sup := start(t, fastOptions(child.InProcess(testVersion, func(child.Spec) child.RunFunc {
		return serveEcho
	})), spec())

	waitState(t, sup, ladulasv1.ChildState_CHILD_READY)

	if _, err := sup.Control(child.Broker, ladulasv1.ChildAction_CHILD_ACTION_STOP); err != nil {
		t.Fatal(err)
	}

	waitState(t, sup, ladulasv1.ChildState_CHILD_STOPPED)

	time.Sleep(200 * time.Millisecond)

	if st := sup.Status()[0]; st.GetState() != ladulasv1.ChildState_CHILD_STOPPED {
		t.Fatalf("a stopped child is %s", st.GetState())
	}

	if _, err := sup.Control(child.Broker, ladulasv1.ChildAction_CHILD_ACTION_START); err != nil {
		t.Fatal(err)
	}

	waitState(t, sup, ladulasv1.ChildState_CHILD_READY)

	if _, err := sup.Control("nobody", ladulasv1.ChildAction_CHILD_ACTION_START); !errors.Is(err, child.ErrUnknownChild) {
		t.Errorf("an unknown child: %v", err)
	}
}

// TestLogLinesKeepTheirFields: a child's JSON log line reaches the parent's
// handler as a record with its level, message and attributes.
func TestLogLinesKeepTheirFields(t *testing.T) {
	var got []slog.Record

	var mu sync.Mutex

	opts := fastOptions(child.InProcess(testVersion, func(child.Spec) child.RunFunc {
		return func(ctx context.Context, link *child.Link, log *slog.Logger) error {
			log.Warn("disk is full", "folder", "Projects", slog.Group("scan", "files", 3))

			return serveEcho(ctx, link, log)
		}
	}))
	opts.Logs = func(child.Spec, int) (slog.Handler, func()) {
		return recordHandler{fn: func(r slog.Record) {
			mu.Lock()
			got = append(got, r)
			mu.Unlock()
		}}, func() {}
	}

	sup := start(t, opts, spec())

	waitState(t, sup, ladulasv1.ChildState_CHILD_READY)

	mu.Lock()
	defer mu.Unlock()

	var found bool

	for _, r := range got {
		if r.Message != "disk is full" {
			continue
		}

		found = true

		if r.Level != slog.LevelWarn {
			t.Errorf("level %s", r.Level)
		}

		attrs := map[string]string{}

		r.Attrs(func(a slog.Attr) bool {
			attrs[a.Key] = a.Value.String()

			return true
		})

		if attrs["folder"] != "Projects" || !strings.Contains(attrs["scan"], "files=3") {
			t.Errorf("attributes %v", attrs)
		}
	}

	if !found {
		t.Errorf("the line never arrived: %v", got)
	}
}

type recordHandler struct {
	fn func(slog.Record)
}

func (h recordHandler) Enabled(context.Context, slog.Level) bool {
	return true
}

func (h recordHandler) Handle(_ context.Context, r slog.Record) error {
	h.fn(r)

	return nil
}

func (h recordHandler) WithAttrs([]slog.Attr) slog.Handler {
	return h
}

func (h recordHandler) WithGroup(string) slog.Handler {
	return h
}

// TestChildEnv: a child inherits the environment less systemd's handles on
// the parent, with its own additions winning.
func TestChildEnv(t *testing.T) {
	env := child.ChildEnv([]string{
		"HOME=/home/op", "NOTIFY_SOCKET=/run/notify", "LADULAS_SOCK=/old", "JOURNAL_STREAM=1:2",
	}, "LADULAS_SOCK=/new")

	want := []string{"HOME=/home/op", "LADULAS_SOCK=/new"}
	if strings.Join(env, " ") != strings.Join(want, " ") {
		t.Errorf("env %v, want %v", env, want)
	}
}

// TestALongLogLineDoesNotStopTheLog: a line longer than the parent will
// keep is cut short rather than ending the copy. A copy that ended would
// leave nobody reading the child's standard error, and the child's next
// log line would block it for good once the pipe filled, heartbeat and all
// still answering.
func TestALongLogLineDoesNotStopTheLog(t *testing.T) {
	var (
		mu  sync.Mutex
		got []slog.Record
	)

	opts := fastOptions(child.InProcess(testVersion, func(child.Spec) child.RunFunc {
		return func(ctx context.Context, link *child.Link, log *slog.Logger) error {
			log.Warn("a long one", "blob", strings.Repeat("x", 3<<20))
			log.Warn("after the long one")

			return serveEcho(ctx, link, log)
		}
	}))
	opts.Logs = func(child.Spec, int) (slog.Handler, func()) {
		return recordHandler{fn: func(r slog.Record) {
			mu.Lock()
			got = append(got, r)
			mu.Unlock()
		}}, func() {}
	}

	sup := start(t, opts, spec())

	waitState(t, sup, ladulasv1.ChildState_CHILD_READY)

	mu.Lock()
	defer mu.Unlock()

	var long, after bool

	for _, r := range got {
		switch {
		case r.Message == "after the long one":
			after = true
		case strings.Contains(r.Message, "a long one"):
			long = true

			if len(r.Message) > 2<<20 {
				t.Errorf("the long line was kept whole, %d bytes", len(r.Message))
			}
		}
	}

	if !long || !after {
		t.Errorf("long line seen %v, the line after it %v: %d records", long, after, len(got))
	}
}

// TestALineThatIsNotUTF8StillLeavesAStatus: whatever a child last wrote to
// standard error ends up in its status, which is a protobuf message, and a
// string field that is not UTF-8 does not marshal: kept as it came, one
// stray byte would take `ladulas status` down with it.
func TestALineThatIsNotUTF8StillLeavesAStatus(t *testing.T) {
	inner := child.InProcess(testVersion, func(child.Spec) child.RunFunc {
		return func(context.Context, *child.Link, *slog.Logger) error {
			return errors.New("boom")
		}
	})

	launch := func(ctx context.Context, spec child.Spec, env []string) (*child.Process, error) {
		proc, err := inner(ctx, spec, env)
		if err != nil {
			return nil, err
		}

		proc.Err = io.NopCloser(io.MultiReader(proc.Err, strings.NewReader("bad \xff\xfe byte\n")))

		return proc, nil
	}

	sup := start(t, fastOptions(launch), spec())

	deadline := time.Now().Add(10 * time.Second)

	for {
		st := sup.Status()[0]
		if strings.Contains(st.GetLastExit(), "bad") {
			if _, err := proto.Marshal(st); err != nil {
				t.Fatalf("the status does not marshal: %v", err)
			}

			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("the line never reached the status: %q", st.GetLastExit())
		}

		time.Sleep(10 * time.Millisecond)
	}
}

// closeRecorder is a child's standard error that says whether it was
// closed.
type closeRecorder struct {
	io.ReadCloser

	closed *atomic.Bool
}

func (c closeRecorder) Close() error {
	c.closed.Store(true)

	return c.ReadCloser.Close()
}

// TestAnEndedChildsLogIsClosed: the read end of a child's standard error
// is closed when the child has ended, so that a child started again and
// again does not leave a descriptor behind each time.
func TestAnEndedChildsLogIsClosed(t *testing.T) {
	var closed atomic.Bool

	inner := child.InProcess(testVersion, func(child.Spec) child.RunFunc {
		return func(context.Context, *child.Link, *slog.Logger) error {
			return errors.New("boom")
		}
	})

	var first atomic.Bool

	launch := func(ctx context.Context, spec child.Spec, env []string) (*child.Process, error) {
		proc, err := inner(ctx, spec, env)
		if err != nil {
			return nil, err
		}

		if first.CompareAndSwap(false, true) {
			proc.Err = closeRecorder{ReadCloser: proc.Err, closed: &closed}
		}

		return proc, nil
	}

	sup := start(t, fastOptions(launch), spec())

	deadline := time.Now().Add(10 * time.Second)

	for sup.Status()[0].GetRestarts() < 1 {
		if time.Now().After(deadline) {
			t.Fatal("the child was never started again")
		}

		time.Sleep(10 * time.Millisecond)
	}

	if !closed.Load() {
		t.Error("the first child's standard error was left open")
	}
}

// TestControlNeverWaits: asking a child to stop or start returns at once,
// however many ask together, the newest request winning. Two that drained
// the request slot together and both put theirs in it left the second
// waiting until the supervisor next looked, which it does not do while it
// stops a child, nor at all once the daemon is stopping.
func TestControlNeverWaits(t *testing.T) {
	sup, err := child.New(fastOptions(child.InProcess(testVersion, func(child.Spec) child.RunFunc {
		return serveEcho
	})), spec())
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup

	for i := range 64 {
		wg.Go(func() {
			action := ladulasv1.ChildAction_CHILD_ACTION_STOP
			if i%2 == 0 {
				action = ladulasv1.ChildAction_CHILD_ACTION_START
			}

			if _, err := sup.Control(child.Broker, action); err != nil {
				t.Error(err)
			}
		})
	}

	done := make(chan struct{})

	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a request to a child that nobody was reading is still waiting")
	}
}
