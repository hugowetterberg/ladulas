// Package logging sets up ladulas-sync's slog logger.
//
// Under systemd the daemon logs to journald over the native protocol, with
// attributes as structured fields. Elsewhere it logs text (or JSON) to
// stderr.
package logging

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// Format selects where and how log records are written.
type Format string

const (
	// FormatAuto uses the journal when stderr is connected to it (systemd
	// sets JOURNAL_STREAM for that), and text otherwise.
	FormatAuto    Format = "auto"
	FormatJournal Format = "journal"
	FormatText    Format = "text"
	FormatJSON    Format = "json"
)

// Options controls New.
type Options struct {
	Format Format
	Level  slog.Level
	// Stderr is the destination for text and JSON. Defaults to os.Stderr.
	Stderr io.Writer
	// JournalSocket overrides the journald socket path.
	JournalSocket string
}

// ParseLevel parses debug, info, warn or error.
func ParseLevel(s string) (slog.Level, error) {
	var l slog.Level

	err := l.UnmarshalText([]byte(s))
	if err != nil {
		return 0, fmt.Errorf("invalid log level %q: %w", s, err)
	}

	return l, nil
}

// New creates the logger. The returned close function releases the journal
// socket, if one was opened.
func New(opts Options) (*slog.Logger, func() error, error) {
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}

	noop := func() error { return nil }

	format := opts.Format
	if format == "" || format == FormatAuto {
		format = FormatText

		if StderrIsJournal() {
			format = FormatJournal
		}
	}

	switch format {
	case FormatJournal:
		h, err := NewJournalHandler(JournalOptions{
			Socket: opts.JournalSocket,
			Level:  opts.Level,
		})
		if err != nil {
			if opts.Format == FormatJournal {
				return nil, nil, err
			}

			// Auto-detected the journal but cannot reach its native
			// socket: stderr still ends up there.
			return slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{
				Level: opts.Level,
			})), noop, nil
		}

		return slog.New(h), h.Close, nil
	case FormatText:
		return slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{
			Level: opts.Level,
		})), noop, nil
	case FormatJSON:
		return slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{
			Level: opts.Level,
		})), noop, nil
	case FormatAuto:
		// Resolved to one of the formats above before the switch.
	}

	return nil, nil, fmt.Errorf("unknown log format %q", opts.Format)
}

// StderrIsJournal reports whether stderr is the journal stream systemd
// connected it to, as advertised in JOURNAL_STREAM ("device:inode").
func StderrIsJournal() bool {
	return fdIsJournalStream(int(os.Stderr.Fd()), os.Getenv("JOURNAL_STREAM"))
}

func fdIsJournalStream(fd int, journalStream string) bool {
	dev, ino, ok := strings.Cut(journalStream, ":")
	if !ok {
		return false
	}

	wantDev, err1 := strconv.ParseUint(dev, 10, 64)
	wantIno, err2 := strconv.ParseUint(ino, 10, 64)

	if err := errors.Join(err1, err2); err != nil {
		return false
	}

	var st syscall.Stat_t

	err := syscall.Fstat(fd, &st)
	if err != nil {
		return false
	}

	return uint64(st.Dev) == wantDev && uint64(st.Ino) == wantIno //nolint:unconvert // Not uint64 on every platform.
}
