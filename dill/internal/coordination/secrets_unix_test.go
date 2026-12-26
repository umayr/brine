//go:build linux || darwin

package coordination

import (
	"errors"
	"testing"
)

func TestSecretLock(t *testing.T) {
	t.Parallel()
	dir := stateDir(t)
	first, second := requestState(t, dir), requestState(t, dir)
	release, err := first.LockSecrets("app")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := second.LockSecrets("app"); !errors.Is(err, ErrStackBusy) {
		t.Fatal(err)
	}
	other, err := second.LockSecrets("other")
	if err != nil {
		t.Fatal(err)
	}
	other()
	release()
	again, err := second.LockSecrets("app")
	if err != nil {
		t.Fatal(err)
	}
	again()
}
