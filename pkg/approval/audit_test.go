package approval_test

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hugowetterberg/ladulas/pkg/approval"
)

// TestAnOldEntryStillReads: a line written by a build that knew a field this
// one does not is read for what it does know. The field here is the
// documentation panel project publishing used to record (§6); a log that
// refused the line would refuse the whole history behind it.
func TestAnOldEntryStillReads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")

	line := `{"entryId":"audit-1","event":"AUDIT_EVENT_DECISION",` +
		`"requestId":"req-1","projectShown":{"projectId":"abcdefghij",` +
		`"note":"3 pages read here."}}` + "\n"

	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}

	entries, err := approval.ReadAuditLog(path, 0)
	if err != nil {
		t.Fatalf("an entry from before publishing went does not read: %v", err)
	}

	if len(entries) != 1 || entries[0].GetRequestId() != "req-1" {
		t.Errorf("read %+v", entries)
	}
}

// writeLog writes lines as an audit log, each followed by a newline unless
// open is set, which leaves the last one unterminated.
func writeLog(t *testing.T, lines []string, open bool) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "audit.jsonl")

	text := strings.Join(lines, "\n")
	if !open {
		text += "\n"
	}

	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

func entryLine(i, padding int) string {
	return fmt.Sprintf(`{"entryId":"e%d","detail":%q}`, i, strings.Repeat("x", padding))
}

// TestTheTailOfALongLogReads: asking for the last entries reads them from the
// end, and gets the same answer reading the whole log does, whether the lines
// are smaller than one step back or many times larger, with blank lines among
// them and the last line unterminated.
func TestTheTailOfALongLogReads(t *testing.T) {
	for _, padding := range []int{10, 100 << 10, 700 << 10} {
		for _, open := range []bool{false, true} {
			t.Run(fmt.Sprintf("padding %d open %v", padding, open), func(t *testing.T) {
				var lines []string

				for i := range 12 {
					lines = append(lines, entryLine(i, padding))

					if i%5 == 0 {
						lines = append(lines, "")
					}
				}

				path := writeLog(t, lines, open)

				all, err := approval.ReadAuditLog(path, 0)
				if err != nil {
					t.Fatalf("read all: %v", err)
				}

				if len(all) != 12 {
					t.Fatalf("read %d of 12 entries", len(all))
				}

				for _, limit := range []int{1, 3, 7, 12, 50} {
					tail, err := approval.ReadAuditLog(path, limit)
					if err != nil {
						t.Fatalf("read %d: %v", limit, err)
					}

					want := all[max(len(all)-limit, 0):]
					if len(tail) != len(want) {
						t.Fatalf("limit %d read %d entries, want %d",
							limit, len(tail), len(want))
					}

					for i := range want {
						if tail[i].GetEntryId() != want[i].GetEntryId() {
							t.Errorf("limit %d entry %d is %s, want %s", limit, i,
								tail[i].GetEntryId(), want[i].GetEntryId())
						}
					}
				}
			})
		}
	}
}

// TestAnOverlongEntryIsRefusedFromEitherEnd: a line past the cap is an error
// read forwards, and read back from the end, wherever in the file it sits.
func TestAnOverlongEntryIsRefusedFromEitherEnd(t *testing.T) {
	huge := entryLine(99, 5<<20)

	for name, lines := range map[string][]string{
		"first": {huge, entryLine(1, 10), entryLine(2, 10)},
		"last":  {entryLine(1, 10), entryLine(2, 10), huge},
		"only":  {huge},
	} {
		t.Run(name, func(t *testing.T) {
			path := writeLog(t, lines, false)

			for _, limit := range []int{0, 3} {
				_, err := approval.ReadAuditLog(path, limit)
				if !errors.Is(err, bufio.ErrTooLong) {
					t.Errorf("limit %d: got %v, want a line that is too long", limit, err)
				}
			}
		})
	}
}
