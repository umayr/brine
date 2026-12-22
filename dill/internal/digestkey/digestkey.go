// Package digestkey keys the digests the host agent returns off the host, so
// that nobody can test guesses for an environment value against them.
//
// The agent passes its key to each dill child in Env. A process without a key,
// such as the CLI, computes plain SHA-256.
package digestkey

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
)

// Env carries the hex key from the agent to its children. The DILL_ prefix
// keeps operator environment files from setting it.
const Env = "DILL_AGENT_DIGEST_KEY"

// Size is the key length in bytes.
const Size = 32

var key []byte

// Set installs the process key; nil returns to plain SHA-256.
func Set(k []byte) { key = append([]byte(nil), k...) }

// FromEnv takes the key the agent passed and removes it from the environment,
// so that Pkl evaluation and other subprocesses never inherit it. Call it before
// anything else. Errors never include the value.
func FromEnv() error {
	value, ok := os.LookupEnv(Env)
	if !ok {
		return nil
	}
	if err := os.Unsetenv(Env); err != nil {
		return errors.New("cannot clear agent digest key")
	}
	k, err := hex.DecodeString(value)
	if err != nil || len(k) != Size {
		return errors.New("invalid agent digest key")
	}
	Set(k)
	return nil
}

// Sum returns 64 hex characters: HMAC-SHA256 of data under the process key, or
// its SHA-256 when there is no key.
func Sum(data []byte) string {
	if len(key) == 0 {
		sum := sha256.Sum256(data)
		return hex.EncodeToString(sum[:])
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}

// Seal replaces an already computed hash that is about to leave the host. It
// returns value unchanged when there is no key or nothing to hide.
func Seal(value string) string {
	if len(key) == 0 || value == "" {
		return value
	}
	return Sum([]byte(value))
}
