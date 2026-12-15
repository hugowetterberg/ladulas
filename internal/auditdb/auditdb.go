// Package auditdb is the daemon's audit log in SQLite (decision BP): one row
// per AuditEntry, the entry itself as a protobuf blob, a few columns beside it
// for what the Activity page and the CLI look things up by, and a hash chain
// through the rows.
//
// The file is not encrypted, as audit.jsonl was not (§10): sealing is a
// transition worth recording, and a log that went away with the key could not
// record it. It is readable by the account that owns it while the store is
// sealed and while the daemon is not running, which is when "what happened"
// is most often asked.
//
// It is its own package so that pkg/approval, which a phone links, carries no
// database engine: the engine writes through approval.AuditStore, and this is
// the daemon's implementation of it.
package auditdb

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	// Registers the "sqlite" driver: modernc's, pure Go.
	_ "modernc.org/sqlite"

	"github.com/hugowetterberg/ladulas/pkg/approval"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// FileName is the audit log's file in the data directory.
const FileName = "audit.db"

// LegacyFileName is the JSONL log the daemon kept before decision BP. It is
// imported once and renamed with ImportedSuffix.
const LegacyFileName = "audit.jsonl"

// ImportedSuffix is added to a legacy file once its contents are in the
// database, so that it is neither imported twice nor deleted.
const ImportedSuffix = ".imported"

// chainLabel starts every hash, so that a row's hash is not a SHA-256 of
// anything that happens to be lying around.
const chainLabel = "ladulas audit v1\x00"

// schemaVersion is PRAGMA user_version for the schema below.
const schemaVersion = 1

const schema = `
CREATE TABLE IF NOT EXISTS audit (
	seq        INTEGER PRIMARY KEY,
	entry_id   TEXT    NOT NULL,
	at         INTEGER NOT NULL,
	event      INTEGER NOT NULL,
	kind       INTEGER NOT NULL DEFAULT 0,
	request_id TEXT    NOT NULL DEFAULT '',
	peer       TEXT    NOT NULL DEFAULT '',
	outcome    INTEGER NOT NULL DEFAULT 0,
	entry      BLOB    NOT NULL,
	prev_hash  BLOB    NOT NULL,
	hash       BLOB    NOT NULL
);
CREATE INDEX IF NOT EXISTS audit_request ON audit (request_id);
CREATE INDEX IF NOT EXISTS audit_at ON audit (at);
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

// metaJSONLImported is set, in the transaction that imported it, once the
// legacy JSONL log is in the database. A crash between that commit and the
// rename finds it set and only renames, rather than importing twice.
const metaJSONLImported = "jsonl_imported"

// Log is the audit log open for writing. There is one writer, ladulasd; it
// implements approval.AuditStore.
type Log struct {
	path string
	db   *sql.DB

	mu   sync.Mutex
	last []byte
}

var _ approval.AuditStore = (*Log)(nil)

// Open opens or creates the log at path.
func Open(path string) (*Log, error) {
	db, err := open(path, false)
	if err != nil {
		return nil, err
	}

	if _, err := db.Exec(schema); err != nil {
		return nil, errors.Join(fmt.Errorf("create the audit log's tables: %w", err), db.Close())
	}

	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
		return nil, errors.Join(fmt.Errorf("set the audit log's version: %w", err), db.Close())
	}

	// The database's own file mode follows the umask; the log is the
	// account's and nobody else's, as the JSONL file was.
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(name, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, errors.Join(fmt.Errorf("make the audit log private: %w", err), db.Close())
		}
	}

	last, err := lastHash(db)
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}

	return &Log{path: path, db: db, last: last}, nil
}

// open opens the database file. A reader opens it read-only, which is what
// lets the CLI and the desktop application read the log the daemon is
// writing, and read it while the daemon is down.
func open(path string, readOnly bool) (*sql.DB, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(10000)")

	if readOnly {
		q.Add("mode", "ro")
	} else {
		q.Add("_pragma", "journal_mode(WAL)")
		// FULL rather than the NORMAL the other databases use: the JSONL log
		// synced every line, and an entry the engine has been told is written
		// is one a power cut must not take back.
		q.Add("_pragma", "synchronous(FULL)")
	}

	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, fmt.Errorf("open the audit log: %w", err)
	}

	// One connection: there is one writer, and a reader asks one question at
	// a time.
	db.SetMaxOpenConns(1)

	if err := db.Ping(); err != nil {
		return nil, errors.Join(fmt.Errorf("open the audit log %s: %w", path, err), db.Close())
	}

	return db, nil
}

func lastHash(db *sql.DB) ([]byte, error) {
	var last []byte

	err := db.QueryRow(`SELECT hash FROM audit ORDER BY seq DESC LIMIT 1`).Scan(&last)
	if errors.Is(err, sql.ErrNoRows) {
		return make([]byte, sha256.Size), nil
	}

	if err != nil {
		return nil, fmt.Errorf("read the end of the audit log: %w", err)
	}

	return last, nil
}

// Path is where the log is.
func (l *Log) Path() string {
	return l.path
}

// Append implements approval.AuditStore: the entry, its columns, and the next
// link of the chain, in one statement.
func (l *Log) Append(entry *ladulasv1.AuditEntry) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	next, err := insert(l.db, entry, l.last)
	if err != nil {
		return err
	}

	l.last = next

	return nil
}

// execer is a database or a transaction.
type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// insert writes one entry after the row whose hash is prev, and returns its
// own hash.
func insert(db execer, entry *ladulasv1.AuditEntry, prev []byte) ([]byte, error) {
	body, err := proto.MarshalOptions{Deterministic: true}.Marshal(entry)
	if err != nil {
		return nil, fmt.Errorf("marshal audit entry: %w", err)
	}

	hash := link(prev, body)

	var peer string
	if who := entry.GetRequest().GetRequester(); who != nil && !who.GetLocal() {
		peer = who.GetInstanceId()
	}

	kind := entry.GetRequest().GetKind()

	_, err = db.Exec(`INSERT INTO audit
		(entry_id, at, event, kind, request_id, peer, outcome, entry, prev_hash, hash)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		entry.GetEntryId(),
		entry.GetTimestamp().AsTime().UnixNano(),
		int32(entry.GetEvent()),
		int32(kind),
		entry.GetRequestId(),
		peer,
		int32(entry.GetResponse().GetDecision()),
		body, prev, hash)
	if err != nil {
		return nil, fmt.Errorf("write audit entry: %w", err)
	}

	return hash, nil
}

// link is a row's hash: the label, the previous row's hash, and the entry's
// bytes as they are stored.
func link(prev, body []byte) []byte {
	h := sha256.New()
	h.Write([]byte(chainLabel))
	h.Write(prev)
	h.Write(body)

	return h.Sum(nil)
}

// Close closes the database.
func (l *Log) Close() error {
	if err := l.db.Close(); err != nil {
		return fmt.Errorf("close the audit log: %w", err)
	}

	return nil
}

// maxLegacyLine is how long one line of the JSONL log may be, as reading it
// back always allowed: entries carry commit context and binding chains.
const maxLegacyLine = 4 << 20

// legacyReadOptions read a JSONL line for what this build knows of it, as
// approval.ReadAuditLog does.
var legacyReadOptions = protojson.UnmarshalOptions{DiscardUnknown: true}

// ImportJSONL brings the JSONL log at legacy into the database, once, oldest
// first, and renames the file with ImportedSuffix. A missing file is nothing
// to import. It reports how many entries it brought in.
//
// The import is one transaction: a line that does not parse leaves the
// database as it was and the file where it is, to be tried again at the next
// start, rather than a history with a hole in it.
func (l *Log) ImportJSONL(legacy string) (int, error) {
	file, err := os.Open(legacy) //nolint:gosec // the path is configuration
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}

	if err != nil {
		return 0, fmt.Errorf("open %s: %w", legacy, err)
	}

	defer func() {
		_ = file.Close()
	}()

	l.mu.Lock()
	defer l.mu.Unlock()

	var done string

	err = l.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, metaJSONLImported).Scan(&done)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("read the audit log's import record: %w", err)
	}

	if done != "" {
		return 0, retire(legacy)
	}

	n, last, err := l.importLines(file)
	if err != nil {
		return 0, fmt.Errorf("import %s: %w", legacy, err)
	}

	l.last = last

	return n, retire(legacy)
}

func (l *Log) importLines(file *os.File) (int, []byte, error) {
	tx, err := l.db.Begin()
	if err != nil {
		return 0, nil, fmt.Errorf("begin: %w", err)
	}

	defer func() {
		_ = tx.Rollback()
	}()

	// The imported entries go before what this database already holds: they
	// happened first. A database that already has rows was written by a
	// daemon that started before the import worked, so the chain is rebuilt
	// over the whole table, in order.
	var existing [][]byte

	rows, err := tx.Query(`SELECT entry FROM audit ORDER BY seq`)
	if err != nil {
		return 0, nil, fmt.Errorf("read the entries already written: %w", err)
	}

	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			_ = rows.Close()

			return 0, nil, fmt.Errorf("read the entries already written: %w", err)
		}

		existing = append(existing, body)
	}

	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return 0, nil, fmt.Errorf("read the entries already written: %w", err)
	}

	if _, err := tx.Exec(`DELETE FROM audit`); err != nil {
		return 0, nil, fmt.Errorf("clear: %w", err)
	}

	prev := make([]byte, sha256.Size)
	imported := 0

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64<<10), maxLegacyLine)

	for line := 1; scanner.Scan(); line++ {
		text := bytes.TrimSpace(scanner.Bytes())
		if len(text) == 0 {
			continue
		}

		var entry ladulasv1.AuditEntry
		if err := legacyReadOptions.Unmarshal(text, &entry); err != nil {
			return 0, nil, fmt.Errorf("line %d: %w", line, err)
		}

		if prev, err = insert(tx, &entry, prev); err != nil {
			return 0, nil, err
		}

		imported++
	}

	if err := scanner.Err(); err != nil {
		return 0, nil, fmt.Errorf("read: %w", err)
	}

	for _, body := range existing {
		var entry ladulasv1.AuditEntry
		if err := proto.Unmarshal(body, &entry); err != nil {
			return 0, nil, fmt.Errorf("re-read an entry: %w", err)
		}

		if prev, err = insert(tx, &entry, prev); err != nil {
			return 0, nil, err
		}
	}

	if _, err := tx.Exec(`INSERT OR REPLACE INTO meta (key, value) VALUES (?, ?)`,
		metaJSONLImported, "1"); err != nil {
		return 0, nil, fmt.Errorf("record the import: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return 0, nil, fmt.Errorf("commit: %w", err)
	}

	return imported, prev, nil
}

// retire renames an imported legacy file out of the way.
func retire(path string) error {
	if err := os.Rename(path, path+ImportedSuffix); err != nil {
		return fmt.Errorf("rename %s after importing it: %w", filepath.Base(path), err)
	}

	return nil
}

// readOptions read an entry for what this build knows of it. A log is written
// over years by whichever build was installed at the time, and one entry
// naming a field this build does not know must not make the history
// unreadable.
var readOptions = proto.UnmarshalOptions{DiscardUnknown: true}

// Read reads the last limit entries of the log at path, newest last. A limit
// of zero reads everything. A log that does not exist yet is empty.
//
// It opens the database read-only, so it works beside the daemon writing it
// and without one.
func Read(path string, limit int) ([]*ladulasv1.AuditEntry, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}

	db, err := open(path, true)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = db.Close()
	}()

	query := `SELECT entry FROM audit ORDER BY seq DESC`

	var args []any
	if limit > 0 {
		query += ` LIMIT ?`

		args = append(args, limit)
	}

	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("read the audit log: %w", err)
	}

	defer func() {
		_ = rows.Close()
	}()

	var entries []*ladulasv1.AuditEntry

	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, fmt.Errorf("read the audit log: %w", err)
		}

		entry := &ladulasv1.AuditEntry{}
		if err := readOptions.Unmarshal(body, entry); err != nil {
			return nil, fmt.Errorf("parse audit entry: %w", err)
		}

		entries = append(entries, entry)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the audit log: %w", err)
	}

	slices.Reverse(entries)

	return entries, nil
}

// Head is the sequence number of the newest entry in the log at path, zero
// for an empty or missing log. It is what a reader that keeps what it read
// asks to learn whether anything has been written since: the log is only ever
// appended to, so the same head is the same entries.
func Head(path string) (int64, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}

	db, err := open(path, true)
	if err != nil {
		return 0, err
	}

	defer func() {
		_ = db.Close()
	}()

	var head sql.NullInt64
	if err := db.QueryRow(`SELECT max(seq) FROM audit`).Scan(&head); err != nil {
		return 0, fmt.Errorf("read the audit log: %w", err)
	}

	return head.Int64, nil
}

// Decisions reads the decisions written after the row numbered after, at
// most the newest limit of them, oldest first, and the sequence number of the
// newest row of any kind. It is what the Observe stream's activity topic
// follows the log with (decision CE): a reader keeps the head it was given and
// asks again with it, and an unchanged head is an unchanged log. A log that
// does not exist yet is empty.
func Decisions(path string, after int64, limit int) ([]*ladulasv1.AuditEntry, int64, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}

	db, err := open(path, true)
	if err != nil {
		return nil, 0, err
	}

	defer func() {
		_ = db.Close()
	}()

	var head sql.NullInt64
	if err := db.QueryRow(`SELECT max(seq) FROM audit`).Scan(&head); err != nil {
		return nil, 0, fmt.Errorf("read the audit log: %w", err)
	}

	if head.Int64 <= after {
		return nil, head.Int64, nil
	}

	rows, err := db.Query(
		`SELECT entry FROM audit WHERE seq > ? AND event = ? ORDER BY seq DESC LIMIT ?`,
		after, int32(ladulasv1.AuditEvent_AUDIT_EVENT_DECISION), limit)
	if err != nil {
		return nil, 0, fmt.Errorf("read the audit log: %w", err)
	}

	defer func() {
		_ = rows.Close()
	}()

	var entries []*ladulasv1.AuditEntry

	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, 0, fmt.Errorf("read the audit log: %w", err)
		}

		entry := &ladulasv1.AuditEntry{}
		if err := readOptions.Unmarshal(body, entry); err != nil {
			return nil, 0, fmt.Errorf("parse audit entry: %w", err)
		}

		entries = append(entries, entry)
	}

	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("read the audit log: %w", err)
	}

	slices.Reverse(entries)

	return entries, head.Int64, nil
}

// Verification is what walking the chain found.
type Verification struct {
	// Entries is how many rows were read.
	Entries int
	// Broken is the sequence number of the first row whose hash does not
	// follow from the one before it and its own entry, or zero when every
	// row does.
	Broken int64
}

// Verify walks the chain of the log at path from its first row.
//
// What it proves is bounded, and the bound is stated rather than left to be
// assumed: a row changed or removed in the middle breaks the chain at that
// row, but rows cut off the end, or a file replaced whole by one built from
// scratch, verify. The chain is evidence that the history is the history the
// daemon wrote, up to its last row; the decisions in it are signed by the
// approver's identity key (§18), which is the part that cannot be rebuilt.
func Verify(path string) (Verification, error) {
	var out Verification

	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return out, nil
	}

	db, err := open(path, true)
	if err != nil {
		return out, err
	}

	defer func() {
		_ = db.Close()
	}()

	rows, err := db.Query(`SELECT seq, entry, prev_hash, hash FROM audit ORDER BY seq`)
	if err != nil {
		return out, fmt.Errorf("read the audit log: %w", err)
	}

	defer func() {
		_ = rows.Close()
	}()

	prev := make([]byte, sha256.Size)

	for rows.Next() {
		var (
			seq                  int64
			body, linked, stored []byte
		)

		if err := rows.Scan(&seq, &body, &linked, &stored); err != nil {
			return out, fmt.Errorf("read the audit log: %w", err)
		}

		out.Entries++

		if !bytes.Equal(linked, prev) || !bytes.Equal(link(prev, body), stored) {
			out.Broken = seq

			return out, nil
		}

		prev = stored
	}

	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("read the audit log: %w", err)
	}

	return out, nil
}

// HandedOut is, for each secret reference an approved decision handed out,
// when the newest such decision was made: a secret resolution's references,
// and the configured secrets of an approved run or MCP session opening
// (decision BQ). It looks through the newest window approvals of those two
// kinds, so a reference last handed out before them is not in the map. A
// log that does not exist yet is empty.
//
// An approval is what is recorded: a resolution that failed after it, for a
// secret that was not there, still counts. It opens the database read-only.
func HandedOut(path string, window int) (map[string]time.Time, error) {
	out := map[string]time.Time{}

	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return out, nil
	}

	db, err := open(path, true)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = db.Close()
	}()

	rows, err := db.Query(`SELECT at, entry FROM audit
		WHERE event = ? AND outcome = ? AND kind IN (?, ?)
		ORDER BY seq DESC LIMIT ?`,
		int32(ladulasv1.AuditEvent_AUDIT_EVENT_DECISION),
		int32(ladulasv1.Decision_DECISION_APPROVE),
		int32(ladulasv1.RequestKind_REQUEST_KIND_SECRET_RESOLUTION),
		int32(ladulasv1.RequestKind_REQUEST_KIND_TOOL_USE),
		window)
	if err != nil {
		return nil, fmt.Errorf("read the audit log: %w", err)
	}

	defer func() {
		_ = rows.Close()
	}()

	for rows.Next() {
		var (
			at   int64
			body []byte
		)

		if err := rows.Scan(&at, &body); err != nil {
			return nil, fmt.Errorf("read the audit log: %w", err)
		}

		entry := &ladulasv1.AuditEntry{}
		if err := readOptions.Unmarshal(body, entry); err != nil {
			continue
		}

		when := time.Unix(0, at)

		note := func(refs []string) {
			for _, ref := range refs {
				if _, seen := out[ref]; !seen {
					out[ref] = when
				}
			}
		}

		req := entry.GetRequest()
		note(req.GetSecretResolution().GetRefs())

		for _, v := range req.GetToolUse().GetSecrets() {
			note(v.GetRefs())
		}

		for _, v := range req.GetToolUse().GetSecretHeaders() {
			note(v.GetRefs())
		}
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the audit log: %w", err)
	}

	return out, nil
}
