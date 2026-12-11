package index_test

import (
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/sync/db"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
)

func newIndex(t *testing.T) *index.Index {
	t.Helper()

	conn, _, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "sync.db"),
		db.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	return index.New(conn)
}

func TestFoldersAndProjects(t *testing.T) {
	ctx := t.Context()
	ix := newIndex(t)

	f, err := ix.AddFolder(ctx, "shared-id", "/home/u/Projects")
	if err != nil {
		t.Fatal(err)
	}

	again, err := ix.AddFolder(ctx, "shared-id", "/home/u/Projects")
	if err != nil || again.ID != f.ID {
		t.Fatalf("re-adding a folder: %+v %v", again, err)
	}

	_, err = ix.AddFolder(ctx, "shared-id", "/elsewhere")
	if err == nil {
		t.Error("a folder ID was registered at two paths")
	}

	p, err := ix.Project(ctx, f.ID, "ladulas-sync")
	if err != nil {
		t.Fatal(err)
	}

	p2, err := ix.Project(ctx, f.ID, "ladulas-sync")
	if err != nil || p2.ID != p.ID {
		t.Fatalf("project not reused: %+v %v", p2, err)
	}

	_, err = ix.Project(ctx, f.ID, ".ladulas-sync")
	if !errors.Is(err, pathsafe.ErrReserved) {
		t.Errorf("reserved project name: %v", err)
	}
}

func TestApplyAndQuery(t *testing.T) {
	ctx := t.Context()
	ix := newIndex(t)

	f, err := ix.AddFolder(ctx, "id", "/p")
	if err != nil {
		t.Fatal(err)
	}

	p, err := ix.Project(ctx, f.ID, "proj")
	if err != nil {
		t.Fatal(err)
	}

	changes := []index.Change{}
	for _, path := range []string{"a", "a/x", "a/y/z", "a-b", "ab", "b", "A"} {
		changes = append(changes, index.Change{
			Entry:          index.Entry{Path: path, Kind: index.File, Hash: []byte{1}},
			ContentChanged: true,
		})
	}

	err = ix.Apply(ctx, p.ID, changes)
	if err != nil {
		t.Fatal(err)
	}

	under, err := ix.EntriesUnder(ctx, p.ID, "a")
	if err != nil {
		t.Fatal(err)
	}

	got := slices.Sorted(maps.Keys(under))
	if !slices.Equal(got, []string{"a", "a/x", "a/y/z"}) {
		t.Errorf("entries under a = %v", got)
	}

	e, err := ix.Entry(ctx, p.ID, "b")
	if err != nil {
		t.Fatal(err)
	}

	// A stat-only change keeps the sequence number; a content change
	// gets a new, higher one.
	e.Size = 10

	err = ix.Apply(ctx, p.ID, []index.Change{{Entry: e}})
	if err != nil {
		t.Fatal(err)
	}

	e2, err := ix.Entry(ctx, p.ID, "b")
	if err != nil || e2.Seq != e.Seq || e2.Size != 10 {
		t.Errorf("stat-only change: %+v %v", e2, err)
	}

	e2.Hash = []byte{2}

	err = ix.Apply(ctx, p.ID, []index.Change{{Entry: e2, ContentChanged: true}})
	if err != nil {
		t.Fatal(err)
	}

	e3, err := ix.Entry(ctx, p.ID, "b")
	if err != nil || e3.Seq <= e.Seq {
		t.Errorf("content change: %+v %v", e3, err)
	}

	// Untracking removes the row and leaves no tombstone.
	err = ix.Apply(ctx, p.ID, []index.Change{{Entry: index.Entry{Path: "ab"}, Untrack: true}})
	if err != nil {
		t.Fatal(err)
	}

	_, err = ix.Entry(ctx, p.ID, "ab")
	if !errors.Is(err, index.ErrNotFound) {
		t.Errorf("untracked entry: %v", err)
	}

	coll, err := ix.Collisions(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}

	if len(coll) != 1 || !slices.Equal(coll[0], []string{"A", "a"}) {
		t.Errorf("collisions = %q", coll)
	}
}
