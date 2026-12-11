package logging

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// DefaultJournalSocket is where journald listens for native protocol
// datagrams.
const DefaultJournalSocket = "/run/systemd/journal/socket"

// JournalHandler is a slog.Handler that writes to journald over its native
// protocol, so that every attribute becomes a structured journal field that
// journalctl can filter on (journalctl LADULAS_SYNC_MIGRATION=...).
//
// Attribute keys are upper-cased, characters outside [A-Z0-9_] become '_',
// and groups are joined with '_'. Keys journald would reject (a leading
// underscore or digit) get an "F" prefix.
type JournalHandler struct {
	shared *journalConn
	opts   JournalOptions
	prefix string
	attrs  []byte
}

// JournalOptions controls a JournalHandler.
type JournalOptions struct {
	// Socket is the journald socket. Defaults to DefaultJournalSocket.
	Socket string
	// Identifier is SYSLOG_IDENTIFIER. Defaults to "ladulas-sync".
	Identifier string
	// Level is the minimum level logged. Defaults to Info.
	Level slog.Leveler
	// AddSource adds CODE_FILE, CODE_LINE and CODE_FUNC.
	AddSource bool
	// PID is SYSLOG_PID. Defaults to this process's: ladulasd sets it to a
	// child's when it copies the child's log to the journal (decision BO).
	PID int
}

type journalConn struct {
	mu   sync.Mutex
	addr *net.UnixAddr
	conn *net.UnixConn
}

// NewJournalHandler connects to journald. It fails if the socket is not
// there, which is how callers detect that journald is unavailable.
func NewJournalHandler(opts JournalOptions) (*JournalHandler, error) {
	if opts.Socket == "" {
		opts.Socket = DefaultJournalSocket
	}

	if opts.Identifier == "" {
		opts.Identifier = "ladulas-sync"
	}

	if opts.Level == nil {
		opts.Level = slog.LevelInfo
	}

	if opts.PID == 0 {
		opts.PID = os.Getpid()
	}

	_, err := os.Stat(opts.Socket)
	if err != nil {
		return nil, fmt.Errorf("journald socket: %w", err)
	}

	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Net: "unixgram"})
	if err != nil {
		return nil, fmt.Errorf("open datagram socket: %w", err)
	}

	return &JournalHandler{
		shared: &journalConn{
			addr: &net.UnixAddr{Name: opts.Socket, Net: "unixgram"},
			conn: conn,
		},
		opts: opts,
	}, nil
}

// Close releases the socket. Handlers derived with WithAttrs or WithGroup
// share it.
func (h *JournalHandler) Close() error {
	err := h.shared.conn.Close()
	if err != nil {
		return fmt.Errorf("close journal socket: %w", err)
	}

	return nil
}

// Enabled implements slog.Handler.
func (h *JournalHandler) Enabled(_ context.Context, l slog.Level) bool {
	return l >= h.opts.Level.Level()
}

// WithAttrs implements slog.Handler.
func (h *JournalHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	h2 := *h
	h2.attrs = bytes.Clone(h.attrs)

	for _, a := range attrs {
		h2.attrs = appendAttr(h2.attrs, h.prefix, a)
	}

	return &h2
}

// WithGroup implements slog.Handler.
func (h *JournalHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}

	h2 := *h
	h2.prefix = h.prefix + fieldName(name) + "_"

	return &h2
}

// Handle implements slog.Handler.
func (h *JournalHandler) Handle(_ context.Context, r slog.Record) error {
	var b []byte

	b = appendField(b, "MESSAGE", r.Message)
	b = appendField(b, "PRIORITY", strconv.Itoa(priority(r.Level)))
	b = appendField(b, "SYSLOG_IDENTIFIER", h.opts.Identifier)
	b = appendField(b, "SYSLOG_PID", strconv.Itoa(h.opts.PID))

	if h.opts.AddSource && r.PC != 0 {
		frames := runtime.CallersFrames([]uintptr{r.PC})
		f, _ := frames.Next()

		b = appendField(b, "CODE_FILE", f.File)
		b = appendField(b, "CODE_LINE", strconv.Itoa(f.Line))
		b = appendField(b, "CODE_FUNC", f.Function)
	}

	b = append(b, h.attrs...)

	r.Attrs(func(a slog.Attr) bool {
		b = appendAttr(b, h.prefix, a)

		return true
	})

	return h.shared.send(b)
}

func (c *journalConn) send(b []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	_, _, err := c.conn.WriteMsgUnix(b, nil, c.addr)
	if err == nil {
		return nil
	}

	if !errors.Is(err, syscall.EMSGSIZE) && !errors.Is(err, syscall.ENOBUFS) {
		return fmt.Errorf("write to journald: %w", err)
	}

	// Too large for a datagram: journald accepts the entry in a sealed
	// memfd passed as the only content of the datagram.
	fd, err := unix.MemfdCreate("ladulas-sync-journal", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return fmt.Errorf("create memfd for journald: %w", err)
	}

	f := os.NewFile(uintptr(fd), "ladulas-sync-journal")
	defer func() { _ = f.Close() }()

	_, err = f.Write(b)
	if err != nil {
		return fmt.Errorf("write memfd for journald: %w", err)
	}

	_, err = unix.FcntlInt(f.Fd(), unix.F_ADD_SEALS,
		unix.F_SEAL_SHRINK|unix.F_SEAL_GROW|unix.F_SEAL_WRITE|unix.F_SEAL_SEAL)
	if err != nil {
		return fmt.Errorf("seal memfd for journald: %w", err)
	}

	_, _, err = c.conn.WriteMsgUnix(nil, unix.UnixRights(int(f.Fd())), c.addr)
	if err != nil {
		return fmt.Errorf("pass memfd to journald: %w", err)
	}

	return nil
}

func priority(l slog.Level) int {
	switch {
	case l >= slog.LevelError:
		return 3 // err
	case l >= slog.LevelWarn:
		return 4 // warning
	case l >= slog.LevelInfo:
		return 6 // info
	default:
		return 7 // debug
	}
}

func appendAttr(b []byte, prefix string, a slog.Attr) []byte {
	a.Value = a.Value.Resolve()

	if a.Equal(slog.Attr{}) {
		return b
	}

	if a.Value.Kind() == slog.KindGroup {
		p := prefix
		if a.Key != "" {
			p += fieldName(a.Key) + "_"
		}

		for _, ga := range a.Value.Group() {
			b = appendAttr(b, p, ga)
		}

		return b
	}

	v := a.Value.String()

	switch a.Value.Kind() {
	case slog.KindTime:
		v = a.Value.Time().Format(time.RFC3339Nano)
	case slog.KindAny, slog.KindBool, slog.KindDuration, slog.KindFloat64, slog.KindInt64,
		slog.KindString, slog.KindUint64, slog.KindGroup, slog.KindLogValuer:
		// String renders these as they should be logged.
	}

	return appendField(b, prefix+fieldName(a.Key), v)
}

func fieldName(key string) string {
	var sb strings.Builder

	for _, r := range strings.ToUpper(key) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			sb.WriteRune(r)
		} else {
			sb.WriteByte('_')
		}
	}

	name := sb.String()
	if name == "" || name[0] == '_' || (name[0] >= '0' && name[0] <= '9') {
		name = "F" + name
	}

	return name
}

// appendField encodes one field in the native protocol: KEY=value for
// single-line values, and KEY, newline, little-endian 64-bit length, value
// for values containing a newline.
func appendField(b []byte, key, value string) []byte {
	b = append(b, key...)

	if !strings.Contains(value, "\n") {
		b = append(b, '=')
		b = append(b, value...)

		return append(b, '\n')
	}

	b = append(b, '\n')
	b = binary.LittleEndian.AppendUint64(b, uint64(len(value)))
	b = append(b, value...)

	return append(b, '\n')
}
