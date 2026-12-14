package logging

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// fakeJournal listens where journald would, and decodes what it receives.
type fakeJournal struct {
	path string
	conn *net.UnixConn
}

func newFakeJournal(t *testing.T) *fakeJournal {
	t.Helper()

	dir, err := os.MkdirTemp("", "ladulas-sync-journal") //nolint:usetesting // A unix socket path must fit in 107 bytes.
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	path := filepath.Join(dir, "socket")

	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	return &fakeJournal{path: path, conn: conn}
}

func (j *fakeJournal) receive(t *testing.T) map[string]string {
	t.Helper()

	buf := make([]byte, 1<<20)
	oob := make([]byte, 1024)

	_ = j.conn.SetReadDeadline(time.Now().Add(5 * time.Second))

	n, oobn, _, _, err := j.conn.ReadMsgUnix(buf, oob)
	if err != nil {
		t.Fatal(err)
	}

	data := buf[:n]

	if oobn > 0 {
		msgs, err := unix.ParseSocketControlMessage(oob[:oobn])
		if err != nil {
			t.Fatal(err)
		}

		fds, err := unix.ParseUnixRights(&msgs[0])
		if err != nil {
			t.Fatal(err)
		}

		f := os.NewFile(uintptr(fds[0]), "memfd")
		defer func() { _ = f.Close() }()

		// The descriptor shares its offset with the sender's, which
		// is at the end after writing.
		data, err = io.ReadAll(io.NewSectionReader(f, 0, 1<<30))
		if err != nil {
			t.Fatal(err)
		}
	}

	return decodeNative(t, data)
}

func decodeNative(t *testing.T, data []byte) map[string]string {
	t.Helper()

	fields := map[string]string{}
	r := bufio.NewReader(bytes.NewReader(data))

	for {
		line, err := r.ReadString('\n')
		if errors.Is(err, io.EOF) {
			return fields
		}

		if err != nil {
			t.Fatal(err)
		}

		line = strings.TrimSuffix(line, "\n")

		if k, v, ok := strings.Cut(line, "="); ok {
			fields[k] = v

			continue
		}

		var size uint64

		err = binary.Read(r, binary.LittleEndian, &size)
		if err != nil {
			t.Fatal(err)
		}

		v := make([]byte, size+1)

		_, err = io.ReadFull(r, v)
		if err != nil {
			t.Fatal(err)
		}

		fields[line] = string(v[:size])
	}
}

func TestJournalHandlerFields(t *testing.T) {
	j := newFakeJournal(t)

	h, err := NewJournalHandler(JournalOptions{Socket: j.path, Level: slog.LevelDebug})
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = h.Close() }()

	logger := slog.New(h).With("instance", "a").WithGroup("db")

	logger.Warn("migrated", "migration", "20260101_x", "err", "line one\nline two",
		slog.Group("backup", "path", "/x"), "_private", 1)

	f := j.receive(t)

	want := map[string]string{
		"MESSAGE":           "migrated",
		"PRIORITY":          "4",
		"SYSLOG_IDENTIFIER": "ladulas-sync",
		"INSTANCE":          "a",
		"DB_MIGRATION":      "20260101_x",
		"DB_ERR":            "line one\nline two",
		"DB_BACKUP_PATH":    "/x",
		"DB_F_PRIVATE":      "1",
	}

	for k, v := range want {
		if f[k] != v {
			t.Errorf("%s = %q, want %q (all: %v)", k, f[k], v, f)
		}
	}
}

func TestJournalHandlerLargeMessage(t *testing.T) {
	j := newFakeJournal(t)

	h, err := NewJournalHandler(JournalOptions{Socket: j.path})
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = h.Close() }()

	big := strings.Repeat("x", 4<<20)

	slog.New(h).Info("big", "payload", big)

	f := j.receive(t)
	if f["PAYLOAD"] != big {
		t.Fatalf("payload length %d, want %d", len(f["PAYLOAD"]), len(big))
	}
}

func TestFieldName(t *testing.T) {
	for in, want := range map[string]string{
		"err":       "ERR",
		"peer.id":   "PEER_ID",
		"_x":        "F_X",
		"9lives":    "F9LIVES",
		"":          "F",
		"schema-ok": "SCHEMA_OK",
	} {
		if got := fieldName(in); got != want {
			t.Errorf("fieldName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestJournalStreamDetection(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "stream")
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = f.Close() }()

	var st unix.Stat_t

	err = unix.Fstat(int(f.Fd()), &st)
	if err != nil {
		t.Fatal(err)
	}

	match := formatStream(st.Dev, st.Ino)

	if !fdIsJournalStream(int(f.Fd()), match) {
		t.Error("matching JOURNAL_STREAM not detected")
	}

	if fdIsJournalStream(int(f.Fd()), formatStream(st.Dev, st.Ino+1)) {
		t.Error("mismatched JOURNAL_STREAM detected")
	}

	if fdIsJournalStream(int(f.Fd()), "") {
		t.Error("empty JOURNAL_STREAM detected")
	}
}

func formatStream(dev, ino uint64) string {
	return strconv.FormatUint(dev, 10) + ":" + strconv.FormatUint(ino, 10)
}

// TestRealJournal writes to the machine's journald and reads the entry back
// with journalctl. It is opt-in, since CI has no journal.
func TestRealJournal(t *testing.T) {
	if os.Getenv("LADULAS_SYNC_TEST_JOURNAL") == "" {
		t.Skip("set LADULAS_SYNC_TEST_JOURNAL=1 to log to the real journald")
	}

	h, err := NewJournalHandler(JournalOptions{Identifier: "ladulas-sync-test"})
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = h.Close() }()

	marker := "ladulas-sync-journal-test-" + time.Now().Format("150405.000000000")

	slog.New(h).Info("journal test", "marker", marker)

	deadline := time.Now().Add(10 * time.Second)

	for {
		out, _ := exec.CommandContext(t.Context(), "journalctl", "--user",
			"-o", "cat", "--no-pager", "MARKER="+marker).Output()
		if strings.Contains(string(out), "journal test") {
			return
		}

		out, _ = exec.CommandContext(t.Context(), "journalctl",
			"-o", "cat", "--no-pager", "MARKER="+marker).Output()
		if strings.Contains(string(out), "journal test") {
			return
		}

		if time.Now().After(deadline) {
			t.Fatal("entry did not show up in journalctl")
		}

		time.Sleep(200 * time.Millisecond)
	}
}
