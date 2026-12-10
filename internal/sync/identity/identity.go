// Package identity is how sync names a machine: by its Ladulås identity
// fingerprint, "SHA256:" and the unpadded base64 of the key's hash, the same
// string every other part of Ladulås uses (decision BI).
//
// It was psync's own machine identity — an Ed25519 key and a self-signed
// certificate in the state directory, fingerprinted in base32 — until sync
// moved into Ladulås, where ladulasd holds the one key a machine has and sync
// holds none.
package identity

import (
	"errors"
	"fmt"
	"strings"
)

// Prefix starts every fingerprint.
const Prefix = "SHA256:"

// ErrInvalidID is returned by ParseID.
var ErrInvalidID = errors.New("invalid peer ID")

// ParseID accepts a fingerprint, with or without its prefix, and returns it
// with the prefix. It checks the shape only; whether a machine has it is the
// caller's question.
func ParseID(s string) (string, error) {
	id := strings.TrimSpace(s)
	id = strings.TrimPrefix(id, Prefix)

	if id == "" || strings.ContainsAny(id, " \t\n:") {
		return "", fmt.Errorf("%w: %q", ErrInvalidID, s)
	}

	return Prefix + id, nil
}

// Format is a fingerprint as people compare it: as it is.
func Format(id string) string {
	return id
}

// Short is the start of a fingerprint past its prefix, n characters long,
// for a list and for a file name: in the URL-safe base64 alphabet, so that
// it never holds a slash.
func Short(id string, n int) string {
	id = strings.TrimPrefix(id, Prefix)
	id = strings.NewReplacer("/", "_", "+", "-").Replace(id)

	return id[:min(n, len(id))]
}
