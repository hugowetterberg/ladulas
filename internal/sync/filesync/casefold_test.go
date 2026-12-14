package filesync_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
)

// foldingOptions makes a peer behave as if its volume folded names, as a
// Mac's does, on a test volume that does not (decision BZ).
func foldingOptions() filesync.Options {
	opts := firstSyncOptions
	opts.FoldsNames = func(string) bool { return true }

	return opts
}

// A peer's path that differs only in case from a different one here is not
// applied on a volume that folds names: this machine's file stays, the
// peer's is kept as a conflict with its content, and restoring it into the
// path is refused.
func TestACaseVariantNeverReplacesTheFileHere(t *testing.T) {
	// The peer that holds both names needs a volume that can; on a Mac every
	// peer of this test is on the folding one, and FoldsNames is real there.
	if volumeFolds(t) {
		t.Skip("this volume folds names, so no peer here can hold both")
	}

	linux := startPeer(t, "linux", firstSyncOptions)
	mac := startPeer(t, "mac", foldingOptions())

	pairAll(t, linux, mac)

	linux.write("proj/notes.txt", "the lower-case file\n")
	linux.write("proj/docs/old.txt", "under the lower-case one\n")
	linux.scan()

	eventually(t, "notes.txt and docs/old.txt to reach the mac", func() bool {
		return mac.exists("proj/notes.txt") && mac.exists("proj/docs/old.txt")
	})

	linux.write("proj/Notes.txt", "the upper-case file\n")
	linux.write("proj/Docs/new.txt", "under a capitalised directory\n")
	linux.scan()

	var conflicts []filesync.Conflict

	eventually(t, "the clashes to be kept as conflicts on the mac", func() bool {
		var err error

		conflicts, err = mac.Daemon.Sync().Conflicts(t.Context(), true)
		if err != nil {
			t.Fatal(err)
		}

		return len(conflicts) >= 2
	})

	if got := mac.read("proj/notes.txt"); got != "the lower-case file\n" {
		t.Errorf("the mac's notes.txt is %q: a case variant replaced it", got)
	}

	if mac.exists("proj/Notes.txt") && mac.read("proj/Notes.txt") != "the lower-case file\n" {
		t.Error("Notes.txt was written over notes.txt")
	}

	reasons := map[string]filesync.Conflict{}
	for _, c := range conflicts {
		reasons[c.Path] = c
	}

	stored, ok := reasons["Notes.txt"]
	if !ok || stored.Reason != filesync.ConflictCase || !stored.Stored {
		t.Fatalf("no stored case conflict for Notes.txt: %+v", conflicts)
	}

	if _, ok := reasons["Docs"]; !ok {
		if _, ok := reasons["Docs/new.txt"]; !ok {
			t.Errorf("no case conflict for the Docs directory or the file under it: %+v", conflicts)
		}
	}

	// The linux machine keeps both.
	if linux.read("proj/Notes.txt") != "the upper-case file\n" || linux.read("proj/notes.txt") != "the lower-case file\n" {
		t.Error("the machine that can hold both lost one")
	}

	_, err := mac.Daemon.Sync().ResolveConflict(t.Context(), stored.ID, filesync.RestoreLoser)
	if err == nil || !strings.Contains(err.Error(), "only in case") {
		t.Errorf("restoring the peer's Notes.txt over notes.txt: %v, want a refusal", err)
	}

	if got := mac.read("proj/notes.txt"); got != "the lower-case file\n" {
		t.Errorf("after the refused restore notes.txt is %q", got)
	}

	if _, err := os.Stat(mac.path("proj/notes.txt")); err != nil {
		t.Error(err)
	}
}

// volumeFolds reports whether the test's temporary volume treats names that
// differ only in case as one.
func volumeFolds(t *testing.T) bool {
	t.Helper()

	dir := t.TempDir()

	err := os.WriteFile(filepath.Join(dir, "Fold-Probe"), nil, 0o644)
	if err != nil {
		t.Fatal(err)
	}

	_, err = os.Stat(filepath.Join(dir, "fold-probe"))

	return err == nil
}
