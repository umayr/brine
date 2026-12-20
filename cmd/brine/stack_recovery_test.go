package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
)

func TestUnsafeOrMissingEntrypointRemainsDiscoverableAndRecoverable(t *testing.T) {
	for _, kind := range []string{"missing", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			st, err := store.NewFSStore(filepath.Join(root, "data"))
			if err != nil {
				t.Fatal(err)
			}
			repo, err := st.RepoDir("demo")
			if err != nil {
				t.Fatal(err)
			}
			if err = os.MkdirAll(repo, 0700); err != nil {
				t.Fatal(err)
			}
			entry := filepath.Join(repo, "compose.pkl")
			if err = os.WriteFile(entry, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			stack, err := st.CreateFromGit("demo", &store.GitSource{URL: "synthetic"}, "")
			if err != nil {
				t.Fatal(err)
			}
			if err = os.Remove(entry); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(root, "outside")
			if err = os.WriteFile(outside, []byte("sensitive-synthetic"), 0600); err != nil {
				t.Fatal(err)
			}
			if kind == "symlink" {
				if err = os.Symlink(outside, entry); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = st.Get("demo"); err != nil {
				t.Fatalf("metadata disappeared: %v", err)
			}
			list, err := st.List()
			if err != nil || len(list) != 1 || list[0].Name != "demo" {
				t.Fatal("stack missing from inventory")
			}
			if _, err = st.ReadPkl("demo"); err == nil {
				t.Fatal("unsafe content read")
			}
			if _, err = st.ReadFile("demo", "compose.pkl"); err == nil {
				t.Fatal("unsafe file read")
			}
			// The source check refuses the unsafe file before validation reads it.
			if err = stackSourceCheck(st)(stack.PklPath); err == nil {
				t.Fatal("unsafe source accepted")
			}
			runner := dill.New()
			runner.ResolveStack = stackPathResolver(st)
			runner.CheckSource = stackSourceCheck(st)
			if err = runner.Validate(context.Background(), stack.PklPath); err == nil {
				t.Fatal("unsafe source validated")
			}
			if err = st.WriteFile("demo", "repair.pkl", "repair"); err != nil {
				t.Fatalf("editor repair: %v", err)
			}
			if err = st.UpdateGitSource("demo", &store.GitSource{URL: "synthetic-repair"}); err != nil {
				t.Fatalf("git source repair: %v", err)
			}
			if err = st.SetEntrypoint("demo", "repair.pkl"); err != nil {
				t.Fatalf("entrypoint repair: %v", err)
			}
			repaired, err := st.ReadPkl("demo")
			if err != nil || repaired != "repair" {
				t.Fatal("repaired file unavailable")
			}
			outsideBytes, err := os.ReadFile(outside)
			if err != nil || string(outsideBytes) != "sensitive-synthetic" {
				t.Fatal("unsafe target changed")
			}
		})
	}
}

func TestUnsafeOrMissingWorkspaceCanBeReconfigured(t *testing.T) {
	for _, kind := range []string{"missing", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			st, err := store.NewFSStore(filepath.Join(root, "data"))
			if err != nil {
				t.Fatal(err)
			}
			repo, err := st.RepoDir("demo")
			if err != nil {
				t.Fatal(err)
			}
			folder := filepath.Join(repo, "nested")
			if err = os.MkdirAll(folder, 0700); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(folder, "compose.pkl"), []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("repaired"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err = st.CreateFromGit("demo", &store.GitSource{URL: "synthetic", Folder: "nested"}, ""); err != nil {
				t.Fatal(err)
			}
			if err = os.RemoveAll(folder); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(root, "outside")
			if err = os.Mkdir(outside, 0700); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(outside, "compose.pkl"), []byte("external"), 0600); err != nil {
				t.Fatal(err)
			}
			if kind == "symlink" {
				if err = os.Symlink(outside, folder); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = st.Get("demo"); err != nil {
				t.Fatalf("metadata unavailable: %v", err)
			}
			if _, err = st.ReadPkl("demo"); err == nil {
				t.Fatal("unsafe workspace content accepted")
			}
			if err = st.UpdateGitSource("demo", &store.GitSource{URL: "synthetic", Folder: ""}); err != nil {
				t.Fatalf("folder recovery failed: %v", err)
			}
			if content, err := st.ReadPkl("demo"); err != nil || content != "repaired" {
				t.Fatalf("safe folder unavailable: %v", err)
			}
		})
	}
}
