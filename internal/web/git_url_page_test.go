package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/store"
)

func TestStackPageNamesTheSSHUser(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	r.handler.git = gitpkg.New()
	repo, err := r.store.RepoDir("g")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("amends \"dill.pkl\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.CreateFromGit("g", &store.GitSource{URL: "git@example.invalid:org/repo.git", Branch: "main"}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	if page := r.do("GET", "/stacks/g", r.session, nil).Body.String(); strings.Count(page, "git@example.invalid:org/repo.git") != 2 {
		t.Fatalf("the page does not name the repository as it is cloned: %s", page)
	}
}
