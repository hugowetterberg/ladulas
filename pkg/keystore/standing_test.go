package keystore_test

import (
	"testing"

	"github.com/hugowetterberg/ladulas/pkg/keystore"
)

func TestEveryKeyTypeSSHAcceptsIsLabelled(t *testing.T) {
	for algorithm, want := range map[string]keystore.Caution{
		"ssh-ed25519":                              keystore.CautionNotQuantumSafe,
		"ecdsa-sha2-nistp256":                      keystore.CautionNotQuantumSafe,
		"ecdsa-sha2-nistp384":                      keystore.CautionNotQuantumSafe,
		"ecdsa-sha2-nistp521":                      keystore.CautionNotQuantumSafe,
		"ssh-rsa":                                  keystore.CautionNotQuantumSafe,
		"rsa-sha2-512":                             keystore.CautionNotQuantumSafe,
		"sk-ssh-ed25519@openssh.com":               keystore.CautionNotQuantumSafe,
		"sk-ecdsa-sha2-nistp256@openssh.com":       keystore.CautionNotQuantumSafe,
		"ssh-ed25519-cert-v01@openssh.com":         keystore.CautionNotQuantumSafe,
		"ecdsa-sha2-nistp256-cert-v01@openssh.com": keystore.CautionNotQuantumSafe,
		"ssh-dss":                                  keystore.CautionWeak,
		"":                                         {},
		"ssh-mldsa65@example.com":                  {},
	} {
		if got := keystore.AlgorithmCaution(algorithm); got != want {
			t.Errorf("%q: got %q, want %q", algorithm, got.Label, want.Label)
		}
	}
}
