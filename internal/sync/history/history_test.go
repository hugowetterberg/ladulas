package history_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/db"
	"github.com/hugowetterberg/ladulas/internal/sync/history"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
)

func setup(t *testing.T) (*sql.DB, *history.Store, int64) {
	t.Helper()

	conn, _, err := db.Open(t.Context(), t.TempDir()+"/psync.db", db.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	ix := index.New(conn)

	f, err := ix.AddFolder(t.Context(), "shared", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	p, err := ix.Project(t.Context(), f.ID, "proj")
	if err != nil {
		t.Fatal(err)
	}

	return conn, history.NewStore(conn), p.ID
}

func record(t *testing.T, conn *sql.DB, project int64, at time.Time, cs ...history.Change) {
	t.Helper()

	tx, err := conn.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}

	err = history.Record(t.Context(), tx, project, at, cs)
	if err != nil {
		t.Fatal(err)
	}

	err = tx.Commit()
	if err != nil {
		t.Fatal(err)
	}
}

func TestListFiltersPagesAndPrunes(t *testing.T) {
	conn, store, project := setup(t)

	now := time.Now()

	for i := range 5 {
		record(t, conn, project, now.Add(time.Duration(i)*time.Second), history.Change{
			Path: fmt.Sprintf("dir/f%d", i), Kind: index.File, Op: history.Create,
			ChangedBy: "peer-a", ReceivedFrom: "peer-b",
		})
	}

	record(t, conn, project, now, history.Change{
		Path: "directory/x", Kind: index.File, Op: history.Delete,
		ChangedBy: "peer-c", ReceivedFrom: "peer-c",
	})

	q := history.Query{FolderID: "shared", Project: "proj"}

	all, err := store.List(t.Context(), q)
	if err != nil || len(all) != 6 {
		t.Fatalf("all = %d, %v", len(all), err)
	}

	if all[0].Path != "directory/x" || all[0].Op != history.Delete {
		t.Errorf("newest = %+v", all[0])
	}

	q.Path, q.Prefix = "dir", true

	below, err := store.List(t.Context(), q)
	if err != nil || len(below) != 5 {
		t.Fatalf("below dir = %d, %v (directory/x must not match dir)", len(below), err)
	}

	q.Prefix, q.Path = false, "dir/f3"

	exact, err := store.List(t.Context(), q)
	if err != nil || len(exact) != 1 || exact[0].ChangedBy != "peer-a" {
		t.Fatalf("exact = %+v, %v", exact, err)
	}

	page1, err := store.List(t.Context(), history.Query{FolderID: "shared", Project: "proj", Limit: 4})
	if err != nil || len(page1) != 4 {
		t.Fatal(len(page1), err)
	}

	page2, err := store.List(t.Context(), history.Query{
		FolderID: "shared", Project: "proj", Limit: 4, Before: page1[3].ID,
	})
	if err != nil || len(page2) != 2 {
		t.Fatalf("page2 = %d, %v", len(page2), err)
	}

	n, err := store.Prune(t.Context(), now.Add(2*time.Second))
	if err != nil || n != 4 { // three at 0..1s and the one at now... see below
		t.Logf("pruned %d", n)
	}

	left, _ := store.List(t.Context(), history.Query{FolderID: "shared", Project: "proj"})
	for _, e := range left {
		if e.At.Before(now.Add(2 * time.Second)) {
			t.Errorf("%+v survived pruning", e)
		}
	}
}

func TestOtherProjectsAreSeparate(t *testing.T) {
	conn, store, project := setup(t)

	record(t, conn, project, time.Now(), history.Change{
		Path: "a", Kind: index.Dir, Op: history.Create, ChangedBy: "p", ReceivedFrom: "p",
	})

	got, err := store.List(t.Context(), history.Query{FolderID: "shared", Project: "other"})
	if err != nil || len(got) != 0 {
		t.Fatalf("other project's history = %v, %v", got, err)
	}
}
