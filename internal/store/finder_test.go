package store

import (
	"errors"
	"testing"
)

// A Finder reads the folders once: it answers as Find did when it was first
// asked, whatever was made since.
func TestFinderReadsTheStacksOnce(t *testing.T) {
	t.Parallel()
	s, err := NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.Create("web", "x")
	if err != nil {
		t.Fatal(err)
	}
	find := s.Finder()
	if got, err := find("", "web"); err != nil || got.ID != first.ID {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := s.Create("db", "x"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"db", "not a name."} {
		if _, err := find("", name); !errors.Is(err, ErrStackNotFound) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := s.Find("", "db"); err != nil {
		t.Error(err)
	}
}
