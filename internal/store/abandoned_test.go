package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRemoveAbandonedTakesOnlyItsOwn(t *testing.T) {
	dir := t.TempDir()
	s, err := newNameStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create("web", "x"); err != nil {
		t.Fatal(err)
	}
	gone := []string{"stacks/.git-attempt-123", ".stack-new-45", ".recipes-attempt-6", "catalogs/.new-8"}
	kept := []string{"stacks/web", "stacks/.git-attempt-mine", ".new-8", "stacks/.new-8", "stacks/web/.stack-new-45", ".stack-new-", ".stack-new-45.bak", "recipes", "elsewhere"}
	for _, name := range append(gone, kept...) {
		if err := os.MkdirAll(filepath.Join(dir, name, "stacks", "demo"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(dir, ".stack-new-7")
	if err := os.Symlink(filepath.Join(dir, "elsewhere"), link); err != nil {
		t.Fatal(err)
	}
	s.RemoveAbandoned()
	for _, name := range gone {
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s was left: %v", name, err)
		}
	}
	for _, name := range append(kept, "elsewhere/stacks/demo", ".stack-new-7") {
		if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s was removed", name)
		}
	}
}
