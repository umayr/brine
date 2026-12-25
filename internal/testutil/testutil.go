// Package testutil is what the tests of several packages share.
package testutil

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/umayr/brine/internal/store"
)

// Eventually waits until ok, for as long as a loaded machine may need.
func Eventually(t testing.TB, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("still waiting: " + what)
		}
	}
}

// Stacks returns a store in dir, a temporary folder when that is "", that holds
// the stacks as they are given, each with a stack file.
func Stacks(t testing.TB, dir string, stacks ...*store.Stack) *store.FSStore {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	st, err := store.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range stacks {
		files := folder(st, s.Name)
		if s.Git != nil {
			files = filepath.Join(files, "repo", s.Git.Folder)
		}
		if err := os.MkdirAll(files, 0700); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(files, s.EffectiveEntrypoint()), []byte("config { name = \""+s.Name+"\" }\n"))
		meta, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(folder(st, s.Name), "meta.json"), meta)
	}
	return st
}

// Unlisted makes the store's list of stacks fail until the test ends.
func Unlisted(t testing.TB, st *store.FSStore) { deny(t, filepath.Dir(folder(st, "any"))) }

// Unreadable makes a file of the stack fail to open until the test ends.
func Unreadable(t testing.TB, st *store.FSStore, stack, file string) {
	deny(t, filepath.Join(folder(st, stack), file))
}

// Forgetful makes the store fail to save who made a stack.
func Forgetful(st *store.FSStore) {
	st.SetMetadataObserver(func(c store.MetadataChange) (store.MetadataCommit, error) {
		return store.MetadataCommit{ID: "made", Done: func(error) {
			if c.After != nil {
				_ = os.Chmod(filepath.Join(folder(st, c.After.Name), "meta.json"), 0400)
			}
		}}, nil
	})
}

func folder(st *store.FSStore, stack string) string {
	repo, _ := st.RepoDir(stack)
	return filepath.Dir(repo)
}

func deny(t testing.TB, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err == nil {
		err = os.Chmod(path, 0)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, info.Mode()) })
}

func write(t testing.TB, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}
