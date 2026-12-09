package keystore_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/hugowetterberg/ladulas/pkg/keystore"
)

// Secrets survive a reopen, replace by name, and are listed by prefix without
// their values (decision BD).
func TestSecretsAreKeptByName(t *testing.T) {
	vault, opts := newVault(t)

	if _, err := vault.Secret("db/password"); !errors.Is(err, keystore.ErrSecretNotFound) {
		t.Fatalf("a new store holds a secret: %v", err)
	}

	for name, value := range map[string]string{
		"db/password": "one", "db/user": "app", "api/token": "t",
	} {
		if err := vault.PutSecret(name, value); err != nil {
			t.Fatalf("put %s: %v", name, err)
		}
	}

	if err := vault.PutSecret("db/password", "two"); err != nil {
		t.Fatalf("replace: %v", err)
	}

	written, err := vault.PutSecrets(map[string]string{
		"db/password": "imported", "new/one": "n",
	}, false)
	if err != nil || written != 1 {
		t.Fatalf("put several: %d, %v", written, err)
	}

	reopened, err := keystore.Open(opts)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}

	if got, _ := reopened.Secret("db/password"); got != "two" {
		t.Errorf("db/password is %q after a reopen", got)
	}

	if got := reopened.SecretNames("db/"); !slices.Equal(got, []string{"db/password", "db/user"}) {
		t.Errorf("names under db/: %v", got)
	}

	if err := reopened.DeleteSecret("db/user"); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if err := reopened.DeleteSecret("db/user"); !errors.Is(err, keystore.ErrSecretNotFound) {
		t.Errorf("a second delete: %v", err)
	}

	if got := reopened.SecretNames(""); !slices.Equal(got, []string{"api/token", "db/password", "new/one"}) {
		t.Errorf("every name: %v", got)
	}
}
