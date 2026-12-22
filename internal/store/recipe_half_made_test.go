package store

import (
	"os"
	"path/filepath"
	"testing"
)

// A crash between the two files of a block leaves a folder that is not listed.
// Its name can be used again, while a block that has its record is kept.
func TestRecipeCreateOverAHalfMadeOne(t *testing.T) {
	dir := t.TempDir()
	s, err := NewFSRecipeStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "recipes", "mine"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create("mine", "", "", "first"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create("mine", "", "", "second"); err == nil {
		t.Fatal("a block was written over")
	}
	if got, err := s.Get("mine"); err != nil || got.Body != "first" {
		t.Fatalf("%v %v", got, err)
	}
}
