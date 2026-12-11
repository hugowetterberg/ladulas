package scanner

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/db"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/rules"
)

// TestRealTree scans a copy of a real parent folder, such as ~/Projects, at
// the path in LADULAS_SYNC_TEST_TREE. It is opt-in because it reads, and partly
// writes, a tree outside the test's temporary directories: always point it
// at a copy. The test creates .ladulas-sync in it, and a file named
// ladulas-sync-realtree-test in the first project, which it removes afterwards.
//
// It checks that the index holds exactly what an independent walk of the
// tree says it should, that a rescan of the unchanged tree hashes nothing,
// and that edits, a same-size edit within a timestamp tick included, are
// found.
func TestRealTree(t *testing.T) {
	tree := os.Getenv("LADULAS_SYNC_TEST_TREE")
	if tree == "" {
		t.Skip("set LADULAS_SYNC_TEST_TREE to a copy of a parent folder to run")
	}

	ctx := t.Context()

	conn, _, err := db.Open(ctx, filepath.Join(t.TempDir(), "sync.db"), db.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	err = PrepareFolder(tree)
	if err != nil {
		t.Fatal(err)
	}

	ix := index.New(conn)
	store := rules.NewStore(conn)

	f, err := ix.AddFolder(ctx, "real", tree)
	if err != nil {
		t.Fatal(err)
	}

	sc := New(ix, store, WithByteRate(0), WithFileRate(0))

	start := time.Now()

	res, err := sc.ScanFolder(ctx, f)
	if err != nil {
		t.Fatal(err)
	}

	var files, hashed int

	for _, p := range res.Projects {
		hashed += p.Hashed

		for _, e := range p.Errors {
			t.Logf("%s: unreadable %q: %v", p.Project, e.Path, e.Err)
		}

		for _, r := range p.Rejected {
			t.Logf("%s: rejected %q: %v", p.Project, r.Path, r.Err)
		}

		if len(p.Collisions) > 0 {
			t.Logf("%s: case/normalisation collisions: %q", p.Project, p.Collisions)
		}
	}

	t.Logf("first scan: %d projects, %d files hashed in %v",
		len(res.Projects), hashed, time.Since(start))

	// An independent walk with the same rules must find exactly what was
	// indexed.
	for _, pr := range res.Projects {
		engine, err := store.Engine(ctx, f.FolderID, pr.Project)
		if err != nil {
			t.Fatal(err)
		}

		want := expectedPaths(t, filepath.Join(tree, pr.Project), engine)

		proj, err := ix.Project(ctx, f.ID, pr.Project)
		if err != nil {
			t.Fatal(err)
		}

		got, err := ix.Entries(ctx, proj.ID)
		if err != nil {
			t.Fatal(err)
		}

		for p := range want {
			if _, ok := got[p]; !ok && !pr.isUnstableOrError(p) {
				t.Errorf("%s: %q on disk but not indexed", pr.Project, p)
			}
		}

		for p, e := range got {
			if !e.Deleted && !want[p] {
				t.Errorf("%s: %q indexed but not expected", pr.Project, p)
			}

			if e.Kind == index.File {
				files++
			}
		}
	}

	t.Logf("%d files indexed", files)

	// A rescan of the unchanged tree trusts every settled stat. Files
	// written in the same tick as the first scan's clock are racy and
	// may be hashed once more, but nothing has changed.
	res, err = sc.ScanFolder(ctx, f)
	if err != nil {
		t.Fatal(err)
	}

	rehashed := 0

	for _, p := range res.Projects {
		rehashed += p.Hashed

		if len(p.Changes) > 0 {
			t.Errorf("%s: unchanged tree produced changes: %v", p.Project, p.Changes)
		}
	}

	t.Logf("rescan hashed %d files", rehashed)

	if len(res.Projects) == 0 {
		return
	}

	// Edits in the first project.
	proj := res.Projects[0].Project
	name := "ladulas-sync-realtree-test"
	full := filepath.Join(tree, proj, name)

	t.Cleanup(func() { _ = os.Remove(full) })

	err = os.WriteFile(full, []byte("aaaa"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	r := scanProject(t, sc, f, proj)
	wantChanges(t, r, map[string]Op{name: Created})

	// A same-size edit with the mtime put back. The ctime gives it away
	// here; on a filesystem with coarse timestamps, where the ctime
	// would not move either, the racy-timestamp rule does, since the
	// file was written just before the scan took its clock.
	info, err := os.Stat(full)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(full, []byte("bbbb"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	err = os.Chtimes(full, info.ModTime(), info.ModTime())
	if err != nil {
		t.Fatal(err)
	}

	r = scanProject(t, sc, f, proj)
	wantChanges(t, r, map[string]Op{name: Modified})

	err = os.Remove(full)
	if err != nil {
		t.Fatal(err)
	}

	r = scanProject(t, sc, f, proj)
	wantChanges(t, r, map[string]Op{name: Deleted})
}

func scanProject(t *testing.T, sc *Scanner, f index.Folder, name string) *Result {
	t.Helper()

	r, err := sc.ScanProject(t.Context(), f, name)
	if err != nil {
		t.Fatal(err)
	}

	return r
}

func (r *Result) isUnstableOrError(p string) bool {
	for _, u := range r.Unstable {
		if u == p {
			return true
		}
	}

	for _, e := range r.Errors {
		if p == e.Path || len(p) > len(e.Path) && p[:len(e.Path)+1] == e.Path+"/" {
			return true
		}
	}

	return false
}

// expectedPaths walks a project with filepath.WalkDir and applies the rules
// and path checks, as an independent account of what the index should hold.
func expectedPaths(t *testing.T, root string, engine *rules.Engine) map[string]bool {
	t.Helper()

	want := make(map[string]bool)

	err := filepath.WalkDir(root, func(full string, d fs.DirEntry, err error) error {
		if full == root {
			return nil
		}

		rel, relErr := filepath.Rel(root, full)
		if relErr != nil {
			return relErr
		}

		rel = filepath.ToSlash(rel)

		if err != nil {
			return nil //nolint:nilerr // reported by the scan itself
		}

		if pathsafe.CheckName(path.Base(rel)) != nil ||
			pathsafe.CheckMode(rel, d.Type()) != nil ||
			engine.Ignore.Self(rel, d.IsDir()).Matched {
			if d.IsDir() {
				return filepath.SkipDir
			}

			return nil
		}

		want[rel] = true

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return want
}
