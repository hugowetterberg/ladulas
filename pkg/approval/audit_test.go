package approval_test

import (
	"os"
	"path/filepath"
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
