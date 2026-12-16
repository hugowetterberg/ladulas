// Package waylandidle tells whether the person at a Wayland desktop is idle,
// so that the daemon can choose between asking here and pushing to a phone.
//
// It speaks the staging protocol ext-idle-notify-v1, which is what hypridle
// uses and what Hyprland, sway, KDE and GNOME all offer, and it speaks it over
// a hand-rolled Wayland wire client rather than a library. The protocol needed
// is five requests and a handful of events, and the alternatives are cgo
// against libwayland-client — which would make every build of the front end
// need its headers — or a third-party module for a few hundred lines of
// framing. Nothing here understands more of Wayland than it has to: events
// for objects it did not ask about are skipped by their declared size.
package waylandidle

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"time"
)

// ErrUnsupported is wrapped by the error Watch returns when there is no
// Wayland display to talk to, or the compositor does not offer idle
// notifications. The caller treats that as "idleness is unknown" rather than
// as a fault, which is why it is distinguishable from a broken connection.
var ErrUnsupported = errors.New("waylandidle: idle notification is not available")

// Watch connects to the compositor named by WAYLAND_DISPLAY (absolute path, or
// relative to XDG_RUNTIME_DIR; default "wayland-0"), asks for an idle
// notification with the given timeout on the first wl_seat, and calls
// fn(true) when the person has been idle that long and fn(false) when they
// resume. It blocks until ctx is done or the connection fails. ErrUnsupported
// (wrapped) when there is no Wayland display or the compositor does not offer
// ext_idle_notifier_v1.
//
// Until the first event the person is taken as active, and fn is not called:
// the compositor only reports changes, so a person who is active when Watch
// starts produces no event until they go idle.
func Watch(ctx context.Context, timeout time.Duration, fn func(idle bool)) error {
	path, err := socketPath()
	if err != nil {
		return err
	}

	var dialer net.Dialer

	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		// A socket that is not there is the ordinary state of an X11 or
		// console session, not a fault.
		return fmt.Errorf("connect to Wayland display %s: %w: %w",
			path, err, ErrUnsupported)
	}

	return watchConn(ctx, conn, timeout, fn)
}

// socketPath resolves the compositor socket the way libwayland-client does,
// short of WAYLAND_SOCKET, which hands over an inherited descriptor and is
// only set for clients a compositor launches itself.
func socketPath() (string, error) {
	display := os.Getenv("WAYLAND_DISPLAY")
	if display == "" {
		display = "wayland-0"
	}

	if filepath.IsAbs(display) {
		return display, nil
	}

	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir == "" {
		return "", fmt.Errorf(
			"resolve Wayland display %q: XDG_RUNTIME_DIR is not set: %w",
			display, ErrUnsupported)
	}

	return filepath.Join(runtimeDir, display), nil
}

// Object ids. The client allocates its own ids from 2 upwards and this client
// creates exactly these, in this order, so they are constants rather than a
// counter.
const (
	idDisplay      uint32 = 1
	idRegistry     uint32 = 2
	idSync         uint32 = 3
	idSeat         uint32 = 4
	idNotifier     uint32 = 5
	idNotification uint32 = 6
)

// Opcodes, named for the interface they belong to.
const (
	displaySync        uint16 = 0
	displayGetRegistry uint16 = 1
	displayError       uint16 = 0

	registryBind   uint16 = 0
	registryGlobal uint16 = 0

	callbackDone uint16 = 0

	notifierGetIdleNotification      uint16 = 1
	notifierGetInputIdleNotification uint16 = 2

	notificationIdled   uint16 = 0
	notificationResumed uint16 = 1
)

const (
	ifaceSeat     = "wl_seat"
	ifaceNotifier = "ext_idle_notifier_v1"
	headerSize    = 8
)

// watchConn runs the protocol over an already open connection, which it owns
// and closes. It is the seam the tests drive with a fake compositor.
func watchConn(
	ctx context.Context, conn io.ReadWriteCloser,
	timeout time.Duration, fn func(idle bool),
) error {
	// Closing the connection is the only way to interrupt a blocked read
	// on an arbitrary io.Reader, so cancellation is turned into a close.
	stop := context.AfterFunc(ctx, func() {
		_ = conn.Close()
	})

	err := run(conn, timeout, fn)

	if stop() {
		closeErr := conn.Close()
		if err == nil && closeErr != nil {
			err = fmt.Errorf("close Wayland connection: %w", closeErr)
		}
	}

	// Once ctx is done the read error is only the echo of our own close.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}

	return err
}

func run(conn io.ReadWriter, timeout time.Duration, fn func(idle bool)) error {
	var setup message

	setup.request(idDisplay, displayGetRegistry).uint32(idRegistry)
	setup.request(idDisplay, displaySync).uint32(idSync)

	err := setup.send(conn)
	if err != nil {
		return fmt.Errorf("request Wayland registry: %w", err)
	}

	var (
		seatName, notifierName uint32
		notifierVersion        uint32
		haveSeat, haveNotifier bool
	)

	for {
		sender, opcode, body, err := readEvent(conn)
		if err != nil {
			return err
		}

		switch {
		case sender == idDisplay && opcode == displayError:
			return compositorError(body)

		case sender == idRegistry && opcode == registryGlobal:
			name, iface, version, err := decodeGlobal(body)
			if err != nil {
				return err
			}

			switch {
			case iface == ifaceSeat && !haveSeat:
				seatName, haveSeat = name, true
			case iface == ifaceNotifier && !haveNotifier:
				notifierName, notifierVersion, haveNotifier = name, version, true
			}

		case sender == idSync && opcode == callbackDone:
			// Every global that existed when we asked has now been
			// announced.
			if !haveNotifier {
				return fmt.Errorf(
					"find %s among the compositor's globals: %w",
					ifaceNotifier, ErrUnsupported)
			}

			if !haveSeat {
				return fmt.Errorf(
					"find %s among the compositor's globals: %w",
					ifaceSeat, ErrUnsupported)
			}

			err := subscribe(conn, seatName, notifierName, notifierVersion, timeout)
			if err != nil {
				return err
			}

		case sender == idNotification && opcode == notificationIdled:
			fn(true)

		case sender == idNotification && opcode == notificationResumed:
			fn(false)
		}
	}
}

// subscribe binds the seat and the notifier and asks for the notification.
//
// Where the notifier is version 2 it asks for the input idle notification,
// which goes by input alone. The version 1 notification is what a screen
// locker wants: it also honours idle inhibitors, and on Hyprland a window
// taking focus counts as activity — so the approval prompt itself, mapped and
// focused on a locked desk, reported the person back at the screen within
// milliseconds of every request, and held the phone's push back for twenty
// seconds while nobody was there (found 2026-12-16 with a three-second
// timeout and a window opened and closed: two resumes under version 1, none
// under version 2). What is wanted here is whether a person is touching the
// machine, and input is exactly that. Version 1 is still asked for where it
// is all there is.
func subscribe(conn io.Writer, seatName, notifierName, notifierVersion uint32, timeout time.Duration) error {
	var msg message

	version, get := uint32(1), notifierGetIdleNotification
	if notifierVersion >= 2 {
		version, get = 2, notifierGetInputIdleNotification
	}

	msg.request(idRegistry, registryBind).
		uint32(seatName).string(ifaceSeat).uint32(1).uint32(idSeat)
	msg.request(idRegistry, registryBind).
		uint32(notifierName).string(ifaceNotifier).uint32(version).uint32(idNotifier)
	msg.request(idNotifier, get).
		uint32(idNotification).uint32(timeoutMillis(timeout)).uint32(idSeat)

	err := msg.send(conn)
	if err != nil {
		return fmt.Errorf("request idle notification: %w", err)
	}

	return nil
}

// timeoutMillis clamps the timeout into the protocol's uint32 of
// milliseconds rather than letting it wrap into a much shorter one.
func timeoutMillis(timeout time.Duration) uint32 {
	ms := timeout.Milliseconds()

	switch {
	case ms < 0:
		return 0
	case ms > math.MaxUint32:
		return math.MaxUint32
	default:
		return uint32(ms)
	}
}

func compositorError(body []byte) error {
	d := decoder{buf: body}

	object := d.uint32()
	code := d.uint32()
	text := d.string()

	if d.err != nil {
		return fmt.Errorf("decode compositor error: %w", d.err)
	}

	return fmt.Errorf("compositor reported error %d on object %d: %s",
		code, object, text)
}

func decodeGlobal(body []byte) (uint32, string, uint32, error) {
	d := decoder{buf: body}

	name := d.uint32()
	iface := d.string()
	version := d.uint32()

	if d.err != nil {
		return 0, "", 0, fmt.Errorf("decode registry global: %w", d.err)
	}

	return name, iface, version, nil
}

// readEvent reads one message. The header's size is all that is needed to
// skip an event this client has no use for, which is what lets it ignore
// wl_seat's capabilities and name and anything a compositor adds later.
func readEvent(r io.Reader) (uint32, uint16, []byte, error) {
	var header [headerSize]byte

	_, err := io.ReadFull(r, header[:])
	if err != nil {
		return 0, 0, nil, fmt.Errorf("read Wayland event: %w", err)
	}

	sender := binary.NativeEndian.Uint32(header[0:4])
	word := binary.NativeEndian.Uint32(header[4:8])
	size := int(word >> 16)
	opcode := uint16(word & 0xffff)

	if size < headerSize || size%4 != 0 {
		return 0, 0, nil, fmt.Errorf(
			"read Wayland event: object %d opcode %d declares size %d",
			sender, opcode, size)
	}

	body := make([]byte, size-headerSize)

	_, err = io.ReadFull(r, body)
	if err != nil {
		return 0, 0, nil, fmt.Errorf("read Wayland event body: %w", err)
	}

	return sender, opcode, body, nil
}

// message accumulates requests for one write. A request's size is only known
// once its arguments are in, so request patches the previous header before
// starting a new one, and send patches the last.
type message struct {
	buf   []byte
	start int
}

func (m *message) request(object uint32, opcode uint16) *message {
	m.finish()

	m.start = len(m.buf)
	m.buf = binary.NativeEndian.AppendUint32(m.buf, object)
	m.buf = binary.NativeEndian.AppendUint32(m.buf, uint32(opcode))

	return m
}

func (m *message) uint32(v uint32) *message {
	m.buf = binary.NativeEndian.AppendUint32(m.buf, v)

	return m
}

func (m *message) string(s string) *message {
	m.buf = binary.NativeEndian.AppendUint32(m.buf, uint32(len(s)+1))
	m.buf = append(m.buf, s...)
	m.buf = append(m.buf, 0)

	for len(m.buf)%4 != 0 {
		m.buf = append(m.buf, 0)
	}

	return m
}

func (m *message) finish() {
	if len(m.buf) == m.start {
		return
	}

	size := uint32(len(m.buf) - m.start)
	word := binary.NativeEndian.Uint32(m.buf[m.start+4:])

	binary.NativeEndian.PutUint32(m.buf[m.start+4:], size<<16|word&0xffff)
}

func (m *message) send(w io.Writer) error {
	m.finish()

	_, err := w.Write(m.buf)
	if err != nil {
		return fmt.Errorf("write Wayland request: %w", err)
	}

	return nil
}

// decoder reads arguments from an event body, remembering the first
// failure so that a sequence of reads needs one check at the end.
type decoder struct {
	buf []byte
	err error
}

var errShortEvent = errors.New("event is shorter than its arguments")

func (d *decoder) uint32() uint32 {
	if d.err != nil {
		return 0
	}

	if len(d.buf) < 4 {
		d.err = errShortEvent

		return 0
	}

	v := binary.NativeEndian.Uint32(d.buf)
	d.buf = d.buf[4:]

	return v
}

func (d *decoder) string() string {
	length := int(d.uint32())
	if d.err != nil || length == 0 {
		return ""
	}

	padded := (length + 3) &^ 3
	if len(d.buf) < padded {
		d.err = errShortEvent

		return ""
	}

	// The length counts the terminating NUL, which is not part of the
	// string.
	s := string(d.buf[:length-1])
	d.buf = d.buf[padded:]

	return s
}
