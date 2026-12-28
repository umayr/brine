package store

import (
	"os"
	"path/filepath"
	"testing"
)

// The observer of stack changes hears of a stack made this way as of any other,
// and the head it gives is kept.
func TestCreateFilesTellsTheObserver(t *testing.T) {
	st, err := newNameStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var done []error
	st.SetMetadataObserver(func(change MetadataChange) (MetadataCommit, error) {
		if change.Before != nil || change.After == nil || change.After.Name != "app" {
			t.Errorf("change: %+v", change)
		}
		return MetadataCommit{ID: "head-1", Done: func(err error) { done = append(done, err) }}, nil
	})
	if _, err := st.CreateFiles("", "app", "main.pkl", map[string]string{"main.pkl": "x"}); err != nil {
		t.Fatal(err)
	}
	stack, err := st.Get("app")
	if err != nil || stack.EventHead != "head-1" || len(done) != 1 || done[0] != nil {
		t.Fatalf("%+v %v %v", stack, err, done)
	}
}

// CreateFiles writes every file or no stack, and never touches one that exists.
func TestCreateFilesIsCreateOnlyAndAllOrNothing(t *testing.T) {
	dir := t.TempDir()
	st, err := newNameStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateFiles("", "app", "main.pkl", map[string]string{"main.pkl": "one", "inputs.pkl": "two"}); err != nil {
		t.Fatal(err)
	}
	stack, err := st.Get("app")
	// A new stack rolls back a failed automatic deploy, however it was made.
	if err != nil || !stack.AutoRollback || stack.Entrypoint != "main.pkl" || stack.PklPath != filepath.Join(dir, "stacks", "app", "main.pkl") {
		t.Fatalf("%+v %v", stack, err)
	}
	for file, want := range map[string]string{"main.pkl": "one", "inputs.pkl": "two"} {
		if got, err := st.ReadFile("app", file); err != nil || got != want {
			t.Fatalf("%s: %q %v", file, got, err)
		}
	}

	if _, err := st.CreateFiles("", "app", "main.pkl", map[string]string{"main.pkl": "other"}); err == nil {
		t.Fatal("replaced a stack")
	}
	if got, _ := st.ReadFile("app", "main.pkl"); got != "one" {
		t.Fatalf("an existing stack was written: %q", got)
	}
	// A folder that is not a stack, even an empty one, is not taken either.
	if err := os.Mkdir(filepath.Join(dir, "stacks", "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, files := range map[string]map[string]string{
		"empty":       {"main.pkl": "x"},
		"partial":     {"main.pkl": "x", "../escape.pkl": "y"},
		"noentry":     {"inputs.pkl": "y"},
		"../escape":   {"main.pkl": "x"},
		".hidden-new": {"main.pkl": "x"},
	} {
		if _, err := st.CreateFiles("", name, "main.pkl", files); err == nil {
			t.Errorf("%s was created", name)
		}
	}
	entries, err := os.ReadDir(filepath.Join(dir, "stacks"))
	if err != nil || len(entries) != 2 {
		t.Fatalf("stacks: %v %v", entries, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".stack-new-*")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}
