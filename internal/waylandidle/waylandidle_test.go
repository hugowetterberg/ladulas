package waylandidle

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// There is no compositor on a build machine, so these tests drive watchConn
// over a net.Pipe against a fake that speaks the same wire format. The fake
// decodes with the package's own decoder; what keeps that honest is that the
// byte layout of every request it checks is spelled out here, argument by
// argument, rather than compared against the client's encoder.

type fakeCompositor struct {
	t    *testing.T
	conn net.Conn
}

type request struct {
	object uint32
	opcode uint16
	body   []byte
}

func (f *fakeCompositor) read() request {
	f.t.Helper()

	sender, opcode, body, err := readEvent(f.conn)
	if err != nil {
		f.t.Fatalf("read request: %v", err)
	}

	return request{object: sender, opcode: opcode, body: body}
}

func (f *fakeCompositor) expect(object uint32, opcode uint16) *decoder {
	f.t.Helper()

	req := f.read()
	if req.object != object || req.opcode != opcode {
		f.t.Fatalf("got request %d/%d, want %d/%d",
			req.object, req.opcode, object, opcode)
	}

	return &decoder{buf: req.body}
}

func (f *fakeCompositor) send(msg *message) {
	f.t.Helper()

	err := msg.send(f.conn)
	if err != nil {
		f.t.Fatalf("send event: %v", err)
	}
}

// handshake answers the registry request with the given globals, keyed by
// name, each at version 1, and completes the sync.
func (f *fakeCompositor) handshake(globals map[uint32]string) {
	f.t.Helper()

	versions := make(map[uint32]uint32, len(globals))
	for name := range globals {
		versions[name] = 1
	}

	f.handshakeVersions(globals, versions)
}

// handshakeVersions is handshake with each global at the version given.
func (f *fakeCompositor) handshakeVersions(globals map[uint32]string, versions map[uint32]uint32) {
	f.t.Helper()

	if got := f.expect(idDisplay, displayGetRegistry).uint32(); got != idRegistry {
		f.t.Fatalf("registry id %d, want %d", got, idRegistry)
	}

	if got := f.expect(idDisplay, displaySync).uint32(); got != idSync {
		f.t.Fatalf("sync callback id %d, want %d", got, idSync)
	}

	var msg message

	for name, iface := range globals {
		msg.request(idRegistry, registryGlobal).
			uint32(name).string(iface).uint32(versions[name])
	}

	// An event for an object the client never asked about, which it
	// has to skip by size.
	msg.request(99, 3).string("noise").uint32(7)
	msg.request(idSync, callbackDone).uint32(1)

	f.send(&msg)
}

func (f *fakeCompositor) expectBind(name uint32, iface string, id uint32) {
	f.t.Helper()

	f.expectBindVersion(name, iface, 1, id)
}

func (f *fakeCompositor) expectBindVersion(name uint32, iface string, version, id uint32) {
	f.t.Helper()

	d := f.expect(idRegistry, registryBind)

	gotName := d.uint32()
	gotIface := d.string()
	gotVersion := d.uint32()
	gotID := d.uint32()

	if d.err != nil {
		f.t.Fatalf("decode bind: %v", d.err)
	}

	if gotName != name || gotIface != iface || gotVersion != version || gotID != id {
		f.t.Fatalf("bind(%d, %q v%d, id %d), want bind(%d, %q v%d, id %d)",
			gotName, gotIface, gotVersion, gotID, name, iface, version, id)
	}
}

type result struct {
	mu     sync.Mutex
	events []bool
	seen   chan struct{}
}

func newResult() *result {
	return &result{seen: make(chan struct{}, 16)}
}

func (r *result) record(idle bool) {
	r.mu.Lock()
	r.events = append(r.events, idle)
	r.mu.Unlock()

	r.seen <- struct{}{}
}

func (r *result) wait(t *testing.T, n int) []bool {
	t.Helper()

	for range n {
		select {
		case <-r.seen:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for fn")
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]bool(nil), r.events...)
}

func start(
	t *testing.T, ctx context.Context, timeout time.Duration, fn func(bool),
) (*fakeCompositor, <-chan error) {
	t.Helper()

	client, server := net.Pipe()

	t.Cleanup(func() {
		_ = server.Close()
	})

	done := make(chan error, 1)

	go func() {
		done <- watchConn(ctx, client, timeout, fn)
	}()

	return &fakeCompositor{t: t, conn: server}, done
}

func waitDone(t *testing.T, done <-chan error) error {
	t.Helper()

	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("watchConn did not return")

		return nil
	}
}

func TestIdleAndResume(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	res := newResult()
	fake, done := start(t, ctx, 90*time.Second, res.record)

	fake.handshake(map[uint32]string{
		7:  "wl_compositor",
		12: ifaceSeat,
		13: ifaceNotifier,
	})

	fake.expectBind(12, ifaceSeat, idSeat)
	fake.expectBind(13, ifaceNotifier, idNotifier)

	d := fake.expect(idNotifier, notifierGetIdleNotification)

	gotID := d.uint32()
	gotTimeout := d.uint32()
	gotSeat := d.uint32()

	if d.err != nil {
		t.Fatalf("decode get_idle_notification: %v", d.err)
	}

	if gotID != idNotification || gotTimeout != 90000 || gotSeat != idSeat {
		t.Fatalf("get_idle_notification(%d, %d ms, seat %d), want (%d, 90000 ms, seat %d)",
			gotID, gotTimeout, gotSeat, idNotification, idSeat)
	}

	var events message

	// wl_seat's capabilities, which the client ignores.
	events.request(idSeat, 0).uint32(3)
	events.request(idNotification, notificationIdled)
	events.request(idNotification, notificationResumed)

	fake.send(&events)

	got := res.wait(t, 2)
	if len(got) != 2 || !got[0] || got[1] {
		t.Fatalf("fn calls %v, want [true false]", got)
	}

	cancel()

	err := waitDone(t, done)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}

func TestNoNotifier(t *testing.T) {
	fake, done := start(t, t.Context(), time.Minute, func(bool) {
		t.Error("fn called without a notifier")
	})

	fake.handshake(map[uint32]string{1: "wl_compositor", 2: ifaceSeat})

	err := waitDone(t, done)
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("got %v, want ErrUnsupported", err)
	}
}

func TestCompositorError(t *testing.T) {
	fake, done := start(t, t.Context(), time.Minute, func(bool) {
		t.Error("fn called after an error")
	})

	fake.expect(idDisplay, displayGetRegistry)
	fake.expect(idDisplay, displaySync)

	var msg message

	msg.request(idDisplay, displayError).
		uint32(idRegistry).uint32(1).string("invalid method")

	fake.send(&msg)

	err := waitDone(t, done)
	if err == nil || !strings.Contains(err.Error(), "invalid method") {
		t.Fatalf("got %v, want an error naming the compositor's message", err)
	}

	if errors.Is(err, ErrUnsupported) {
		t.Fatalf("a compositor error is not ErrUnsupported: %v", err)
	}
}

func TestCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())

	fake, done := start(t, ctx, time.Minute, func(bool) {
		t.Error("fn called without an event")
	})

	// Let the client get as far as waiting for the registry.
	fake.expect(idDisplay, displayGetRegistry)
	fake.expect(idDisplay, displaySync)

	cancel()

	err := waitDone(t, done)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}

func TestTimeoutMillisClamps(t *testing.T) {
	cases := map[time.Duration]uint32{
		-time.Second:            0,
		1500 * time.Millisecond: 1500,
		time.Duration(1 << 62):  1<<32 - 1,
	}

	for in, want := range cases {
		if got := timeoutMillis(in); got != want {
			t.Errorf("timeoutMillis(%v) = %d, want %d", in, got, want)
		}
	}
}

func TestSocketPath(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1000")

	t.Setenv("WAYLAND_DISPLAY", "")

	got, err := socketPath()
	if err != nil || got != "/run/user/1000/wayland-0" {
		t.Fatalf("default: got %q, %v", got, err)
	}

	t.Setenv("WAYLAND_DISPLAY", "/tmp/other")

	got, err = socketPath()
	if err != nil || got != "/tmp/other" {
		t.Fatalf("absolute: got %q, %v", got, err)
	}

	t.Setenv("WAYLAND_DISPLAY", "wayland-1")
	t.Setenv("XDG_RUNTIME_DIR", "")

	_, err = socketPath()
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("no runtime dir: got %v, want ErrUnsupported", err)
	}
}

// A compositor that offers version 2 is asked for the input idle notification,
// which goes by input alone: a window taking focus is not a person coming
// back, and the approval prompt is a window that takes focus.
func TestInputIdleWhereOffered(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	res := newResult()
	fake, done := start(t, ctx, 90*time.Second, res.record)

	fake.handshakeVersions(
		map[uint32]string{12: ifaceSeat, 13: ifaceNotifier},
		map[uint32]uint32{12: 9, 13: 2},
	)

	fake.expectBind(12, ifaceSeat, idSeat)
	fake.expectBindVersion(13, ifaceNotifier, 2, idNotifier)

	d := fake.expect(idNotifier, notifierGetInputIdleNotification)

	gotID := d.uint32()
	gotTimeout := d.uint32()
	gotSeat := d.uint32()

	if d.err != nil {
		t.Fatalf("decode get_input_idle_notification: %v", d.err)
	}

	if gotID != idNotification || gotTimeout != 90000 || gotSeat != idSeat {
		t.Fatalf("get_input_idle_notification(%d, %d ms, seat %d), want (%d, 90000 ms, seat %d)",
			gotID, gotTimeout, gotSeat, idNotification, idSeat)
	}

	var events message

	events.request(idNotification, notificationIdled)
	fake.send(&events)

	if got := res.wait(t, 1); len(got) != 1 || !got[0] {
		t.Fatalf("fn calls %v, want [true]", got)
	}

	cancel()

	if err := waitDone(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}
