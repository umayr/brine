package hostdeploy

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/internal/testutil"
)

// A request without a recipe, such as a stop by labels, can be the first record
// of a store. Deploying afterwards still works: the key requests are checked
// with was made before that record, not left to the first deploy.
func TestFirstRecordWithoutARecipeLeavesTheStoreUsable(t *testing.T) {
	t.Parallel()
	s := NewStore(t.TempDir())
	id := NewRequestID()
	testutil.OK(t, s.Save(&Record{RequestID: id, Stack: "g", StackID: "g", Host: LocalHost, Action: ActionStop, Fallback: FallbackSource}))
	if _, err := s.Digest(map[string]string{"A": "1"}); err != nil {
		t.Fatalf("a deploy after a stop by labels: %v", err)
	}
}

// A missing key must not let a request through unchecked, so none is made beside
// records.
func TestNoKeyIsMadeBesideRecords(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := NewStore(dir)
	id := NewRequestID()
	testutil.OK(t, s.Save(&Record{RequestID: id, Stack: "g", StackID: "g", Host: LocalHost, Action: ActionStop}))
	key := filepath.Join(dir, ".digest-key")
	testutil.OK(t, os.Remove(key))
	if _, err := s.Digest(nil); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(key); !os.IsNotExist(err) {
		t.Fatal("a key was made beside a record")
	}
	// The end of an operation is still recorded.
	testutil.OK(t, s.Save(&Record{RequestID: id, Stack: "g", StackID: "g", Host: LocalHost, Action: ActionStop}))
}

// What is there before the first record needs no key: the images removed, and
// what a host noted of a stack.
func TestTheKeyIsMadeBesideWhatIsNoRecord(t *testing.T) {
	t.Parallel()
	s := NewStore(t.TempDir())
	testutil.OK(t, os.MkdirAll(s.removalDir(), 0o700))
	testutil.OK(t, s.saveNoted("web", Noted{Items: []Unknown{{}}}))
	if _, err := s.Digest(nil); err != nil {
		t.Fatal(err)
	}
}
