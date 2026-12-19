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

// A store a stop by labels left with records and no key is repaired, since no
// record was checked with a key. Any other store without its key stays
// unreadable: a missing key must not let a request through unchecked.
func TestKeylessStoreIsRepairedOnlyWhenNoRecordUsesTheKey(t *testing.T) {
	save := func(t *testing.T, s *Store, digest string) {
		t.Helper()
		id, err := NewRequestID()
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Save(&Record{RequestID: id, Stack: "g", Host: LocalHost, Action: ActionStop, VariablesDigest: digest}); err != nil {
			t.Fatal(err)
		}
	}
	keyless := func(t *testing.T, dir string) {
		t.Helper()
		if err := os.Remove(filepath.Join(dir, ".digest-key")); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("records without a digest", func(t *testing.T) {
		dir := t.TempDir()
		s := NewStore(dir)
		save(t, s, "")
		save(t, s, "")
		keyless(t, dir)
		if _, err := s.Digest(map[string]string{"A": "1"}); err != nil {
			t.Fatalf("repair: %v", err)
		}
		if key, err := os.ReadFile(filepath.Join(dir, ".digest-key")); err != nil || len(key) != 32 {
			t.Fatalf("no key made: %v", err)
		}
	})
	t.Run("a record with a digest", func(t *testing.T) {
		dir := t.TempDir()
		s := NewStore(dir)
		save(t, s, "")
		save(t, s, "abc123")
		keyless(t, dir)
		if _, err := s.Digest(nil); !errors.Is(err, ErrUnreadable) {
			t.Fatalf("got %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, ".digest-key")); !os.IsNotExist(err) {
			t.Fatal("a key was made beside a record that needs the old one")
		}
	})
	t.Run("a record that cannot be read", func(t *testing.T) {
		dir := t.TempDir()
		s := NewStore(dir)
		save(t, s, "")
		keyless(t, dir)
		if err := os.WriteFile(filepath.Join(dir, "g", "garbage.json"), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Digest(nil); !errors.Is(err, ErrUnreadable) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("something else in the store", func(t *testing.T) {
		dir := t.TempDir()
		s := NewStore(dir)
		save(t, s, "")
		keyless(t, dir)
		if err := os.WriteFile(filepath.Join(dir, "stray"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Digest(nil); !errors.Is(err, ErrUnreadable) {
			t.Fatalf("got %v", err)
		}
	})
}
