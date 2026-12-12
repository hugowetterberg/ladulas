package auditdb_test

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	_ "modernc.org/sqlite"

	"github.com/hugowetterberg/ladulas/internal/auditdb"
	"github.com/hugowetterberg/ladulas/pkg/approval"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

func openLog(t *testing.T, path string) *approval.AuditLog {
	t.Helper()

	store, err := auditdb.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	log := approval.NewAuditLog(store, path)

	t.Cleanup(func() {
		_ = log.Close()
	})

	return log
}

func appendN(t *testing.T, log *approval.AuditLog, from, n int) {
	t.Helper()

	for i := from; i < from+n; i++ {
		err := log.Append(&ladulasv1.AuditEntry{
			Event:     ladulasv1.AuditEvent_AUDIT_EVENT_LIFECYCLE,
			RequestId: fmt.Sprintf("req-%d", i),
			Detail:    fmt.Sprintf("entry %d", i),
		})
		if err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
}

func details(entries []*ladulasv1.AuditEntry) string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.GetDetail())
	}

	return strings.Join(out, ",")
}

// What is written is read back, newest last, from a second opening of the
// file that is read-only, beside the writer that still has it open.
func TestWrittenEntriesReadBackBesideTheWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), auditdb.FileName)
	log := openLog(t, path)

	appendN(t, log, 0, 5)

	all, err := auditdb.Read(path, 0)
	if err != nil {
		t.Fatal(err)
	}

	if got := details(all); got != "entry 0,entry 1,entry 2,entry 3,entry 4" {
		t.Errorf("read %s", got)
	}

	if all[0].GetEntryId() == "" || all[0].GetTimestamp() == nil {
		t.Error("the log did not fill in the identifier and the time")
	}

	tail, err := auditdb.Read(path, 2)
	if err != nil {
		t.Fatal(err)
	}

	if got := details(tail); got != "entry 3,entry 4" {
		t.Errorf("the last two read %s", got)
	}

	head, err := auditdb.Head(path)
	if err != nil || head != 5 {
		t.Errorf("head %d, %v", head, err)
	}
}

// A log that has not been created is empty rather than an error, as the JSONL
// file was: a CLI asked before the daemon ever ran has nothing to show.
func TestAMissingLogIsEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), auditdb.FileName)

	entries, err := auditdb.Read(path, 10)
	if err != nil || len(entries) != 0 {
		t.Errorf("read %d entries, %v", len(entries), err)
	}

	found, err := auditdb.Verify(path)
	if err != nil || found.Entries != 0 || found.Broken != 0 {
		t.Errorf("verified %+v, %v", found, err)
	}
}

// The chain carries on across a restart, and an entry changed in the middle
// breaks it at that entry.
func TestTheChainHoldsAcrossARestartAndCatchesAnEdit(t *testing.T) {
	path := filepath.Join(t.TempDir(), auditdb.FileName)

	first := openLog(t, path)
	appendN(t, first, 0, 3)

	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second := openLog(t, path)
	appendN(t, second, 3, 3)

	found, err := auditdb.Verify(path)
	if err != nil {
		t.Fatal(err)
	}

	if found.Entries != 6 || found.Broken != 0 {
		t.Fatalf("an untouched log verified as %+v", found)
	}

	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}

	defer func() {
		_ = db.Close()
	}()

	// Rewrite entry 4's body as a well-formed entry saying something else.
	rows, err := auditdb.Read(path, 0)
	if err != nil {
		t.Fatal(err)
	}

	forged := rows[3]
	forged.Detail = "nothing happened here"

	body, err := marshal(forged)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`UPDATE audit SET entry = ? WHERE seq = 4`, body); err != nil {
		t.Fatal(err)
	}

	found, err = auditdb.Verify(path)
	if err != nil {
		t.Fatal(err)
	}

	if found.Broken != 4 {
		t.Errorf("an edited entry 4 verified as %+v", found)
	}

	// Removing a row breaks the chain at the row after it.
	if _, err := db.Exec(`DELETE FROM audit WHERE seq = 2`); err != nil {
		t.Fatal(err)
	}

	found, err = auditdb.Verify(path)
	if err != nil {
		t.Fatal(err)
	}

	if found.Broken != 3 {
		t.Errorf("a log missing entry 2 verified as %+v", found)
	}
}

// The JSONL log from before decision BP comes in once, in its order and ahead
// of anything the database already holds, and is renamed rather than deleted.
func TestTheOldLogIsImportedOnceAndRenamed(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, auditdb.LegacyFileName)
	path := filepath.Join(dir, auditdb.FileName)

	// One line names a field this build does not know, as a log written by
	// an older build may.
	lines := `{"entryId":"old-1","detail":"old 1"}` + "\n" +
		`{"entryId":"old-2","detail":"old 2","projectShown":{"projectId":"x"}}` + "\n\n"
	if err := os.WriteFile(legacy, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := auditdb.Open(path)
	if err != nil {
		t.Fatal(err)
	}

	log := approval.NewAuditLog(store, path)

	t.Cleanup(func() {
		_ = log.Close()
	})

	// A daemon that came up before the import worked has written already.
	appendN(t, log, 0, 1)

	n, err := store.ImportJSONL(legacy)
	if err != nil || n != 2 {
		t.Fatalf("imported %d, %v", n, err)
	}

	appendN(t, log, 1, 1)

	all, err := auditdb.Read(path, 0)
	if err != nil {
		t.Fatal(err)
	}

	if got := details(all); got != "old 1,old 2,entry 0,entry 1" {
		t.Errorf("read %s", got)
	}

	found, err := auditdb.Verify(path)
	if err != nil || found.Broken != 0 || found.Entries != 4 {
		t.Errorf("verified %+v, %v", found, err)
	}

	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Errorf("the old log is still where it was: %v", err)
	}

	if _, err := os.Stat(legacy + auditdb.ImportedSuffix); err != nil {
		t.Errorf("the old log was not kept beside it: %v", err)
	}

	// The same file put back is not imported twice: the import is recorded
	// in the database, and the file is only renamed again.
	if err := os.Rename(legacy+auditdb.ImportedSuffix, legacy); err != nil {
		t.Fatal(err)
	}

	n, err = store.ImportJSONL(legacy)
	if err != nil || n != 0 {
		t.Errorf("a second import brought in %d, %v", n, err)
	}

	if all, _ := auditdb.Read(path, 0); len(all) != 4 {
		t.Errorf("the log holds %d entries after a second import", len(all))
	}
}

// A line that does not parse leaves the database as it was and the file where
// it is.
func TestAnOldLogThatDoesNotParseIsLeftAlone(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, auditdb.LegacyFileName)
	path := filepath.Join(dir, auditdb.FileName)

	lines := `{"entryId":"old-1","detail":"old 1"}` + "\n" + `{not json` + "\n"
	if err := os.WriteFile(legacy, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := auditdb.Open(path)
	if err != nil {
		t.Fatal(err)
	}

	log := approval.NewAuditLog(store, path)

	t.Cleanup(func() {
		_ = log.Close()
	})

	appendN(t, log, 0, 1)

	if _, err := store.ImportJSONL(legacy); err == nil {
		t.Fatal("a log that does not parse was imported")
	}

	if _, err := os.Stat(legacy); err != nil {
		t.Errorf("the old log was moved: %v", err)
	}

	// The writer's own chain is unharmed and carries on.
	appendN(t, log, 1, 1)

	all, err := auditdb.Read(path, 0)
	if err != nil {
		t.Fatal(err)
	}

	if got := details(all); got != "entry 0,entry 1" {
		t.Errorf("read %s", got)
	}

	if found, err := auditdb.Verify(path); err != nil || found.Broken != 0 {
		t.Errorf("verified %+v, %v", found, err)
	}
}

func marshal(entry *ladulasv1.AuditEntry) ([]byte, error) {
	return proto.MarshalOptions{Deterministic: true}.Marshal(entry)
}

// The last hand-out of each reference is read from approved decisions: a
// resolution's references and a run's configured secrets, and nothing that
// was denied.
func TestHandedOutIsTheNewestApproval(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	log := openLog(t, path)

	at := func(h int) *timestamppb.Timestamp {
		return timestamppb.New(time.Date(2026, 12, 12, h, 0, 0, 0, time.UTC))
	}

	decision := func(h int, d ladulasv1.Decision, req *ladulasv1.ApprovalRequest) {
		t.Helper()

		if err := log.Append(&ladulasv1.AuditEntry{
			Event:     ladulasv1.AuditEvent_AUDIT_EVENT_DECISION,
			Timestamp: at(h),
			Request:   req,
			Response:  &ladulasv1.ApprovalResponse{Decision: d},
		}); err != nil {
			t.Fatal(err)
		}
	}

	resolution := func(refs ...string) *ladulasv1.ApprovalRequest {
		return &ladulasv1.ApprovalRequest{
			Kind: ladulasv1.RequestKind_REQUEST_KIND_SECRET_RESOLUTION,
			Operation: &ladulasv1.ApprovalRequest_SecretResolution{
				SecretResolution: &ladulasv1.SecretResolutionRequest{Refs: refs},
			},
		}
	}

	run := &ladulasv1.ApprovalRequest{
		Kind: ladulasv1.RequestKind_REQUEST_KIND_TOOL_USE,
		Operation: &ladulasv1.ApprovalRequest_ToolUse{ToolUse: &ladulasv1.ToolUseRequest{
			Command: "gh",
			Secrets: []*ladulasv1.SecretVariable{{Name: "GH_TOKEN", Refs: []string{"local://github/token"}}},
		}},
	}

	decision(8, ladulasv1.Decision_DECISION_APPROVE, resolution("local://a", "vault://x#y"))
	decision(9, ladulasv1.Decision_DECISION_APPROVE, resolution("local://a"))
	decision(10, ladulasv1.Decision_DECISION_DENY, resolution("local://a", "local://never"))
	decision(11, ladulasv1.Decision_DECISION_APPROVE, run)

	got, err := auditdb.HandedOut(path, 100)
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]int{"local://a": 9, "vault://x#y": 8, "local://github/token": 11}
	if len(got) != len(want) {
		t.Fatalf("handed out %v", got)
	}

	for ref, h := range want {
		if !got[ref].Equal(at(h).AsTime()) {
			t.Errorf("%s last handed out %v, want %d:00", ref, got[ref], h)
		}
	}
}
