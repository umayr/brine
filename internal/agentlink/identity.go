package agentlink

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"time"
)

// Fingerprint is the SHA-256 of a public key. It is how each side names the
// other.
type Fingerprint [sha256.Size]byte

// Identity is a private key that Brine or an agent proves itself with.
type Identity struct {
	certificate tls.Certificate
	fingerprint Fingerprint
}

// Fingerprint returns the fingerprint of the identity's public key.
func (i *Identity) Fingerprint() Fingerprint { return i.fingerprint }

// LoadIdentity reads the key at path. A missing key is created only if create
// is set, which callers do only when nothing is paired yet. A new key would
// break every pairing, so a key that is missing later, or cannot be used, is an
// error.
func LoadIdentity(path string, create bool) (*Identity, error) {
	data, err := ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if !create {
			return nil, fmt.Errorf("%s is missing, and the existing pairings need it; restore it from a backup, or remove the folder to pair again", path)
		}
		_, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return nil, err
		}
		if err := WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})); err != nil {
			return nil, fmt.Errorf("save identity key: %w", err)
		}
		return newIdentity(key)
	}
	if err != nil {
		return nil, fmt.Errorf("read identity key: %w", err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("identity key %s is damaged", path)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := parsed.(ed25519.PrivateKey)
	if err != nil || !ok {
		return nil, fmt.Errorf("identity key %s is damaged", path)
	}
	return newIdentity(key)
}

// newIdentity wraps the key in a certificate, because TLS needs one. Its name
// and dates mean nothing: the other side checks only the key.
func newIdentity(key ed25519.PrivateKey) (*Identity, error) {
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Unix(0, 0),
		NotAfter:     time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &Identity{
		certificate: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf},
		fingerprint: fingerprintOf(leaf),
	}, nil
}

func fingerprintOf(certificate *x509.Certificate) Fingerprint {
	return sha256.Sum256(certificate.RawSubjectPublicKeyInfo)
}

func peerFingerprint(state tls.ConnectionState) (Fingerprint, error) {
	if len(state.PeerCertificates) == 0 {
		return Fingerprint{}, errors.New("the other side sent no key")
	}
	return fingerprintOf(state.PeerCertificates[0]), nil
}

// brineTLS is Brine's side. Brine is the TLS client because it is the gRPC
// client. It accepts any key here and looks it up after the handshake, which
// proves that the agent holds it.
func (i *Identity) brineTLS() *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		Certificates:       []tls.Certificate{i.certificate},
		InsecureSkipVerify: true, // the key is checked against the paired hosts
	}
}

// agentTLS is the agent's side. The handshake fails unless the other side holds
// the private key behind brine.
func (i *Identity) agentTLS(brine Fingerprint) *tls.Config {
	return &tls.Config{
		MinVersion:             tls.VersionTLS13,
		Certificates:           []tls.Certificate{i.certificate},
		ClientAuth:             tls.RequireAnyClientCert,
		SessionTicketsDisabled: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			got, err := peerFingerprint(state)
			if err != nil {
				return err
			}
			if subtle.ConstantTimeCompare(got[:], brine[:]) != 1 {
				return ErrWrongBrine
			}
			return nil
		},
	}
}

// ReadFile reads a file that only this user may read or change.
func ReadFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s must be a file that only its owner can access (mode 0600)", path)
	}
	return io.ReadAll(f)
}

// WriteFile replaces path with data in one step and syncs it, so that a crash
// leaves either the old or the new content. Only this user can read it.
func WriteFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".tmp-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
