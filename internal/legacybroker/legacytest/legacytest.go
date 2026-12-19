// Package legacytest builds the retired broker's state for tests of the code
// that still reads it. Production code never imports it.
package legacytest

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/umayr/brine/internal/legacybroker"
	"github.com/umayr/brine/internal/secretbroker"
)

// Seed creates a new broker state under data with one registration holding
// the given references. data must be an absolute private directory.
func Seed(t testing.TB, data string, scope secretbroker.Scope, bindings []secretbroker.Binding) {
	t.Helper()
	root := filepath.Dir(legacybroker.StatePath(data))
	anchor, err := os.OpenFile(filepath.Join(data, "broker-protected"), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = anchor.Write([]byte("brine-broker-state/2\n")); err != nil {
		t.Fatal(err)
	}
	if err = anchor.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err = secretbroker.Provision(legacybroker.StatePath(data)); err != nil {
		t.Fatal(err)
	}
	store, err := secretbroker.Open(legacybroker.StatePath(data))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = store.Register(scope, "operator"); err != nil {
		t.Fatal(err)
	}
	if len(bindings) > 0 {
		if _, err = store.Save(scope, 0, "admin", bindings); err != nil {
			t.Fatal(err)
		}
	}
}
