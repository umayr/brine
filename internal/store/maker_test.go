package store_test

import (
	"errors"
	"testing"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// A stack whose maker cannot be saved is taken back, or said to be there.
func TestStackWithoutItsMakerIsTakenBack(t *testing.T) {
	for want, kept := range map[string]bool{
		"stack created, but who made it could not be saved": true,
		"stack not created: who made it could not be saved": false,
	} {
		fs := testutil.Stacks(t, "")
		testutil.Forgetful(fs)
		if _, err := fs.Create("web", "x = 1"); err != nil {
			t.Fatal(err)
		}
		if kept {
			fs.SetMetadataObserver(func(store.MetadataChange) (store.MetadataCommit, error) {
				return store.MetadataCommit{}, errors.New("busy")
			})
		}
		if err := fs.RecordMaker("web", "alice"); err == nil || err.Error() != want {
			t.Errorf("%v, want %s", err, want)
		}
		if _, err := fs.Get("web"); (err == nil) != kept {
			t.Errorf("%s: %v", want, err)
		}
	}
}
