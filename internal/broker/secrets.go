package broker

import (
	"maps"
	"slices"
	"strings"

	"github.com/hugowetterberg/ladulas/internal/resolve"
)

// Secret references in a published entry (decision BQ). The broker reads
// them to know that an entry has secrets — that a session must be opened
// through a decision, that a value must not be passed on as its reference —
// and never resolves one: ladulasd does, for an approved request, and hands
// the broker the values.

// SecretRefs is the references in a set of configured values, by name,
// sorted, leaving out the names whose value references nothing (decision
// BQ). A plain value is not a secret, and stays where it is.
func SecretRefs(values map[string]string) map[string][]string {
	out := map[string][]string{}

	for _, name := range slices.Sorted(maps.Keys(values)) {
		if refs := resolve.References(values[name]); len(refs) > 0 {
			out[name] = refs
		}
	}

	return out
}

// HasSecrets reports whether the entry's env or headers reference a secret.
func (s MCPServer) HasSecrets() bool {
	return len(SecretRefs(s.Env)) > 0 || len(SecretRefs(s.Headers)) > 0
}

// PlainAuthorization reports a remote server whose Authorization header is
// written in the file as it is sent, which is the one plain value worth
// flagging: everything else in an entry may well be meant to be plain.
func (s MCPServer) PlainAuthorization() (string, bool) {
	if s.Kind() != ServerHTTP {
		return "", false
	}

	for name, value := range s.Headers {
		if strings.EqualFold(name, "Authorization") && value != "" && len(resolve.References(value)) == 0 {
			return name, true
		}
	}

	return "", false
}
