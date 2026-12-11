package db

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestPruneBackupsAcrossPrefixes: psync's backups are counted and pruned
// with the ones named since, by their timestamps rather than their names.
func TestPruneBackupsAcrossPrefixes(t *testing.T) {
	dir := t.TempDir()

	for _, name := range []string{
		"psync-20261201T000000.000Z-before-a.db",
		"psync-20261203T000000.000Z-before-c.db",
		"sync-20261202T000000.000Z-before-b.db",
		"sync-20261204T000000.000Z-before-d.db",
		"notes.txt",
	} {
		err := os.WriteFile(filepath.Join(dir, name), nil, 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}

	err := pruneBackups(dir, 2)
	if err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}

	want := []string{"notes.txt", "psync-20261203T000000.000Z-before-c.db", "sync-20261204T000000.000Z-before-d.db"}
	if !slices.Equal(left, want) {
		t.Errorf("left %q, want %q", left, want)
	}
}
