package store

import (
	"os"
	"path/filepath"
	"reflect"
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
	if err != nil || len(got) != 2 || got[0] != (UnreadableStack{"damaged", "damaged", "", true, true}) || got[1] != (UnreadableStack{"half", "half", "", true, true}) {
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

// ListAll is List and Unreadable from one reading, and fails as Unreadable
// does where the stacks' folder cannot be read.
func TestListAllIsListAndUnreadable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := newNameStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"good", "bad"} {
		if _, err := s.Create(name, "// "+name+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "stacks", "bad", "meta.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	listed, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	broken, err := s.Unreadable()
	if err != nil {
		t.Fatal(err)
	}
	stacks, unreadable, err := s.ListAll()
	if err != nil || !reflect.DeepEqual(stacks, listed) || !reflect.DeepEqual(unreadable, broken) || len(stacks) != 1 || len(unreadable) != 1 || !unreadable[0].Removable {
		t.Fatal(stacks, unreadable, err)
	}
	if err := os.RemoveAll(filepath.Join(dir, "stacks")); err != nil {
		t.Fatal(err)
	}
	if stacks, unreadable, err := s.ListAll(); err == nil || stacks != nil || unreadable != nil {
		t.Fatal("a missing folder of stacks reads as none", stacks, unreadable, err)
	}
}
