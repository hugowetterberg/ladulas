package psyncimport_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/db"
	"github.com/hugowetterberg/ladulas/internal/sync/psyncimport"
	"github.com/hugowetterberg/ladulas/internal/sync/rules"
)

// psyncMigrations is psync's schema: everything before ladulas-sync's
// first migration of its own.
func psyncMigrations(t *testing.T) fs.FS {
	t.Helper()

	out := fstest.MapFS{}

	err := fs.WalkDir(db.Migrations(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path >= "20261210" {
			return err
		}

		data, err := fs.ReadFile(db.Migrations(), path)
		out[path] = &fstest.MapFile{Data: data}

		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	return out
}

// fixture writes a psync database with two parent folders, rules of every
// tier and kind (and one deleted), a paused and an opted-out project, and
// two peers, one only a pending request.
func fixture(t *testing.T, dir string) {
	t.Helper()

	conn, _, err := db.Open(t.Context(), filepath.Join(dir, psyncimport.DatabaseName),
		db.OpenOptions{Migrations: psyncMigrations(t)})
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = conn.Close() }()

	_, err = conn.ExecContext(t.Context(), `
INSERT INTO parent_folder(id, folder_id, path, created_at) VALUES
  (1, 'F1', '/home/u/Projects', '2026-12-01T00:00:00Z'),
  (2, 'F2', '/home/u/Side', '2026-12-02T00:00:00Z');
INSERT INTO project(id, folder, name, scanned_ns) VALUES
  (1, 1, 'ladulas', 5), (2, 1, 'old', 5), (3, 2, 'notes', 5), (4, 2, 'plain', 5);
INSERT INTO project_optout(project, trash_id, opted_out_ns) VALUES (2, 'trash-1', 111);
INSERT INTO project_pause(project, paused_ns) VALUES (3, 222);
INSERT INTO rule(id, kind, tier, folder_id, project, position, pattern, created_at,
                 deleted, version, modified_ns, modified_by, seq) VALUES
  ('r-global', 'ignore', 'global', NULL, NULL, 1, '*.bak', '2026-12-01T00:00:00Z', 0, '{"old":3}', 900, 'old', 3),
  ('r-parent', 'demote', 'parent', 'F1', NULL, 1, 'vendor/', '2026-12-01T00:00:00Z', 0, '{"old":4}', 901, 'old', 4),
  ('r-project', 'approve', 'project', 'F1', 'ladulas', 1, '*.iso', '2026-12-01T00:00:00Z', 0, '{"old":5}', 902, 'old', 5),
  ('r-gone', 'ignore', 'global', NULL, NULL, 2, '*.tmp', '2026-12-01T00:00:00Z', 1, '{"old":6}', 903, 'old', 6);
INSERT INTO peer(id, name, approved, requested_at) VALUES
  ('SHA256:lazlo', 'lazlo', 1, 1), ('SHA256:stranger', 'stranger', 0, 1);
`)
	if err != nil {
		t.Fatal(err)
	}
}

type fakeUnits struct {
	known    []string
	disabled []string
}

func (f *fakeUnits) Disable(_ context.Context, unit string) (bool, error) {
	if !slices.Contains(f.known, unit) {
		return false, nil
	}

	f.disabled = append(f.disabled, unit)

	return true, nil
}

func newDB(t *testing.T) *sql.DB {
	t.Helper()

	conn, _, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "sync.db"), db.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	return conn
}

func hashFile(t *testing.T, path string) [32]byte {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return sha256.Sum256(data)
}

func TestImport(t *testing.T) {
	ctx := t.Context()
	psyncDir := t.TempDir()

	fixture(t, psyncDir)

	before := hashFile(t, filepath.Join(psyncDir, psyncimport.DatabaseName))

	conn := newDB(t)
	units := &fakeUnits{known: []string{"psync.service"}}
	opts := psyncimport.Options{
		PsyncStateDir: psyncDir,
		Units:         units,
		Now:           func() time.Time { return time.Unix(1000, 0) },
	}

	res, err := psyncimport.Import(ctx, conn, opts)
	if err != nil {
		t.Fatal(err)
	}

	if res.Outcome != psyncimport.Imported || len(res.Folders) != 2 || res.Rules != 3 {
		t.Fatalf("result: %+v", res)
	}

	if !slices.Equal(res.OptedOut, []string{"/home/u/Projects/old"}) ||
		!slices.Equal(res.Paused, []string{"/home/u/Side/notes"}) {
		t.Errorf("opt-outs %v, pauses %v", res.OptedOut, res.Paused)
	}

	if len(res.OldPeers) != 1 || res.OldPeers[0].Name != "lazlo" {
		t.Errorf("old peers: %+v", res.OldPeers)
	}

	if !slices.Equal(units.disabled, []string{"psync.service"}) ||
		!slices.Equal(res.Disabled, []string{"psync.service"}) {
		t.Errorf("disabled %v, reported %v", units.disabled, res.Disabled)
	}

	var paths []string

	rows, err := conn.QueryContext(ctx, `
SELECT f.path || '/' || p.name || ':' ||
       CASE WHEN o.project IS NULL THEN '' ELSE 'out' END ||
       CASE WHEN z.project IS NULL THEN '' ELSE 'paused' END
FROM project p JOIN parent_folder f ON f.id = p.folder
LEFT JOIN project_optout o ON o.project = p.id
LEFT JOIN project_pause z ON z.project = p.id ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}

	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}

		paths = append(paths, s)
	}

	_ = rows.Close()

	// Only the projects with a choice recorded come across; the rest are
	// found by the first scan.
	if !slices.Equal(paths, []string{"/home/u/Projects/old:out", "/home/u/Side/notes:paused"}) {
		t.Errorf("projects: %v", paths)
	}

	// The rules come across unstamped, and the daemon stamps them as its
	// own at start-up, keeping psync's modification time.
	store := rules.NewStore(conn, rules.WithSelf("SHA256:me"))

	n, err := store.Stamp(ctx)
	if err != nil || n != 3 {
		t.Fatalf("stamped %d: %v", n, err)
	}

	got, _, _, err := store.RowsAfter(ctx, 0, 10)
	if err != nil {
		t.Fatal(err)
	}

	var ids []string

	for _, r := range got {
		ids = append(ids, r.ID)

		// psync's rules are a person's (decision BM).
		if r.ModifiedBy != "SHA256:me" || r.ModifiedNS < 900 || r.Version["SHA256:me"] == 0 ||
			r.Owner != rules.OwnerPerson {
			t.Errorf("rule %s stamped as %+v", r.ID, r)
		}
	}

	slices.Sort(ids)

	if !slices.Equal(ids, []string{"r-global", "r-parent", "r-project"}) {
		t.Errorf("rules: %v", ids)
	}

	// A second run is a no-op, and psync's database was never written.
	res, err = psyncimport.Import(ctx, conn, opts)
	if err != nil || res.Outcome != psyncimport.AlreadyDone {
		t.Fatalf("second run: %+v, %v", res, err)
	}

	if len(units.disabled) != 1 {
		t.Errorf("the second run disabled units again: %v", units.disabled)
	}

	if hashFile(t, filepath.Join(psyncDir, psyncimport.DatabaseName)) != before {
		t.Error("psync's database changed")
	}
}

func TestImportWithoutPsync(t *testing.T) {
	conn := newDB(t)
	units := &fakeUnits{known: psyncimport.UnitsToDisable}

	res, err := psyncimport.Import(t.Context(), conn, psyncimport.Options{
		PsyncStateDir: t.TempDir(),
		Units:         units,
	})
	if err != nil || res.Outcome != psyncimport.NoPsync {
		t.Fatalf("%+v, %v", res, err)
	}

	// A machine that never ran psync has nothing to stop, and stays
	// unmarked, so that a psync database copied in later is still found.
	if len(units.disabled) != 0 || res.MarkerSet {
		t.Errorf("disabled %v, marker set %v", units.disabled, res.MarkerSet)
	}
}

func TestImportLeavesAFolderedDatabaseAlone(t *testing.T) {
	ctx := t.Context()
	psyncDir := t.TempDir()

	fixture(t, psyncDir)

	conn := newDB(t)

	_, err := conn.ExecContext(ctx, `
INSERT INTO parent_folder(folder_id, path, created_at) VALUES ('X', '/elsewhere', 'now')`)
	if err != nil {
		t.Fatal(err)
	}

	units := &fakeUnits{known: psyncimport.UnitsToDisable}

	res, err := psyncimport.Import(ctx, conn, psyncimport.Options{
		PsyncStateDir: psyncDir,
		Units:         units,
	})
	if err != nil || res.Outcome != psyncimport.NotEmpty || !res.MarkerSet {
		t.Fatalf("%+v, %v", res, err)
	}

	var n int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM rule`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d rules imported over an existing database: %v", n, err)
	}

	// psync ran here all the same, so the old daemons are stopped.
	if !strings.Contains(strings.Join(units.disabled, " "), "docat.service") {
		t.Errorf("disabled: %v", units.disabled)
	}
}
