package identity_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/sync/identity"
)

func TestLoadOrCreate(t *testing.T) {
	dir := t.TempDir()

	id, err := identity.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}

	if len(id.ID) != identity.IDLength {
		t.Fatalf("ID %q has length %d", id.ID, len(id.ID))
	}

	info, err := os.Stat(filepath.Join(dir, identity.KeyFile))
	if err != nil {
		t.Fatal(err)
	}

	if info.Mode().Perm() != 0o600 {
		t.Errorf("key mode is %v, want 0600", info.Mode().Perm())
	}

	again, err := identity.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}

	if again.ID != id.ID {
		t.Errorf("reloaded ID %s, want %s", again.ID, id.ID)
	}

	// Losing the certificate re-issues it for the same key, so the
	// identity survives.
	err = os.Remove(filepath.Join(dir, identity.CertFile))
	if err != nil {
		t.Fatal(err)
	}

	reissued, err := identity.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}

	if reissued.ID != id.ID {
		t.Errorf("re-issued certificate changed the ID to %s", reissued.ID)
	}

	other, err := identity.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	if other.ID == id.ID {
		t.Error("two machines got the same ID")
	}
}

func TestLoadTightensKeyMode(t *testing.T) {
	dir := t.TempDir()

	_, err := identity.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}

	keyPath := filepath.Join(dir, identity.KeyFile)

	err = os.Chmod(keyPath, 0o644)
	if err != nil {
		t.Fatal(err)
	}

	_, err = identity.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}

	if info.Mode().Perm() != 0o600 {
		t.Errorf("key mode is %v, want 0600", info.Mode().Perm())
	}
}

func TestParseID(t *testing.T) {
	id, err := identity.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	for _, in := range []string{
		id.ID,
		identity.Format(id.ID),
		"  " + identity.Format(id.ID),
	} {
		got, err := identity.ParseID(in)
		if err != nil {
			t.Errorf("ParseID(%q): %v", in, err)

			continue
		}

		if got != id.ID {
			t.Errorf("ParseID(%q) = %q, want %q", in, got, id.ID)
		}
	}

	lower, err := identity.ParseID(strings.ToLower(identity.Format(id.ID)))
	if err != nil || lower != id.ID {
		t.Errorf("lower-case ID not accepted: %v", err)
	}

	for _, bad := range []string{"", "ABCD", id.ID[:51] + "1", id.ID + "A"} {
		_, err := identity.ParseID(bad)
		if !errors.Is(err, identity.ErrInvalidID) {
			t.Errorf("ParseID(%q) = %v, want ErrInvalidID", bad, err)
		}
	}
}
