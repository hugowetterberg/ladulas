package keystore

import "strings"

// Caution is what a key's algorithm says about how long the key can be
// trusted, as a short label for a key list and a sentence for whoever asks
// what the label means. The zero Caution is a key with nothing to warn of.
type Caution struct {
	// Label is the words beside the key: "Not quantum-safe".
	Label string
	// Detail is the sentence behind it.
	Detail string
}

// CautionNotQuantumSafe is every classical key type SSH and git accept
// today: elliptic curves and RSA alike rest on problems a quantum computer
// solves, and that mathematical advances short of one are said to be wearing
// down. No SSH key type that servers and git hosts verify is quantum-safe yet,
// so this is said of every key the store holds — which is the point of
// saying it: the day a quantum-safe type is accepted, the keys still carrying
// this label are the ones to rotate.
var CautionNotQuantumSafe = Caution{
	Label: "Not quantum-safe",
	Detail: "Its security rests on elliptic curves or RSA, which a quantum " +
		"computer, or a sufficient advance in the mathematics, can break by " +
		"working the private key out from the public one. No SSH key type " +
		"that servers and git hosts accept is quantum-safe yet; replace this " +
		"key when one is.",
}

// CautionWeak is a key type that is weak today, quantum or not.
var CautionWeak = Caution{
	Label: "Weak",
	Detail: "DSA keys are limited to 1024 bits, which is no longer enough, " +
		"and current OpenSSH refuses them. Replace this key.",
}

// AlgorithmCaution is the caution a key of the given SSH algorithm carries
// ("ssh-ed25519", "ecdsa-sha2-nistp256", a certificate's or a security key's
// variant of either). An algorithm it does not know carries none: the types
// it would not know are the ones newer than this list, which is where a
// quantum-safe one will come from.
func AlgorithmCaution(algorithm string) Caution {
	a := strings.TrimSuffix(algorithm, "-cert-v01@openssh.com")
	a = strings.TrimPrefix(a, "sk-")

	switch {
	case a == "":
		return Caution{}
	case a == "ssh-dss":
		return CautionWeak
	case a == "ssh-rsa", strings.HasPrefix(a, "rsa-sha2-"),
		strings.HasPrefix(a, "ssh-ed25519"), strings.HasPrefix(a, "ssh-ed448"),
		strings.HasPrefix(a, "ecdsa-sha2-"):
		return CautionNotQuantumSafe
	}

	return Caution{}
}
