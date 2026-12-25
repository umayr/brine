package auth

import (
	"os"
	"testing"
)

// TestMain hashes passwords with few rounds: with those of a release, most of
// the time these tests take would go into hashing.
func TestMain(m *testing.M) {
	if passwordIterations < 600_000 {
		panic("a password is hashed with fewer rounds than is advised")
	}
	passwordIterations, oldPasswordIterations = 200, 100
	os.Exit(m.Run())
}
