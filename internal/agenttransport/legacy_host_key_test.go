package agenttransport

import (
	"encoding/base64"
	"math/big"
	"testing"

	"golang.org/x/crypto/ssh"
)

const legacyDSAKeyType = "ssh-dss"

func TestPinnedRejectsLegacyDSAAlgorithm(t *testing.T) {
	// Encoding-only ssh-dss wire fixture (RFC 4253 section 6.6), not
	// cryptographic parameters used for signing. It is built by hand because
	// the SSH library no longer constructs or parses DSA keys.
	wire := ssh.Marshal(struct {
		Name       string
		P, Q, G, Y *big.Int
	}{
		Name: legacyDSAKeyType,
		P:    new(big.Int).Add(new(big.Int).Lsh(big.NewInt(1), 1023), big.NewInt(643)),
		Q:    new(big.Int).Add(new(big.Int).Lsh(big.NewInt(1), 159), big.NewInt(7)),
		G:    big.NewInt(2),
		Y:    big.NewInt(4),
	})
	encoded := legacyDSAKeyType + " " + base64.StdEncoding.EncodeToString(wire)
	if _, err := pinned(encoded); err == nil {
		t.Fatal("explicit pin negotiation must not enable legacy DSA")
	}
}
