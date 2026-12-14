package resolve

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeVault is a KV v2 mount that answers secret/prod/db with fields, for a
// request carrying the token in ~/.vault-token, which it puts in a home of
// its own. It returns the address.
func fakeVault(t *testing.T, fields map[string]string) string {
	t.Helper()

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("VAULT_TOKEN", "")

	if err := os.WriteFile(filepath.Join(home, ".vault-token"), []byte("hvs.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("X-Vault-Token") != "hvs.test":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"errors":["permission denied"]}`))
		case r.URL.Path != "/v1/secret/data/prod/db":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"errors":[]}`))
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"data": fields},
			})
		}
	}))

	t.Cleanup(server.Close)

	return server.URL
}

// A resolution reads Vault over its HTTP API with the token `vault login`
// left behind, and needs no vault command on the PATH.
func TestVaultIsReadWithoutTheVaultCommand(t *testing.T) {
	addr := fakeVault(t, map[string]string{"password": "s3cret"})
	t.Setenv("PATH", t.TempDir())

	r := &resolver{}

	fields, err := r.vaultGet(context.Background(), "secret", "prod/db", addr)
	if err != nil {
		t.Fatal(err)
	}

	if fields["password"] != "s3cret" {
		t.Errorf("fields %v", fields)
	}

	_, err = r.vaultGet(context.Background(), "secret", "prod/missing", addr)
	if err == nil || !strings.Contains(err.Error(), "no secret there") {
		t.Errorf("a missing path: %v", err)
	}
}

// A refused token says what usually fixes it, and no token at all says how
// to get one.
func TestVaultSaysWhyItRefused(t *testing.T) {
	addr := fakeVault(t, nil)

	t.Setenv("VAULT_TOKEN", "hvs.expired")

	r := &resolver{}

	_, err := r.vaultGet(context.Background(), "secret", "prod/db", addr)
	if err == nil || !strings.Contains(err.Error(), "permission denied") ||
		!strings.Contains(err.Error(), "vault login") {
		t.Errorf("a refused token: %v", err)
	}

	t.Setenv("VAULT_TOKEN", "")
	t.Setenv("HOME", t.TempDir())

	_, err = r.vaultGet(context.Background(), "secret", "prod/db", addr)
	if err == nil || !strings.Contains(err.Error(), "no Vault token") {
		t.Errorf("no token: %v", err)
	}
}

// A token_helper in the vault command's configuration is asked for the
// token, as the command would ask it, ahead of ~/.vault-token.
func TestVaultAsksTheConfiguredTokenHelper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake helper is a shell script")
	}

	addr := fakeVault(t, map[string]string{"password": "from-helper"})
	home, _ := os.UserHomeDir()

	// The file the default helper keeps says something else, so the test
	// can tell which was used.
	if err := os.WriteFile(filepath.Join(home, ".vault-token"), []byte("hvs.stale\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	helper := filepath.Join(t.TempDir(), "vault-token-helper")
	// It answers only when told which Vault, as a helper that keeps a token
	// per address does.
	script := "#!/bin/sh\n[ \"$1\" = get ] && [ \"$VAULT_ADDR\" = \"" + addr + "\" ] && echo hvs.test\n"

	if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	config := "token_helper = \"" + helper + "\"\n"
	if err := os.WriteFile(filepath.Join(home, ".vault"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}

	r := &resolver{}

	fields, err := r.vaultGet(context.Background(), "secret", "prod/db", addr)
	if err != nil {
		t.Fatal(err)
	}

	if fields["password"] != "from-helper" {
		t.Errorf("fields %v", fields)
	}
}
