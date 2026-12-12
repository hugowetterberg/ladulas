package resolve

import (
	"context"
	"slices"
	"testing"
)

// A vault:// reference that resolves, here from the cache, is reported with
// the address it resolved against and its path without the field; one that
// does not resolve is not.
func TestVaultSeen(t *testing.T) {
	dir := t.TempDir()

	if err := SaveConfig(dir, Config{DefaultVaultAddr: "https://vault.example", Cache: true}); err != nil {
		t.Fatal(err)
	}

	cache := NewMemoryStore()
	if err := cache.Put("vault.example/secret/prod/db.password", "x"); err != nil {
		t.Fatal(err)
	}

	var seen []string

	env, err := Load([]byte("A={{vault://secret/prod/db.password}}\n"), "",
		WithConfigDir(dir), WithCache(cache),
		WithVaultSeen(func(addr, path string) { seen = append(seen, addr+" "+path) }))
	if err != nil {
		t.Fatal(err)
	}

	if got := env.VaultAddr(); got != "https://vault.example" {
		t.Errorf("address %q", got)
	}

	if _, err := env.Resolve(context.Background()); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(seen, []string{"https://vault.example secret/prod/db"}) {
		t.Errorf("seen %v", seen)
	}

	addrs, err := ConfiguredVaultAddrs(dir)
	if err != nil || !slices.Equal(addrs, []string{"https://vault.example"}) {
		t.Errorf("configured addresses %v, %v", addrs, err)
	}
}
