// Package identity holds a machine's peer identity: a private key and a
// self-signed certificate, kept in the state directory, and the fingerprint
// peers know the machine by.
//
// The fingerprint is the SHA-256 of the certificate's public key
// (SubjectPublicKeyInfo), not of the whole certificate, so re-issuing the
// certificate for the same key keeps the identity. Peers pin fingerprints
// rather than trusting a certificate authority, so certificate fields other
// than the key carry no meaning.
package identity

import (
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base32"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// KeyFile is the private key's file name in the state directory. It
	// is kept at mode 0600.
	KeyFile = "identity.key"
	// CertFile is the certificate's file name in the state directory.
	CertFile = "identity.crt"
)

// certValidity is how long a generated certificate is valid. Peers pin the
// key, so expiry has no purpose; it is long so that nothing ever trips
// over it.
const certValidity = 100 * 365 * 24 * time.Hour

// IDLength is the length of a canonical ID: 32 bytes in unpadded base32.
const IDLength = 52

var idEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// ErrInvalidID is returned by ParseID.
var ErrInvalidID = errors.New("invalid peer ID")

// Identity is a machine's key and certificate.
type Identity struct {
	// ID is the fingerprint of the certificate's public key.
	ID          string
	Certificate tls.Certificate
}

// LoadOrCreate loads the identity in dir, generating a new key and
// certificate if there is none. The key file is written with mode 0600; a
// key file that is readable by group or others is tightened. A
// certificate missing next to an existing key is re-issued for that key.
func LoadOrCreate(dir string) (*Identity, error) {
	keyPath := filepath.Join(dir, KeyFile)
	certPath := filepath.Join(dir, CertFile)

	keyPEM, err := os.ReadFile(keyPath)

	switch {
	case errors.Is(err, os.ErrNotExist):
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, fmt.Errorf("generate key: %w", err)
		}

		der, err := x509.MarshalPKCS8PrivateKey(priv)
		if err != nil {
			return nil, fmt.Errorf("encode key: %w", err)
		}

		keyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})

		// The certificate depends on the key, so a stale certificate
		// from a lost key must not survive.
		_ = os.Remove(certPath)

		err = writeExclusive(keyPath, keyPEM, 0o600)
		if err != nil {
			return nil, err
		}
	case err != nil:
		return nil, fmt.Errorf("read key: %w", err)
	default:
		err = restrictMode(keyPath)
		if err != nil {
			return nil, err
		}
	}

	key, err := parseKey(keyPEM)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", keyPath, err)
	}

	certPEM, err := os.ReadFile(certPath)
	if errors.Is(err, os.ErrNotExist) {
		certPEM, err = issue(key)
		if err != nil {
			return nil, err
		}

		err = writeExclusive(certPath, certPEM, 0o644)
		if err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, fmt.Errorf("read certificate: %w", err)
	}

	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("load %s and %s: %w", certPath, keyPath, err)
	}

	id, err := FingerprintDER(cert.Certificate[0])
	if err != nil {
		return nil, err
	}

	return &Identity{ID: id, Certificate: cert}, nil
}

func parseKey(keyPEM []byte) (crypto.Signer, error) {
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		return nil, errors.New("no PEM block")
	}

	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse key: %w", err)
	}

	signer, ok := key.(crypto.Signer)
	if !ok {
		return nil, fmt.Errorf("unsupported key type %T", key)
	}

	return signer, nil
}

func issue(key crypto.Signer) ([]byte, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, fmt.Errorf("generate serial: %w", err)
	}

	now := time.Now()

	tmpl := x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "psync"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(certValidity),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{
			x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth,
		},
		BasicConstraintsValid: true,
	}

	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, key.Public(), key)
	if err != nil {
		return nil, fmt.Errorf("create certificate: %w", err)
	}

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}

// writeExclusive writes a new file, failing if it exists, and syncs it.
func writeExclusive(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}

	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}

	cerr := f.Close()
	if err == nil {
		err = cerr
	}

	if err != nil {
		_ = os.Remove(path)

		return fmt.Errorf("write %s: %w", path, err)
	}

	return nil
}

func restrictMode(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat key: %w", err)
	}

	if info.Mode().Perm()&0o077 == 0 {
		return nil
	}

	err = os.Chmod(path, 0o600)
	if err != nil {
		return fmt.Errorf("restrict key mode: %w", err)
	}

	return nil
}

// Fingerprint returns the ID of the machine that presented cert.
func Fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)

	return idEncoding.EncodeToString(sum[:])
}

// FingerprintDER returns the ID for a DER-encoded certificate.
func FingerprintDER(der []byte) (string, error) {
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return "", fmt.Errorf("parse certificate: %w", err)
	}

	return Fingerprint(cert), nil
}

// ParseID accepts an ID as Format prints it, or in its canonical form, in
// any case, and returns the canonical form.
func ParseID(s string) (string, error) {
	id := strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(s))

	if len(id) != IDLength {
		return "", fmt.Errorf("%w: %q has %d characters, want %d",
			ErrInvalidID, s, len(id), IDLength)
	}

	_, err := idEncoding.DecodeString(id)
	if err != nil {
		return "", fmt.Errorf("%w: %q: %w", ErrInvalidID, s, err)
	}

	return id, nil
}

// Format groups an ID in blocks of four characters, for people to compare.
func Format(id string) string {
	var b strings.Builder

	for i, r := range id {
		if i > 0 && i%4 == 0 {
			b.WriteByte('-')
		}

		b.WriteRune(r)
	}

	return b.String()
}
