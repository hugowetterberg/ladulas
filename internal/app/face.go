package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/hugowetterberg/ladulas/pkg/keystore"
)

// The face file: the instance's name and identity fingerprint, in the clear
// beside the store, so that a sealed instance can say which machine it is.
//
// Both live inside the store, so until 2026-12-11 a sealed instance had no
// name and no face: the unlock screen showed a grey disc and "Ladulås",
// on exactly the screen where somebody most wants to know which machine is
// asking for its passphrase. Neither is a secret — the name and the
// fingerprint are what this machine shows every peer it pairs with — so the
// file holds nothing the store protects.
//
// It is a display hint and nothing else. Nothing decides anything on it: a
// peer is still proven by the channel, the store by its passphrase. It is
// written from the open store, and only ever read while the store is sealed;
// a program of this uid that rewrites it changes the face on the unlock
// screen, which is no more than that program could already do to the window.

const faceFile = "face.json"

type face struct {
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
}

// faceCache is the face last written, so that Status writes it only when it
// changes.
type faceCache struct {
	mu      sync.Mutex
	written face
}

// rememberFace writes the open store's name and fingerprint beside it, when
// they differ from what was written last. A failure is logged and
// otherwise ignored: the face is a convenience.
func (a *App) rememberFace(vault *keystore.Vault) {
	now := face{Name: vault.InstanceName(), Fingerprint: vault.Identity().Fingerprint()}

	a.face.mu.Lock()
	defer a.face.mu.Unlock()

	if a.face.written == now {
		return
	}

	if err := writeFace(a.Config.DataDir, now); err != nil {
		a.log.Warn("could not write the instance's face beside the store", "error", err)

		return
	}

	a.face.written = now
}

func writeFace(dir string, f face) error {
	data, err := json.Marshal(f)
	if err != nil {
		return fmt.Errorf("encode: %w", err)
	}

	tmp, err := os.CreateTemp(dir, faceFile+".*")
	if err != nil {
		return fmt.Errorf("create: %w", err)
	}

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())

		return fmt.Errorf("write: %w", err)
	}

	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())

		return fmt.Errorf("close: %w", err)
	}

	if err := os.Rename(tmp.Name(), filepath.Join(dir, faceFile)); err != nil {
		_ = os.Remove(tmp.Name())

		return fmt.Errorf("rename: %w", err)
	}

	return nil
}

// sealedFace is the face written the last time the store was open, or
// nothing.
func (a *App) sealedFace() face {
	data, err := os.ReadFile(filepath.Join(a.Config.DataDir, faceFile))
	if errors.Is(err, fs.ErrNotExist) {
		return face{}
	}

	if err != nil {
		a.log.Debug("could not read the instance's face", "error", err)

		return face{}
	}

	var f face
	if err := json.Unmarshal(data, &f); err != nil {
		return face{}
	}

	return f
}
