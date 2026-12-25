package store_test

import (
	"errors"
	"testing"

	"github.com/umayr/brine/internal/store"
)

type forgetful struct {
	*store.FSStore
	keep error
}

func (forgetful) RecordChange(string, string) error { return errors.New("disk full") }

func (f forgetful) Delete(name string) error {
	if f.keep != nil {
		return f.keep
	}
	return f.FSStore.Delete(name)
}

// A stack whose maker cannot be saved is taken back, or said to be there.
func TestStackWithoutItsMakerIsTakenBack(t *testing.T) {
	fs, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for want, keep := range map[string]error{
		"stack created, but who made it could not be saved": errors.New("busy"),
		"stack not created: who made it could not be saved": nil,
	} {
		if _, err := fs.Get("web"); err != nil {
			if _, err := fs.Create("web", "x = 1"); err != nil {
				t.Fatal(err)
			}
		}
		if err := store.RecordMaker(forgetful{fs, keep}, "web", "alice"); err == nil || err.Error() != want {
			t.Errorf("%v, want %s", err, want)
		}
		if _, err := fs.Get("web"); (err == nil) != (keep != nil) {
			t.Errorf("%s: %v", want, err)
		}
	}
}
