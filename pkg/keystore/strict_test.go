package keystore_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/hugowetterberg/ladulas/pkg/keystore"
)

// A folder covers every secret below it at any depth and nothing beside it;
// a name covers itself; only local:// references are strict.
func TestStrictMarksCover(t *testing.T) {
	marks := keystore.StrictMarks{Folders: []string{"prod/"}, Names: []string{"db/root"}}

	for name, want := range map[string]bool{
		"prod/db":          true,
		"prod/eu/db/token": true,
		"production/db":    false,
		"db/root":          true,
		"db/rootless":      false,
		"dev/db":           false,
	} {
		if got := marks.Covers(name); got != want {
			t.Errorf("%s: strict %v, want %v", name, got, want)
		}
	}

	got := marks.StrictReferences([]string{
		"local://dev/x", "local://prod/eu/key", "{{local://db/root}}", "vault://prod/db#pw",
	})
	if !slices.Equal(got, []string{"local://prod/eu/key", "local://db/root"}) {
		t.Errorf("strict references %v", got)
	}
}

// Marks are kept in the store, survive reopening it, and come off one at a
// time.
func TestStrictMarksAreKept(t *testing.T) {
	opts := keystore.Options{
		Dir:              t.TempDir(),
		Keyring:          keystore.NoKeyring{},
		Passphrase:       staticPassphrase(testPassphrase),
		ScryptWorkFactor: 10,
	}

	v, err := keystore.Create(opts)
	if err != nil {
		t.Fatal(err)
	}

	for _, target := range []string{"prod/", "db/root", "prod/"} {
		if err := v.MarkStrict(target); err != nil {
			t.Fatalf("mark %s: %v", target, err)
		}
	}

	if err := v.MarkStrict(""); err == nil {
		t.Error("an empty mark was accepted")
	}

	again, err := keystore.Open(opts)
	if err != nil {
		t.Fatal(err)
	}

	marks := again.StrictMarks()
	if !slices.Equal(marks.Folders, []string{"prod/"}) || !slices.Equal(marks.Names, []string{"db/root"}) {
		t.Fatalf("marks %+v", marks)
	}

	if !again.IncludesStrict([]string{"local://prod/a"}) || again.IncludesStrict([]string{"local://dev/a"}) {
		t.Error("IncludesStrict does not follow the marks")
	}

	if err := again.UnmarkStrict("prod/"); err != nil {
		t.Fatal(err)
	}

	if err := again.UnmarkStrict("prod/"); !errors.Is(err, keystore.ErrNotStrict) {
		t.Errorf("lifting a mark twice: %v", err)
	}

	if again.IncludesStrict([]string{"local://prod/a"}) {
		t.Error("a lifted folder still covers")
	}
}
