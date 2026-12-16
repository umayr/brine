package digestkey

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"testing"
)

func TestSumAndSeal(t *testing.T) {
	t.Cleanup(func() { Set(nil) })
	data := []byte("SENTINEL-SEAL-51c0")
	plain := sha256.Sum256(data)
	want := hex.EncodeToString(plain[:])
	if Sum(data) != want || Seal(want) != want {
		t.Fatal("without a key the digest must stay plain SHA-256")
	}
	Set(bytes.Repeat([]byte{1}, Size))
	first := Sum(data)
	if len(first) != 64 || first == want || Sum(data) != first || Seal(want) == want || Seal("") != "" {
		t.Fatal("keyed digest must be stable, same shape and differ from SHA-256")
	}
	Set(bytes.Repeat([]byte{2}, Size))
	if Sum(data) == first {
		t.Fatal("two keys gave one digest")
	}
}

func TestFromEnvConsumesTheKey(t *testing.T) {
	t.Cleanup(func() { Set(nil) })
	t.Setenv(Env, strings.Repeat("ab", Size))
	if err := FromEnv(); err != nil {
		t.Fatal(err)
	}
	if _, ok := os.LookupEnv(Env); ok {
		t.Fatal("key left in the environment")
	}
	if len(key) != Size {
		t.Fatal("key not installed")
	}
	for _, bad := range []string{"", "zz", strings.Repeat("ab", Size-1)} {
		Set(nil)
		t.Setenv(Env, bad)
		if err := FromEnv(); err == nil || len(key) != 0 {
			t.Fatalf("accepted key of length %d", len(bad))
		}
		if _, ok := os.LookupEnv(Env); ok {
			t.Fatal("rejected key left in the environment")
		}
	}
}
