package keystore_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/pkg/keystore"
)

func TestNormalizeVault(t *testing.T) {
	for in, want := range map[string]string{
		"https://Vault.Example:443/": "https://vault.example",
		"HTTPS://vault.example":      "https://vault.example",
		"http://127.0.0.1:8200":      "http://127.0.0.1:8200",
		"http://vault.example:80":    "http://vault.example",
		" https://vault.example/x/ ": "https://vault.example/x",
	} {
		if got := keystore.NormalizeVaultAddr(in); got != want {
			t.Errorf("address %q: %q, want %q", in, got, want)
		}
	}

	for in, want := range map[string]string{
		"vault://secret/prod/":         "secret/prod/",
		"{{vault://secret//prod/db}}":  "secret/prod/db",
		"vault://secret/prod/db#pw":    "secret/prod/db",
		"/secret/prod/db":              "secret/prod/db",
		"secret/example.com/db":        "secret/example.com/db",
		" vault://secret///a//b/ ":     "secret/a/b/",
		"{{ vault://secret/prod/db }}": "secret/prod/db",
	} {
		if got := keystore.NormalizeVaultPath(in); got != want {
			t.Errorf("path %q: %q, want %q", in, got, want)
		}
	}

	for in, want := range map[string]string{
		"vault://secret/prod/db.password":      "secret/prod/db",
		"{{vault://secret//prod/db.password}}": "secret/prod/db",
		"vault://kv/elephant#client_secret":    "kv/elephant",
		"vault://secret/a.b/c#f":               "secret/a.b/c",
		"local://secret/prod/db":               "",
		"vault://nomount":                      "",
	} {
		got, ok := keystore.VaultRefPath(in)
		if got != want || ok != (want != "") {
			t.Errorf("reference %q: %q %v, want %q", in, got, ok, want)
		}
	}
}

// A Vault mark covers paths at its own address, and at an address nothing
// configured names; a folder covers what is below it and nothing beside it.
func TestVaultMarksCover(t *testing.T) {
	marks := keystore.StrictMarks{
		Names: []string{"db/root"},
		Vault: []keystore.VaultMark{
			{Addr: "https://vault.example", Path: "secret/prod/"},
			{Addr: "https://vault.example", Path: "secret/dev/db"},
		},
	}

	refs := []string{
		"vault://secret/prod/eu/db.password",
		"{{vault://secret/production/db.password}}",
		"vault://secret/dev/db.user",
		"vault://secret/dev/dbx.user",
		"local://db/root",
	}

	got := marks.StrictReferencesAt("https://VAULT.example:443", refs)
	want := []string{"vault://secret/prod/eu/db.password", "vault://secret/dev/db.user", "local://db/root"}

	if !slices.Equal(got, want) {
		t.Errorf("at the marked address: %v, want %v", got, want)
	}

	if got := marks.StrictReferencesAt("https://other.example", refs); !slices.Equal(got, []string{"local://db/root"}) {
		t.Errorf("at another address: %v", got)
	}

	if got := marks.StrictReferencesAt("", refs); !slices.Equal(got, want) {
		t.Errorf("at an unknown address: %v, want %v", got, want)
	}
}

func TestVaultMarksAndSeenPathsAreKept(t *testing.T) {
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

	if err := v.MarkVaultStrict("https://vault.example/", "vault://secret//prod/"); err != nil {
		t.Fatal(err)
	}

	if err := v.MarkVaultStrict("https://vault.example", "secret/prod/"); err != nil {
		t.Fatal(err)
	}

	if err := v.MarkVaultStrict("", "secret/prod/"); err == nil {
		t.Error("a mark without an address was accepted")
	}

	if err := v.MarkVaultStrict("vault.example", "secret/prod/"); err == nil {
		t.Error("a mark at something that is not a URL was accepted")
	}

	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

	if err := v.SeeVaultPaths("https://vault.example", []string{"secret/prod/db", "secret/dev/db", "secret/prod/db"}, t0); err != nil {
		t.Fatal(err)
	}

	if err := v.SeeVaultPaths("https://vault.example", []string{"secret/prod/db"}, t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}

	again, err := keystore.Open(opts)
	if err != nil {
		t.Fatal(err)
	}

	marks := again.StrictMarks()
	if !slices.Equal(marks.Vault, []keystore.VaultMark{{Addr: "https://vault.example", Path: "secret/prod/"}}) {
		t.Fatalf("marks %+v", marks.Vault)
	}

	seen := again.SeenVaultPaths()
	if len(seen) != 2 || seen[0].Path != "secret/dev/db" || seen[1].Path != "secret/prod/db" ||
		!seen[1].LastSeen.Equal(t0.Add(2*time.Hour)) || !seen[0].LastSeen.Equal(t0) {
		t.Fatalf("seen %+v", seen)
	}

	if err := again.UnmarkVaultStrict("https://vault.example", "secret/prod/"); err != nil {
		t.Fatal(err)
	}

	if err := again.UnmarkVaultStrict("https://vault.example", "secret/prod/"); !errors.Is(err, keystore.ErrNotStrict) {
		t.Errorf("lifting a mark twice: %v", err)
	}
}

// Past the cap, the path read longest ago goes.
func TestSeenVaultPathsAreCapped(t *testing.T) {
	v, err := keystore.Create(keystore.Options{
		Dir:              t.TempDir(),
		Keyring:          keystore.NoKeyring{},
		Passphrase:       staticPassphrase(testPassphrase),
		ScryptWorkFactor: 10,
	})
	if err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

	paths := make([]string, keystore.MaxSeenVaultPaths)
	for i := range paths {
		paths[i] = fmt.Sprintf("secret/p%05d", i)
	}

	if err := v.SeeVaultPaths("https://vault.example", paths[1:], t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	if err := v.SeeVaultPaths("https://vault.example", paths[:1], t0); err != nil {
		t.Fatal(err)
	}

	if err := v.SeeVaultPaths("https://vault.example", []string{"secret/new"}, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	seen := v.SeenVaultPaths()
	if len(seen) != keystore.MaxSeenVaultPaths {
		t.Fatalf("%d seen", len(seen))
	}

	if slices.ContainsFunc(seen, func(s keystore.SeenVaultPath) bool { return s.Path == paths[0] }) {
		t.Error("the oldest path was kept")
	}
}

// Forgetting a path, a folder or an address drops what was seen there and
// nothing else, and leaves every mark where it was.
func TestForgetVaultPathsKeepsMarks(t *testing.T) {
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

	const a, b = "https://vault.example", "https://other.example"

	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

	for addr, paths := range map[string][]string{
		a: {"secret/prod/db", "secret/prod/eu/kafka", "secret/production", "secret/dev/db"},
		b: {"secret/prod/db"},
	} {
		if err := v.SeeVaultPaths(addr, paths, t0); err != nil {
			t.Fatal(err)
		}
	}

	if err := v.MarkVaultStrict(a, "secret/prod/"); err != nil {
		t.Fatal(err)
	}

	paths := func() []string {
		var out []string
		for _, s := range v.SeenVaultPaths() {
			out = append(out, s.Addr+" "+s.Path)
		}

		return out
	}

	if n, err := v.ForgetVaultPaths(a+"/", "vault://secret/prod/"); err != nil || n != 2 {
		t.Fatalf("forgot %d: %v", n, err)
	}

	want := []string{b + " secret/prod/db", a + " secret/dev/db", a + " secret/production"}
	if got := paths(); !slices.Equal(got, want) {
		t.Errorf("after the folder: %v, want %v", got, want)
	}

	if !slices.Equal(v.StrictMarks().Vault, []keystore.VaultMark{{Addr: a, Path: "secret/prod/"}}) {
		t.Errorf("forgetting touched the marks: %+v", v.StrictMarks().Vault)
	}

	if got := v.StrictMarks().StrictReferencesAt(a, []string{"vault://secret/prod/db.password"}); len(got) != 1 {
		t.Error("a forgotten path under a mark is no longer strict")
	}

	if n, err := v.ForgetVaultPaths(a, "secret/dev/db"); err != nil || n != 1 {
		t.Fatalf("forgot %d: %v", n, err)
	}

	if n, err := v.ForgetVaultPaths(a, "secret/nothing"); err != nil || n != 0 {
		t.Errorf("forgetting what was never seen: %d, %v", n, err)
	}

	if n, err := v.ForgetVaultPaths(b, ""); err != nil || n != 1 {
		t.Fatalf("forgot %d at the address: %v", n, err)
	}

	if got := paths(); !slices.Equal(got, []string{a + " secret/production"}) {
		t.Errorf("left %v", got)
	}

	if _, err := v.ForgetVaultPaths("", "secret/production"); err == nil {
		t.Error("forgot without an address")
	}

	again, err := keystore.Open(opts)
	if err != nil {
		t.Fatal(err)
	}

	if seen := again.SeenVaultPaths(); len(seen) != 1 {
		t.Errorf("what was forgotten came back: %+v", seen)
	}
}
