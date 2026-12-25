package hostdeploy

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A request without a recipe, such as a stop by labels, can be the first record
// of a store. Deploying afterwards still works: the key requests are checked
// with was made before that record, not left to the first deploy.
func TestFirstRecordWithoutARecipeLeavesTheStoreUsable(t *testing.T) {
	s := NewStore(t.TempDir())
	id, err := NewRequestID()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Save(&Record{RequestID: id, Stack: "g", Host: LocalHost, Action: ActionStop, Fallback: FallbackSource}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Digest(map[string]string{"A": "1"}); err != nil {
		t.Fatalf("a deploy after a stop by labels: %v", err)
	}
}

// A missing key must not let a request through unchecked, so none is made beside
// records.
func TestNoKeyIsMadeBesideRecords(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	id, err := NewRequestID()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Save(&Record{RequestID: id, Stack: "g", Host: LocalHost, Action: ActionStop}); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, ".digest-key")
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Digest(nil); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(key); !os.IsNotExist(err) {
		t.Fatal("a key was made beside a record")
	}
	// The end of an operation is still recorded.
	if err := s.Save(&Record{RequestID: id, Stack: "g", Host: LocalHost, Action: ActionStop}); err != nil {
		t.Fatal(err)
	}
}

// What is there before the first record needs no key: the images removed, and
// what a host noted of a stack.
func TestTheKeyIsMadeBesideWhatIsNoRecord(t *testing.T) {
	s := NewStore(t.TempDir())
	if err := os.MkdirAll(s.removalDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.saveNoted("web", Noted{Items: []Unknown{{}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Digest(nil); err != nil {
		t.Fatal(err)
	}
}
