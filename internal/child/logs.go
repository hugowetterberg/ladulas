package child

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/logging"
)

// A child's log is JSON lines on its standard error (NewChildLogger), and
// ladulasd hands each line to a slog handler of its own: under systemd, the
// journal's native protocol under the child's own SYSLOG_IDENTIFIER and pid,
// so that `journalctl --user -t ladulas-sync` still finds sync and
// `journalctl --user -u ladulas` finds everything; otherwise its own logger,
// with the child's name on every line. A line that is not the child's
// logger's — a panic, the runtime's own complaint — is copied as it stands,
// as a warning.

// NewChildLogger is the logger a child writes its log with: JSON lines on
// w, which ladulasd reads.
func NewChildLogger(w io.Writer, level slog.Leveler) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level}))
}

// LogSink is where a child's log lines go: a handler for one process, and
// what to close when it has ended.
type LogSink func(spec Spec, pid int) (slog.Handler, func())

// DefaultLogSink is the journal when ladulasd's own standard error is the
// journal, and log otherwise.
func DefaultLogSink(log *slog.Logger) LogSink {
	journal := logging.StderrIsJournal()

	return func(spec Spec, pid int) (slog.Handler, func()) {
		if journal {
			h, err := logging.NewJournalHandler(logging.JournalOptions{
				Identifier: spec.Identifier,
				PID:        pid,
				// The child filtered by its own level already.
				Level: slog.LevelDebug,
			})
			if err == nil {
				return h, func() {
					_ = h.Close()
				}
			}

			log.Warn("could not reach the journal for a child's log", "child", spec.Name, "err", err)
		}

		return log.Handler().WithAttrs([]slog.Attr{
			slog.String("child", spec.Name), slog.Int("pid", pid),
		}), func() {}
	}
}

// forward copies r's lines to h until r ends, keeping the last few in ring.
func forward(r io.Reader, h slog.Handler, ring *lineRing) {
	s := scanLines(r)

	for s.Scan() {
		line := s.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}

		rec := parseRecord(line)

		// What a child ended with is the last thing it complained about,
		// not the last thing it said.
		if rec.Level >= slog.LevelWarn {
			ring.add(rec.Message)
		}

		if h.Enabled(context.Background(), rec.Level) {
			_ = h.Handle(context.Background(), rec)
		}
	}
}

// parseRecord reads one line of slog's JSON handler back into a record,
// keeping the attributes in the order they were written.
func parseRecord(line string) slog.Record {
	plain := slog.NewRecord(time.Now(), slog.LevelWarn, line, 0)

	dec := json.NewDecoder(strings.NewReader(line))
	dec.UseNumber()

	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return plain
	}

	var (
		when  = time.Now()
		level = slog.LevelInfo
		msg   string
		found bool
		attrs []slog.Attr
	)

	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return plain
		}

		key, _ := keyTok.(string)

		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return plain
		}

		switch key {
		case slog.TimeKey:
			var s string
			if json.Unmarshal(raw, &s) == nil {
				if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
					when = t
				}
			}
		case slog.LevelKey:
			var s string
			if json.Unmarshal(raw, &s) == nil {
				_ = level.UnmarshalText([]byte(s))
			}
		case slog.MessageKey:
			found = json.Unmarshal(raw, &msg) == nil
		default:
			attrs = append(attrs, attrOf(key, raw))
		}
	}

	if !found {
		return plain
	}

	rec := slog.NewRecord(when, level, msg, 0)
	rec.AddAttrs(attrs...)

	return rec
}

// attrOf is a JSON value as an attribute: an object as a group, so that the
// journal's field names come out as the child's own handler would have
// written them.
func attrOf(key string, raw json.RawMessage) slog.Attr {
	trimmed := bytes.TrimSpace(raw)

	if len(trimmed) > 0 && trimmed[0] == '{' {
		var fields map[string]json.RawMessage
		if json.Unmarshal(trimmed, &fields) == nil {
			keys := make([]string, 0, len(fields))
			for k := range fields {
				keys = append(keys, k)
			}

			slices.Sort(keys)

			group := make([]any, 0, len(keys))
			for _, k := range keys {
				group = append(group, attrOf(k, fields[k]))
			}

			return slog.Group(key, group...)
		}
	}

	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()

	var v any
	if dec.Decode(&v) != nil {
		return slog.String(key, string(raw))
	}

	switch v := v.(type) {
	case string:
		return slog.String(key, v)
	case bool:
		return slog.Bool(key, v)
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return slog.Int64(key, n)
		}

		if f, err := v.Float64(); err == nil {
			return slog.Float64(key, f)
		}

		return slog.String(key, v.String())
	default:
		return slog.Any(key, v)
	}
}
