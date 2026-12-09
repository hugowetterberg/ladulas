package credimport

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/zalando/go-keyring"
	"gopkg.in/yaml.v3"

	"github.com/hugowetterberg/ladulas/pkg/storepb"
)

// ttrun's secrets.yaml: values encrypted one by one with AES-256-GCM under a
// key from the login keychain (github.com/ttab/ttrun/internal/store).
const (
	ttrunKeyringService = "se.tt.ttrun"
	ttrunKeyringAccount = "storage-encryption-key"
	ttrunCryptoVersion  = "v1"
)

// TtrunKey is ttrun's storage key and the id stamped into the files it
// encrypted.
type TtrunKey struct {
	ID  string `json:"id"`
	Key []byte `json:"key"`
}

// KeyringTtrunKey reads ttrun's storage key from the login keychain, where
// ttrun keeps it. Reading it asks nobody: the keychain is open while the
// login session is, which is the weakness the move into the store removes.
func KeyringTtrunKey() (TtrunKey, error) {
	raw, err := keyring.Get(ttrunKeyringService, ttrunKeyringAccount)
	if err != nil {
		return TtrunKey{}, fmt.Errorf("read ttrun's key from the keychain: %w", err)
	}

	var key TtrunKey

	if err := json.Unmarshal([]byte(raw), &key); err != nil {
		return TtrunKey{}, fmt.Errorf("decode ttrun's key: %w", err)
	}

	return key, nil
}

type ttrunStoreFile struct {
	KeyID  string            `yaml:"key_id,omitempty"`
	Values map[string]string `yaml:"values,omitempty"`
}

// importTtrun brings in the local:// secrets, config.json and profiles.yaml.
// The Vault cache is dropped and refills itself; known_hosts and
// authorized_keys belong to an SSH transport that is gone, and are listed as
// pairings to make again.
func importTtrun(src *Sources, t Target, rec *storepb.CredentialImport) error {
	secrets, err := readTtrunSecrets(src)
	if err != nil {
		return err
	}

	if len(secrets) > 0 {
		written, err := t.Vault.PutSecrets(secrets, false)
		if err != nil {
			return fmt.Errorf("store the secrets: %w", err)
		}

		rec.Imported = append(rec.Imported, plural(written, "secret", "secrets")+" into the store")

		if kept := len(secrets) - written; kept > 0 {
			rec.Left = append(rec.Left, plural(kept, "secret", "secrets")+
				" already in the store under the same name, kept as they were")
		}
	}

	for _, name := range []string{"config.json", "profiles.yaml"} {
		if err := copyIfAbsent(filepath.Join(src.TtrunDir, name),
			t.SecretsConfigDir, rec, "ttrun's "+name); err != nil {
			return err
		}
	}

	if _, err := os.Stat(filepath.Join(src.TtrunDir, "cache.yaml")); err == nil {
		rec.Left = append(rec.Left, "the Vault cache, which refills as it is used")
	}

	hosts, err := lines(filepath.Join(src.TtrunDir, "known_hosts"))
	if err != nil {
		return err
	}

	for _, line := range hosts {
		host, _, _ := strings.Cut(line, " ")
		rec.OldPairings = append(rec.OldPairings, "ttrun server "+host)
	}

	clients, err := lines(filepath.Join(src.TtrunDir, "authorized_keys"))
	if err != nil {
		return err
	}

	for _, line := range clients {
		fields := strings.Fields(line)
		name := "(unnamed)"

		if len(fields) > 2 {
			name = strings.Join(fields[2:], " ")
		}

		rec.OldPairings = append(rec.OldPairings, "ttrun client "+name)
	}

	return nil
}

// readTtrunSecrets decrypts secrets.yaml. A missing file is no secrets, and
// needs no key: a ttrun that was only ever a client never made one.
func readTtrunSecrets(src *Sources) (map[string]string, error) {
	data, err := os.ReadFile(filepath.Join(src.TtrunDir, "secrets.yaml"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("read secrets.yaml: %w", err)
	}

	var file ttrunStoreFile

	if err := yaml.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("parse secrets.yaml: %w", err)
	}

	if len(file.Values) == 0 {
		return nil, nil
	}

	if src.TtrunKey == nil {
		return nil, errors.New("secrets.yaml holds secrets and there is no way to read ttrun's key")
	}

	key, err := src.TtrunKey()
	if err != nil {
		return nil, err
	}

	if file.KeyID != "" && key.ID != file.KeyID {
		return nil, fmt.Errorf("secrets.yaml was written under key %s and the keychain holds %s",
			file.KeyID, key.ID)
	}

	if len(key.Key) != 32 {
		return nil, fmt.Errorf("ttrun's key is %d bytes, not 32", len(key.Key))
	}

	out := make(map[string]string, len(file.Values))

	for _, name := range sortedKeys(file.Values) {
		value, err := decryptTtrunValue(file.Values[name], key.Key)
		if err != nil {
			return nil, fmt.Errorf("decrypt %s: %w", name, err)
		}

		out[name] = value
	}

	return out, nil
}

// decryptTtrunValue opens "v1.<base64url(nonce||ciphertext)>".
func decryptTtrunValue(encoded string, key []byte) (string, error) {
	version, payload, ok := strings.Cut(encoded, ".")
	if !ok || version != ttrunCryptoVersion {
		return "", fmt.Errorf("not a %s value", ttrunCryptoVersion)
	}

	sealed, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return "", fmt.Errorf("decode: %w", err)
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("create the cipher: %w", err)
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("create GCM: %w", err)
	}

	if len(sealed) < gcm.NonceSize() {
		return "", errors.New("too short")
	}

	nonce, ciphertext := sealed[:gcm.NonceSize()], sealed[gcm.NonceSize():]

	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", fmt.Errorf("open: %w", err)
	}

	return string(plain), nil
}
