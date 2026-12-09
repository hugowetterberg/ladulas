package keystore

import (
	"errors"
	"slices"
	"sort"
	"strings"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/pkg/storepb"
)

// The local:// secrets env files resolve from (decision BD).
//
// They are values, not keys, and this package treats them as opaque strings:
// what a secret is for is the env file's business. They are here rather than
// in a file of their own so that sealing takes them away with everything else
// and a sealed holder resolves nothing.

// ErrSecretNotFound is what Secret answers for a name the store does not hold.
var ErrSecretNotFound = errors.New("no such secret")

// Secret returns the value stored under name.
func (v *Vault) Secret(name string) (string, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()

	for _, s := range v.doc.GetSecrets() {
		if s.GetName() == name {
			return s.GetValue(), nil
		}
	}

	return "", ErrSecretNotFound
}

// PutSecret stores value under name, replacing what was there.
func (v *Vault) PutSecret(name, value string) error {
	if name == "" {
		return errors.New("a secret has a name")
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	v.putSecretLocked(name, value)

	return v.save()
}

// PutSecrets stores several values in one write. A name the store already
// holds is replaced only with overwrite; it reports how many it wrote.
func (v *Vault) PutSecrets(values map[string]string, overwrite bool) (int, error) {
	v.mu.Lock()
	defer v.mu.Unlock()

	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}

	sort.Strings(names)

	written := 0

	for _, name := range names {
		if name == "" || (!overwrite && v.hasSecretLocked(name)) {
			continue
		}

		v.putSecretLocked(name, values[name])
		written++
	}

	if written == 0 {
		return 0, nil
	}

	return written, v.save()
}

func (v *Vault) hasSecretLocked(name string) bool {
	return slices.ContainsFunc(v.doc.GetSecrets(), func(s *storepb.StoredSecret) bool {
		return s.GetName() == name
	})
}

func (v *Vault) putSecretLocked(name, value string) {
	now := timestamppb.Now()

	for _, s := range v.doc.GetSecrets() {
		if s.GetName() == name {
			s.Value = value
			s.UpdatedAt = now

			return
		}
	}

	v.doc.Secrets = append(v.doc.Secrets, &storepb.StoredSecret{
		Name:      name,
		Value:     value,
		UpdatedAt: now,
	})
}

// DeleteSecret removes the secret stored under name.
func (v *Vault) DeleteSecret(name string) error {
	v.mu.Lock()
	defer v.mu.Unlock()

	i := slices.IndexFunc(v.doc.GetSecrets(), func(s *storepb.StoredSecret) bool {
		return s.GetName() == name
	})
	if i < 0 {
		return ErrSecretNotFound
	}

	v.doc.Secrets = slices.Delete(v.doc.Secrets, i, i+1)

	return v.save()
}

// SecretNames lists the stored secrets' names that start with prefix, sorted.
func (v *Vault) SecretNames(prefix string) []string {
	v.mu.RLock()
	defer v.mu.RUnlock()

	var names []string

	for _, s := range v.doc.GetSecrets() {
		if strings.HasPrefix(s.GetName(), prefix) {
			names = append(names, s.GetName())
		}
	}

	sort.Strings(names)

	return names
}
