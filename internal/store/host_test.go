package store_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/internal/store"
)

func gitStack(t *testing.T, st *store.FSStore, name string, auto bool) {
	t.Helper()
	repo, _ := st.RepoDir(name)
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	src := &store.GitSource{URL: "https://example.invalid/r.git", Branch: "main", AutoDeploy: auto}
	if _, err := st.CreateFromGit(name, src, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
}

func TestSetHostIsDurableAndValidated(t *testing.T) {
	dir := t.TempDir()
	st, err := store.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("web", "x\n"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHost("web", "../h"); err == nil {
		t.Fatal("a path was accepted as a host id")
	}
	if err := st.SetHost("web", "h1"); err != nil {
		t.Fatal(err)
	}
	again, _ := store.NewFSStore(dir)
	if got, _ := again.Get("web"); got.Host != "h1" {
		t.Fatalf("host after reopening = %q", got.Host)
	}
	if err := st.SetHost("web", ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Get("web"); got.Host != "" {
		t.Fatalf("host = %q", got.Host)
	}
	if err := st.SetHost("missing", "h1"); err == nil {
		t.Fatal("a missing stack was given a host")
	}
}

func TestHostStacksRefuseAutoDeploy(t *testing.T) {
	st, _ := store.NewFSStore(t.TempDir())
	gitStack(t, st, "auto", true)
	if err := st.SetHost("auto", "h1"); !errors.Is(err, store.ErrHostAutomation) {
		t.Fatalf("moving a stack with auto-deploy: %v", err)
	}
	gitStack(t, st, "plain", false)
	if err := st.SetHost("plain", "h1"); err != nil {
		t.Fatal(err)
	}
	got, _ := st.Get("plain")
	src := *got.Git
	src.AutoDeploy = true
	if err := st.UpdateGitSource("plain", &src); !errors.Is(err, store.ErrHostAutomation) {
		t.Fatalf("enabling auto-deploy on a host stack: %v", err)
	}
	src.AutoDeploy = false
	if err := st.UpdateGitSource("plain", &src); err != nil {
		t.Fatalf("an ordinary settings change: %v", err)
	}
}
