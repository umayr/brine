package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

// write puts a stack of that name in the folder of that ID.
func write(t *testing.T, s *FSStore, id, meta string) {
	t.Helper()
	dir := filepath.Join(s.dataDir, "stacks", id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if meta != "" {
		if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(meta), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.pkl"), []byte(id), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestStacksAreFoundByNameAndKeptByID(t *testing.T) {
	s, err := NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write(t, s, "b", `{"name":"a"}`)
	write(t, s, "a", `{"name":"b"}`)
	for name, id := range map[string]StackID{"a": "b", "b": "a"} {
		st, err := s.Find("", name)
		if err != nil || st.ID != id || st.Name != name {
			t.Fatalf("find %s: %+v %v", name, st, err)
		}
		if text, err := s.ReadPkl(id); err != nil || text != string(id) {
			t.Fatalf("read %s: %q %v", id, text, err)
		}
	}
	var exists *ExistsError
	if _, err := s.Create("a", "x"); !errors.As(err, &exists) {
		t.Fatal("a taken name was given out", err)
	}
	if _, err := s.Update("b", "changed"); err != nil {
		t.Fatal(err)
	}
	if text, _ := s.ReadPkl("a"); text != "a" {
		t.Fatal("the other stack was changed")
	}
	if err := s.Delete("b"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Find("", "a"); !errors.Is(err, ErrStackNotFound) {
		t.Fatal(err)
	}
	made, err := s.Create("a", "new")
	if err != nil || made.ID == "a" || made.ID == "b" || !newIDRe.MatchString(string(made.ID)) || ValidateStackName(string(made.ID)) == nil {
		t.Fatalf("made again: %+v %v", made, err)
	}
	if found, err := s.Find("", "b"); err != nil || found.ID != "a" {
		t.Fatal("the other stack was touched", err)
	}
}

// Nothing acts on either of two stacks with one name. A folder that lost its
// name takes no other stack's, and is found by its ID to be deleted.
func TestAnUnclearNameActsOnNoStack(t *testing.T) {
	s, err := NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write(t, s, "web", `{"name":"web"}`)
	write(t, s, "copy", `{"name":"web"}`)
	if st, err := s.Find("", "web"); err == nil {
		t.Fatalf("found %+v", st)
	}
	if list, err := s.List(); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
	broken, err := s.Unreadable()
	if err != nil || len(broken) != 2 || broken[0].Removable || broken[1].Removable {
		t.Fatal(broken, err)
	}
	if err := os.RemoveAll(filepath.Join(s.dataDir, "stacks", "copy")); err != nil {
		t.Fatal(err)
	}
	const unnamed = "_0123456789abcdef0123456789abcdef"
	write(t, s, unnamed, "")
	if _, err := s.Create("db", "x"); err != nil {
		t.Fatal("a folder without a name stopped another name", err)
	}
	if _, err := s.Find("", unnamed); !errors.Is(err, ErrStackUnreadable) || s.FolderOf("", unnamed) != unnamed {
		t.Fatal("the folder cannot be found", err)
	}
	if err := s.DeleteUnreadable(unnamed); err != nil {
		t.Fatal(err)
	}
}

// Two Brines cannot share a data folder, but a name must not be given twice where
// a first process died between making the folder and answering.
func TestACrashWhileMakingLeavesTheNameFreeOrTaken(t *testing.T) {
	s, err := NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Left by a crash before the rename.
	stage := filepath.Join(s.dataDir, ".stack-new-1")
	git := filepath.Join(s.dataDir, "stacks", ".git-attempt-1", "stacks", string(newStackID()), "repo")
	for _, dir := range []string{stage, git} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Create("web", "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create("web", "x"); err == nil {
		t.Fatal("the name was given twice")
	}
}

// Of many asked for at once, one stack gets the name.
func TestOneNameAskedForAtOnceIsGivenOnce(t *testing.T) {
	s, err := NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var made atomic.Int32
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() {
			if _, err := s.Create("web", "x"); err == nil {
				made.Add(1)
			}
		})
	}
	wg.Wait()
	if list, broken, err := s.ListAll(); made.Load() != 1 || len(list) != 1 || len(broken) != 0 || err != nil {
		t.Fatal(made.Load(), list, broken, err)
	}
}

func BenchmarkFind(b *testing.B) {
	for _, n := range []int{50, 200} {
		s, err := NewFSStore(b.TempDir())
		if err != nil {
			b.Fatal(err)
		}
		var id StackID
		for i := range n {
			st, err := s.Create(fmt.Sprintf("stack-%d", i), "x")
			if err != nil {
				b.Fatal(err)
			}
			id = st.ID
		}
		b.Run(fmt.Sprintf("Find of %d", n), func(b *testing.B) {
			for b.Loop() {
				_, _ = s.Find("", "stack-7")
			}
		})
		b.Run(fmt.Sprintf("Get of %d", n), func(b *testing.B) {
			for b.Loop() {
				_, _ = s.Get(id)
			}
		})
	}
}
