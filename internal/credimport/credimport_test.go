package credimport_test

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/credimport"
	"github.com/hugowetterberg/ladulas/internal/toolrules"
	"github.com/hugowetterberg/ladulas/pkg/keystore"
)

func write(t *testing.T, path, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// seal encrypts a value the way ttrun's store does.
func seal(t *testing.T, key []byte, value string) string {
	t.Helper()

	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}

	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}

	return "v1." + base64.RawURLEncoding.EncodeToString(gcm.Seal(nonce, nonce, []byte(value), nil))
}

type fixture struct {
	src    *credimport.Sources
	target credimport.Target
	vault  *keystore.Vault
}

func newFixture(t *testing.T) fixture {
	t.Helper()

	home := t.TempDir()
	key := make([]byte, 32)

	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}

	ttrun := filepath.Join(home, "ttrun")
	docat := filepath.Join(home, "docat")

	write(t, filepath.Join(ttrun, "secrets.yaml"), "key_id: k1\nvalues:\n"+
		"  db/password: "+seal(t, key, "hunter2")+"\n"+
		"  db/user: "+seal(t, key, "app")+"\n")
	write(t, filepath.Join(ttrun, "config.json"), `{"default_vault_addr": "https://vault.example"}`)
	write(t, filepath.Join(ttrun, "profiles.yaml"), "stage:\n  variables:\n    host: db.stage\n")
	write(t, filepath.Join(ttrun, "cache.yaml"), "key_id: k1\n")
	write(t, filepath.Join(ttrun, "known_hosts"), "horatio:22022 ssh-ed25519 AAAA\n")

	write(t, filepath.Join(docat, "hpc", "rules.json"), `{"rules": [
		{"id": "gh-read", "match": {"command": "gh", "argv": ["pr", "view", "**"]}, "class": "read-only"},
		{"id": "chat", "match": {"kind": "chat"}, "effect": "allow"}
	]}`)
	write(t, filepath.Join(docat, "hpc", "commands.json"), `{"commands": {"gh": {}}}`)
	write(t, filepath.Join(docat, "hpc", "mcp.json"), `{"mcpServers": {}}`)
	write(t, filepath.Join(docat, "hpc", "tokens", "grafana.json"), `{"access_token": "x"}`)
	write(t, filepath.Join(docat, "hpc", "cpcs.json"), `{"cpcs": {"guppy": {"address": "a"}}}`)
	write(t, filepath.Join(docat, "cpc", "peers.json"), `{"peers": [{"name": "horatio"}]}`)

	opts := keystore.Options{
		Dir:              t.TempDir(),
		Keyring:          &keystore.MemoryKeyring{},
		Passphrase:       func(string, bool) ([]byte, error) { return []byte("correct horse"), nil },
		InstanceName:     "test",
		ScryptWorkFactor: 10,
	}

	vault, err := keystore.Create(opts)
	if err != nil {
		t.Fatal(err)
	}

	config := t.TempDir()

	tools, err := toolrules.Open(filepath.Join(config, toolrules.FileName), "")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = tools.Close()
	})

	rulesKey, err := vault.DerivedKey(toolrules.KeyLabel)
	if err != nil {
		t.Fatal(err)
	}

	if err := tools.Load(rulesKey); err != nil {
		t.Fatal(err)
	}

	return fixture{
		src: &credimport.Sources{
			TtrunDir: ttrun,
			DocatDir: docat,
			TtrunKey: func() (credimport.TtrunKey, error) {
				return credimport.TtrunKey{ID: "k1", Key: key}, nil
			},
		},
		target: credimport.Target{
			Vault:            vault,
			SecretsConfigDir: filepath.Join(config, "secrets"),
			BrokerDir:        filepath.Join(config, "broker"),
			Tools:            tools,
			Now:              func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) },
		},
		vault: vault,
	}
}

// The first run brings everything across and records it; the second does
// nothing; the sources are untouched; a secret already in the store is kept.
func TestTheImportRunsOnceAndKeepsWhatIsThere(t *testing.T) {
	f := newFixture(t)

	if err := f.vault.PutSecret("db/user", "mine"); err != nil {
		t.Fatal(err)
	}

	before, err := os.ReadFile(filepath.Join(f.src.TtrunDir, "secrets.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	records, err := credimport.Run(f.src, f.target)
	if err != nil {
		t.Fatalf("import: %v", err)
	}

	if len(records) != 2 {
		t.Fatalf("%d records", len(records))
	}

	if got, _ := f.vault.Secret("db/password"); got != "hunter2" {
		t.Errorf("db/password is %q", got)
	}

	if got, _ := f.vault.Secret("db/user"); got != "mine" {
		t.Errorf("a secret already in the store was overwritten with %q", got)
	}

	for _, path := range []string{
		filepath.Join(f.target.SecretsConfigDir, "config.json"),
		filepath.Join(f.target.SecretsConfigDir, "profiles.yaml"),
		filepath.Join(f.target.BrokerDir, "commands.json"),
		filepath.Join(f.target.BrokerDir, "mcp.json"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}

	if _, ok := f.vault.BrokerToken("grafana"); !ok {
		t.Error("the grafana token is not in the store")
	}

	rules := f.target.Tools.Rules()
	if len(rules) != 1 || rules[0].ID != "gh-read" {
		t.Errorf("rules: %v", rules)
	}

	docat := f.vault.CredentialImport(credimport.SourceDocat)
	if !slices.Contains(docat.GetOldPairings(), "docat CPC guppy (an agent machine)") ||
		!slices.Contains(docat.GetOldPairings(), "docat HPC horatio (a trusted machine)") {
		t.Errorf("docat's old pairings: %v", docat.GetOldPairings())
	}

	if !slices.ContainsFunc(docat.GetLeft(), func(s string) bool {
		return strings.HasPrefix(s, "docat rule chat:")
	}) {
		t.Errorf("the chat rule is not listed as left: %v", docat.GetLeft())
	}

	ttrun := f.vault.CredentialImport(credimport.SourceTtrun)
	if !slices.Contains(ttrun.GetOldPairings(), "ttrun server horatio:22022") {
		t.Errorf("ttrun's old pairings: %v", ttrun.GetOldPairings())
	}

	for _, line := range append(ttrun.GetImported(), ttrun.GetLeft()...) {
		if strings.Contains(line, "hunter2") {
			t.Errorf("a record carries a value: %q", line)
		}
	}

	again, err := credimport.Run(f.src, f.target)
	if err != nil || len(again) != 0 {
		t.Errorf("a second run wrote %d records: %v", len(again), err)
	}

	after, err := os.ReadFile(filepath.Join(f.src.TtrunDir, "secrets.yaml"))
	if err != nil || string(after) != string(before) {
		t.Error("the source was changed")
	}
}

// A key that cannot be read leaves no record, so the next unlock tries again,
// and the other source is imported regardless.
func TestAFailedSourceIsTriedAgain(t *testing.T) {
	f := newFixture(t)

	key := f.src.TtrunKey
	f.src.TtrunKey = func() (credimport.TtrunKey, error) {
		return credimport.TtrunKey{}, os.ErrPermission
	}

	records, err := credimport.Run(f.src, f.target)
	if err == nil || len(records) != 1 || records[0].GetSource() != credimport.SourceDocat {
		t.Fatalf("got %d records and %v", len(records), err)
	}

	if f.vault.CredentialImport(credimport.SourceTtrun) != nil {
		t.Fatal("a failed import was recorded")
	}

	f.src.TtrunKey = key

	records, err = credimport.Run(f.src, f.target)
	if err != nil || len(records) != 1 || records[0].GetSource() != credimport.SourceTtrun {
		t.Fatalf("the retry: %d records and %v", len(records), err)
	}
}

// A machine with neither tool records nothing, so either can turn up later.
func TestAMissingSourceIsNotRecorded(t *testing.T) {
	f := newFixture(t)
	f.src.TtrunDir = filepath.Join(t.TempDir(), "none")
	f.src.DocatDir = filepath.Join(t.TempDir(), "none")

	records, err := credimport.Run(f.src, f.target)
	if err != nil || len(records) != 0 || len(f.vault.CredentialImports()) != 0 {
		t.Fatalf("%d records, %v", len(records), err)
	}
}
