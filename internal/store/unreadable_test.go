package store

import (
	"os"
	"path/filepath"
	"testing"
)

// A folder left half made, or whose metadata is damaged, is named, can be
// deleted and its name used again. A stack that can be read is not.
func TestUnreadableStacksAreNamedAndCanBeDeleted(t *testing.T) {
	root := t.TempDir()
	s, err := newNameStore(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"good", "damaged"} {
		if _, err := s.Create(name, "x"); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "stacks", "damaged", "meta.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "stacks", "half"), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := s.Unreadable()
	if err != nil || len(got) != 2 || got[0] != (UnreadableStack{"damaged", "damaged", true}) || got[1] != (UnreadableStack{"half", "half", true}) {
		t.Fatalf("unreadable: %+v %v", got, err)
	}
	if err := s.DeleteUnreadable("good"); err == nil {
		t.Fatal("a readable stack was deleted")
	}
	if _, err := s.Get("good"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"damaged", "half"} {
		if err := s.DeleteUnreadable(StackID(name)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Create(name, "x"); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.Unreadable(); err != nil || len(got) != 0 {
		t.Fatalf("after: %+v %v", got, err)
	}
}
