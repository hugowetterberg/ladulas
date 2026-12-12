package approval

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"sync"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/pkg/identity"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// AuditStore is where an AuditLog keeps its entries. The log fills in an
// entry's identifier and timestamp and calls its observers; the store only
// writes, and has written durably by the time Append returns.
//
// It is an interface so that the engine does not choose the format. The
// daemon keeps its log in SQLite (internal/auditdb, decision BP), and a phone
// linking this package is not to carry a database engine it does not use for
// the sake of a log it may keep some other way, which OpenAuditLog's JSONL
// file still is.
type AuditStore interface {
	// Append writes one entry, complete, and returns once it is on the disk.
	Append(entry *ladulasv1.AuditEntry) error
	// Close releases the store.
	Close() error
}

// AuditLog is the append-only audit log (§18): every request, decision,
// signature, grant and key transfer, in the order they happened, written to
// an AuditStore.
//
// Tamper evidence comes from the approver's signature over each decision,
// which cannot be forged without the identity key, and — in the daemon's
// SQLite store — from a hash chain over the entries (decision BP).
type AuditLog struct {
	path  string
	store AuditStore

	observers struct {
		sync.RWMutex
		fns []func(*ladulasv1.AuditEntry)
	}
}

// NewAuditLog is a log over store. The path is what Path reports, for the
// surfaces that say where the log is.
func NewAuditLog(store AuditStore, path string) *AuditLog {
	return &AuditLog{path: path, store: store}
}

// OpenAuditLog opens or creates a JSONL log: one protojson AuditEntry per
// line, flushed on every write. It is what the daemon kept until decision BP,
// and stays for whatever wants a log with no database under it.
func OpenAuditLog(path string) (*AuditLog, error) {
	file, err := os.OpenFile(path, //nolint:gosec // the path is configuration
		os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open audit log: %w", err)
	}

	return NewAuditLog(&jsonlStore{file: file}, path), nil
}

// Path returns where the log is kept.
func (l *AuditLog) Path() string {
	return l.path
}

// Observe adds a function that is called with every entry after it has been
// written.
//
// It exists so that counting what an instance does does not need a second seam
// in every subsystem that does something. Every request, decision, signature,
// grant and key transfer already passes through here on its way to the log —
// that is what the log is — so a metrics set built on this one hook is
// instrumented wherever the audit trail is, which is everywhere by
// construction.
//
// The function is called on the caller's goroutine, after the write, so an
// observer that blocks holds up whatever was being decided. Metrics do not
// block; anything that might should hand off to a goroutine of its own.
func (l *AuditLog) Observe(fn func(*ladulasv1.AuditEntry)) {
	if l == nil || fn == nil {
		return
	}

	l.observers.Lock()
	defer l.observers.Unlock()

	l.observers.fns = append(l.observers.fns, fn)
}

func (l *AuditLog) notify(entry *ladulasv1.AuditEntry) {
	l.observers.RLock()
	fns := l.observers.fns
	l.observers.RUnlock()

	for _, fn := range fns {
		fn(entry)
	}
}

// Append writes an entry, filling in the identifier and timestamp.
func (l *AuditLog) Append(entry *ladulasv1.AuditEntry) error {
	if l == nil {
		return nil
	}

	if entry.GetEntryId() == "" {
		entry.EntryId = identity.NewRequestID()
	}

	if entry.GetTimestamp() == nil {
		entry.Timestamp = timestamppb.Now()
	}

	if err := l.store.Append(entry); err != nil {
		return err
	}

	// After the write, and outside its lock: an observer counting entries has no
	// business standing between two of them.
	l.notify(entry)

	return nil
}

// Close closes the store.
func (l *AuditLog) Close() error {
	if l == nil {
		return nil
	}

	return l.store.Close()
}

// jsonlStore is the JSONL file OpenAuditLog writes.
type jsonlStore struct {
	mu   sync.Mutex
	file *os.File
}

func (s *jsonlStore) Append(entry *ladulasv1.AuditEntry) error {
	// A single line per entry, so the log stays greppable and tailable.
	body, err := protojson.MarshalOptions{Multiline: false}.Marshal(entry)
	if err != nil {
		return fmt.Errorf("marshal audit entry: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := s.file.Write(append(body, '\n')); err != nil {
		return fmt.Errorf("write audit entry: %w", err)
	}

	if err := s.file.Sync(); err != nil {
		return fmt.Errorf("sync audit log: %w", err)
	}

	return nil
}

func (s *jsonlStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.file.Close(); err != nil {
		return fmt.Errorf("close audit log: %w", err)
	}

	return nil
}

// readOptions is how a line is read back. See ReadAuditLog.
var readOptions = protojson.UnmarshalOptions{DiscardUnknown: true}

// maxAuditLine caps how long a single entry may be when reading back. Entries
// carry commit context and binding chains, so the default bufio limit is not
// generous enough.
const maxAuditLine = 4 << 20

// ReadAuditLog reads the last limit entries of a JSONL log, newest last. A
// limit of zero reads everything. The daemon's log is SQLite since decision
// BP and is read with internal/auditdb; this reads what OpenAuditLog writes,
// and what the daemon wrote before.
//
// With a limit it reads from the end of the file backwards, so its cost is the
// entries asked for and not the length of the log. The log is never trimmed and
// each request and its decision carry the commit's whole diff, so on a machine
// that signs a lot it reaches hundreds of megabytes; the window asks for the
// last fifty decisions every few seconds while it is open, and reading forwards
// from the start and keeping the tail parsed the whole history each time — a
// core's worth of CPU and most of a gigabyte of garbage, for a window nobody
// was touching.
//
// Fields it does not know are discarded rather than refused. A log is written
// over years by whichever build was installed at the time, and one line naming
// a field this build has dropped or not yet heard of must not make the whole
// history unreadable — which is what protojson's default does. The case that
// made this matter is project publishing (§6): entries written while it
// existed carry `projectShown`, and the field went with it.
func ReadAuditLog(path string, limit int) ([]*ladulasv1.AuditEntry, error) {
	file, err := os.Open(path) //nolint:gosec // the path is configuration
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("open audit log: %w", err)
	}

	defer func() {
		_ = file.Close()
	}()

	var lines [][]byte

	if limit > 0 {
		lines, err = tailLines(file, limit)
	} else {
		lines, err = allLines(file)
	}

	if err != nil {
		return nil, err
	}

	entries := make([]*ladulasv1.AuditEntry, 0, len(lines))

	for _, line := range lines {
		var entry ladulasv1.AuditEntry

		if err := readOptions.Unmarshal(line, &entry); err != nil {
			return nil, fmt.Errorf("parse audit entry: %w", err)
		}

		entries = append(entries, &entry)
	}

	return entries, nil
}

// allLines is every non-empty line of the log, oldest first.
func allLines(file *os.File) ([][]byte, error) {
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64<<10), maxAuditLine)

	var lines [][]byte

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}

		lines = append(lines, bytes.Clone(line))
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read audit log: %w", err)
	}

	return lines, nil
}

// tailChunk is how much tailLines reads in its first step back from the end.
// Each further step reads as much again as it already holds, so that a long
// stretch of large entries costs a handful of reads rather than one per chunk.
const tailChunk = 256 << 10

// tailLines is the last limit non-empty lines of the log, oldest first, read
// from the end of the file backwards. A line longer than maxAuditLine is an
// error, as it is when reading forwards.
func tailLines(file *os.File, limit int) ([][]byte, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("read audit log: %w", err)
	}

	// buf holds the file from pos to its end. Unless pos is the start of the
	// file, everything before buf's first newline may be the tail of a line
	// that began earlier, and is not counted.
	var buf []byte

	pos := info.Size()

	for {
		lines, partial := splitTail(buf, pos == 0)

		for _, line := range append(lines, partial) {
			if len(line) > maxAuditLine {
				return nil, fmt.Errorf("read audit log: %w", bufio.ErrTooLong)
			}
		}

		if len(lines) >= limit || pos == 0 {
			return lines[max(len(lines)-limit, 0):], nil
		}

		n := min(max(int64(tailChunk), int64(len(buf))), pos)
		pos -= n

		next := make([]byte, int(n)+len(buf))

		if _, err := file.ReadAt(next[:n], pos); err != nil {
			return nil, fmt.Errorf("read audit log: %w", err)
		}

		copy(next[n:], buf)
		buf = next
	}
}

// splitTail splits the end of the log into its non-empty lines. When whole is
// false, buf may start part-way through a line, and that leading part is
// handed back separately rather than counted as a line.
//
// The lines are slices of buf.
func splitTail(buf []byte, whole bool) (lines [][]byte, partial []byte) {
	if !whole {
		i := bytes.IndexByte(buf, '\n')
		if i < 0 {
			return nil, buf
		}

		partial, buf = buf[:i], buf[i+1:]
	}

	for line := range bytes.SplitSeq(buf, []byte{'\n'}) {
		if len(line) > 0 {
			lines = append(lines, line)
		}
	}

	return lines, partial
}
