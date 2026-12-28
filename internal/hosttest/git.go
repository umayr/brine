package hosttest

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/internal/store"
)

// GitStack makes the Git stack "g", with auto-deploy on, as a clone of a local
// bare origin, and returns a function that pushes a new commit to it.
func GitStack(t *testing.T, stacks *store.FSStore) (push func(body string)) {
	t.Helper()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	git := func(dir string, args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-c", "user.email=t@example.invalid", "-c", "user.name=t", "-c", "init.defaultBranch=main"}, args...)...)
		c.Dir = dir
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	base := t.TempDir()
	origin, seed := filepath.Join(base, "origin.git"), filepath.Join(base, "seed")
	git(base, "init", "-q", "--bare", origin)
	git(base, "clone", "-q", origin, seed)
	push = func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(seed, "compose.pkl"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		git(seed, "add", ".")
		git(seed, "commit", "-q", "-m", body)
		git(seed, "push", "-q", "origin", "HEAD:main")
	}
	push("amends \"dill.pkl\"\n")
	repo, err := stacks.RepoDir("g")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Dir(repo), 0o700); err != nil {
		t.Fatal(err)
	}
	git(base, "clone", "-q", "--branch", "main", origin, repo)
	if _, err = stacks.CreateFromGit("g", "", "g", &store.GitSource{URL: origin, Branch: "main", AutoDeploy: true}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	return push
}
