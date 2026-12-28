// Package testutil is what the tests of several packages share.
package testutil

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/umayr/brine/internal/auth"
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

// OK ends the test when err is one.
func OK(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// NewFSStore is store.NewFSStore with each new stack's ID its name, so that a
// test can say which stack it means.
func NewFSStore(dir string) (*store.FSStore, error) {
	st, err := store.NewFSStore(dir)
	if err == nil {
		st.SetNewID(func(name string) store.StackID { return store.StackID(name) })
	}
	return st, err
}

// Stacks returns a store in dir, a temporary folder when that is "", that holds
// the stacks as they are given, each with a stack file.
func Stacks(t testing.TB, dir string, stacks ...*store.Stack) *store.FSStore {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	st, err := NewFSStore(dir)
	OK(t, err)
	for _, s := range stacks {
		id := cmp.Or(s.ID, store.StackID(s.Name))
		files := folder(st, id)
		if s.Git != nil {
			files = filepath.Join(files, "repo", s.Git.Folder)
		}
		Write(t, filepath.Join(files, s.EffectiveEntrypoint()), "name = \""+s.Name+"\"\n")
		meta, err := json.Marshal(s)
		OK(t, err)
		Write(t, filepath.Join(folder(st, id), "meta.json"), string(meta))
	}
	return st
}

// Unlisted makes the store's list of stacks fail until the test ends.
func Unlisted(t testing.TB, st *store.FSStore) { deny(t, filepath.Dir(folder(st, "any"))) }

// Unreadable makes a file of the stack fail to open until the test ends.
func Unreadable(t testing.TB, st *store.FSStore, stack store.StackID, file string) {
	deny(t, filepath.Join(folder(st, stack), file))
}

// Forgetful makes the store fail to save who made a stack.
func Forgetful(st *store.FSStore) {
	st.SetMetadataObserver(func(c store.MetadataChange) (store.MetadataCommit, error) {
		return store.MetadataCommit{ID: "made", Done: func(error) {
			if c.After != nil {
				_ = os.Chmod(filepath.Join(folder(st, c.After.ID), "meta.json"), 0400)
			}
		}}, nil
	})
}

func folder(st *store.FSStore, stack store.StackID) string {
	repo, _ := st.RepoDir(stack)
	return filepath.Dir(repo)
}

func deny(t testing.TB, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err == nil {
		err = os.Chmod(path, 0)
	}
	OK(t, err)
	t.Cleanup(func() { _ = os.Chmod(path, info.Mode()) })
}

// Create makes a stack in st.
func Create(t testing.TB, st *store.FSStore, name, recipe string) *store.Stack {
	t.Helper()
	stack, err := st.Create(name, recipe)
	OK(t, err)
	return stack
}

// Write writes a private file, and the private folders it is in.
func Write(t testing.TB, path, text string) {
	t.Helper()
	OK(t, os.MkdirAll(filepath.Dir(path), 0700))
	OK(t, os.WriteFile(path, []byte(text), 0600))
}

// Repo is the folder of a stack's checkout.
func Repo(t testing.TB, st *store.FSStore, name string) string {
	t.Helper()
	dir, err := st.RepoDir(store.StackID(name))
	OK(t, err)
	return dir
}

// Recipes returns a store of recipes in dir, a temporary folder when that is "".
func Recipes(t testing.TB, dir string) *store.FSRecipeStore {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	rs, err := store.NewFSRecipeStore(dir)
	OK(t, err)
	return rs
}

// Auth returns the sign-in that c describes.
func Auth(t testing.TB, c auth.Config) *auth.Authenticator {
	t.Helper()
	a, err := auth.New(c)
	OK(t, err)
	return a
}
