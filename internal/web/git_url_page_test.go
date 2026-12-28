package web

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

func TestStackPageNamesTheSSHUser(t *testing.T) {
	t.Parallel()
	r, _ := newLocalDeployRig(t)
	repo := testutil.Repo(t, r.store, "g")
	testutil.Write(t, filepath.Join(repo, "compose.pkl"), "amends \"dill.pkl\"\n")
	if _, err := r.store.CreateFromGit("g", "", "g", &store.GitSource{URL: "git@example.invalid:org/repo.git", Branch: "main"}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	if page := r.do("GET", "/stacks/local/g", r.session, nil).Body.String(); strings.Count(page, "git@example.invalid:org/repo.git") != 1 {
		t.Fatalf("the page does not name the repository as it is cloned: %s", page)
	}
}

// The editor page of a read-only repository offers no editing, as the stack
// page does not.
func TestReadOnlyGitStackIsNotEdited(t *testing.T) {
	t.Parallel()
	r, _ := newLocalDeployRig(t)
	recipes := testutil.Recipes(t, "")
	r.handler.Recipes = recipes
	repo := testutil.Repo(t, r.store, "g")
	testutil.Write(t, filepath.Join(repo, "compose.pkl"), "amends \"dill.pkl\"\n")
	if _, err := r.store.CreateFromGit("g", "", "g", &store.GitSource{URL: "https://example.invalid/repo.git", Branch: "main", ReadOnly: true}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	w := r.do("GET", "/stacks/local/g/edit", r.session, nil)
	page := w.Body.String()
	if w.Code != 200 || !strings.Contains(page, `id="pkl-readonly"`) {
		t.Fatalf("not shown: %d %s", w.Code, page)
	}
	for _, offer := range []string{`id="editor-form"`, "new-file-modal", ">Save<", "insertSnippet('", "Set as entrypoint", "Delete file", `id="replace-file-form"`} {
		if strings.Contains(page, offer) {
			t.Errorf("offers %s", offer)
		}
	}
}
