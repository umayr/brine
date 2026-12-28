//go:build unix

package api

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

func TestGitActionsRejectUnavailableRepository(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	st := testutil.Stacks(t, filepath.Join(base, "data"))
	repo := testutil.Repo(t, st, "demo")
	testutil.Write(t, filepath.Join(repo, "compose.pkl"), "")
	if _, err := st.CreateFromGit("demo", "", "demo", &store.GitSource{URL: "synthetic"}, ""); err != nil {
		t.Fatal(err)
	}
	// The checkout is a link to another place.
	testutil.OK(t, os.Rename(repo, filepath.Join(base, "elsewhere")))
	testutil.OK(t, os.Symlink(filepath.Join(base, "elsewhere"), repo))
	marker := filepath.Join(base, "git-called")
	git := gitpkg.New()
	git.Binary = filepath.Join(base, "git")
	testutil.OK(t, os.WriteFile(git.Binary, []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0700))
	r := chi.NewRouter()
	mount(t, r, Deps{Stacks: st, Git: git, DeployTimeout: time.Second})
	for _, action := range []string{"pull", "push"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/api/stacks/local/demo/git/"+action, bytes.NewBufferString(`{}`)))
		if w.Code != 400 {
			t.Fatalf("%s: %d", action, w.Code)
		}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("git ran with an unsafe directory")
	}
}

func TestGitWorkspaceSymlinksCannotExposeOrOverwriteExternalFiles(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	st := testutil.Stacks(t, filepath.Join(base, "data"))
	repo := testutil.Repo(t, st, "demo")
	testutil.OK(t, os.MkdirAll(repo, 0700))
	compose := filepath.Join(repo, "compose.pkl")
	testutil.Write(t, compose, "")
	for _, item := range []struct{ name, content string }{{"preview.json", "synthetic-private-proof"}, {"proof-key", "synthetic-private-key"}, {"policy.json", "synthetic-private-policy"}} {
		target := filepath.Join(base, item.name)
		testutil.Write(t, target, item.content)
		testutil.OK(t, os.Symlink(target, filepath.Join(repo, item.name+".pkl")))
	}
	if _, err := st.CreateFromGit("demo", "", "demo", &store.GitSource{URL: "synthetic"}, ""); err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	mount(t, r, Deps{Stacks: st, DeployTimeout: time.Second})
	for _, item := range []struct{ name, content string }{{"preview.json", "synthetic-private-proof"}, {"proof-key", "synthetic-private-key"}, {"policy.json", "synthetic-private-policy"}} {
		filename := item.name + ".pkl"
		target := filepath.Join(base, item.name)
		url := "/api/stacks/local/demo/files/" + filename
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", url, nil))
		if w.Code == 200 || bytes.Contains(w.Body.Bytes(), []byte(item.content)) {
			t.Fatalf("symlink read: %d", w.Code)
		}
		w = httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("PUT", url, bytes.NewBufferString(`{"content":"overwrite"}`)))
		if w.Code == 200 || w.Code == 204 {
			t.Fatal("symlink write accepted")
		}
		data, err := os.ReadFile(target)
		if err != nil || string(data) != item.content {
			t.Fatal("external file modified")
		}
		if err = st.SetEntrypoint("demo", filename); err == nil {
			t.Fatal("symlink entrypoint accepted")
		}
	}
	outside := filepath.Join(base, "external")
	testutil.OK(t, os.Mkdir(outside, 0700))
	testutil.Write(t, filepath.Join(outside, "compose.pkl"), "outside")
	testutil.OK(t, os.Symlink(outside, filepath.Join(repo, "linked")))
	if err := st.UpdateGitSource("demo", &store.GitSource{URL: "synthetic", Folder: "linked"}); err == nil {
		t.Fatal("symlink folder accepted")
	}
	testutil.OK(t, os.Remove(compose))
	testutil.OK(t, os.Symlink(filepath.Join(base, "proof-key"), compose))
	if _, err := st.ReadPkl("demo"); err == nil {
		t.Fatal("symlink entrypoint read")
	}
	if _, err := st.Update("demo", "overwrite"); err == nil {
		t.Fatal("symlink entrypoint write")
	}
}

func TestGitPullCanRepairMissingOrSymlinkedEntrypoint(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"missing", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			base := t.TempDir()
			st := testutil.Stacks(t, filepath.Join(base, "data"))
			repo := testutil.Repo(t, st, "demo")
			testutil.OK(t, os.MkdirAll(repo, 0700))
			entry := filepath.Join(repo, "compose.pkl")
			testutil.Write(t, entry, "original")
			if _, err := st.CreateFromGit("demo", "", "demo", &store.GitSource{URL: "synthetic"}, ""); err != nil {
				t.Fatal(err)
			}
			testutil.OK(t, os.Remove(entry))
			outside := filepath.Join(base, "outside")
			testutil.Write(t, outside, "protected")
			if kind == "symlink" {
				testutil.OK(t, os.Symlink(outside, entry))
			}
			git := gitpkg.New()
			git.Binary = filepath.Join(base, "git")
			script := "#!/bin/sh\ncase \" $* \" in *\" merge --ff-only \"*) rm -f '" + entry + "'; printf repaired > '" + entry + "';; *\" rev-parse \"*) echo synthetic;; *\" rev-list \"*) echo 0;; esac\nexit 0\n"
			testutil.OK(t, os.WriteFile(git.Binary, []byte(script), 0700))
			r := chi.NewRouter()
			// This fixture verifies safe source repair, not process-start
			// latency. Concurrent normal/race suites exhausted the old 1s
			// budget (git status killed at 1.01s). Keep every safety assertion.
			mount(t, r, Deps{Stacks: st, Git: git, DeployTimeout: 10 * time.Second})
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("POST", "/api/stacks/local/demo/git/pull", nil))
			if w.Code != 200 {
				t.Fatalf("repair pull: %d %s", w.Code, w.Body.String())
			}
			content, err := st.ReadPkl("demo")
			if err != nil || content != "repaired" {
				t.Fatal("pull did not restore safe content")
			}
			target, err := os.ReadFile(outside)
			if err != nil || string(target) != "protected" {
				t.Fatal("unsafe target modified")
			}
		})
	}
}
