package web

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/repos"
)

// A stack added from a repository deploys a commit only when its folder changed,
// and nothing while the repository cannot be fetched.
func TestRepositoryStackAutoDeploy(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	if r.host.actions == nil {
		r.host.actions = []string{"up", "recover"}
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	r.handler.git = gitpkg.New()
	origin := filepath.Join(t.TempDir(), "origin")
	commit := func(name, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(origin, filepath.Dir(name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(origin, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."}, {"-c", "user.email=t@example.invalid", "-c", "user.name=t", "commit", "-qm", "c"}} {
			if out, err := exec.Command("git", append([]string{"-C", origin}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", args, err, out)
			}
		}
	}
	const recipe = "amends \"dill.pkl\"\n"
	commit("g/compose.pkl", recipe)

	ctx := context.Background()
	at, err := r.store.RepoDir("g") // <data>/stacks/g/repo
	if err != nil {
		t.Fatal(err)
	}
	service := repos.New(filepath.Dir(filepath.Dir(filepath.Dir(at))), r.store, r.handler.git, r.handler.LockStack)
	r.handler.EnableRepositories(service)
	repo, err := service.Connect(ctx, repos.Spec{URL: "file://" + origin})
	if err != nil {
		t.Fatal(err)
	}
	st, err := service.Add(ctx, repo.ID, "g", "g", "")
	if err != nil {
		t.Fatal(err)
	}
	src := *st.Git
	src.AutoDeploy = true
	if err := r.store.UpdateGitSource("g", &src); err != nil {
		t.Fatal(err)
	}
	pass := func(sends int) {
		t.Helper()
		if _, err := service.Sync(ctx, repo.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := r.handler.AutoDeployGit(ctx, "g"); err != nil || r.host.applies != sends {
			t.Fatalf("applies %d, want %d: %v", r.host.applies, sends, err)
		}
	}
	pass(1)
	commit("elsewhere/file", "x")
	pass(1)
	commit("g/compose.pkl", recipe+"// two\n")
	pass(2)

	// Text typed in Brine deploys once its push has arrived, and not before.
	if out, err := exec.Command("git", "-C", origin, "config", "receive.denyCurrentBranch", "ignore").CombinedOutput(); err != nil {
		t.Fatal(err, out)
	}
	if err := errors.Join(service.SetAllowChanges(repo.ID, true), service.WriteFile(ctx, st, "compose.pkl", recipe+"// three\n", "alice")); err != nil {
		t.Fatal(err)
	}
	pass(2)
	review, err := service.Review(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Push(ctx, st, review.Token, ""); err != nil {
		t.Fatal(err)
	}
	pass(3)

	if err := os.Rename(origin, origin+".away"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Sync(ctx, repo.ID); err == nil {
		t.Fatal("a repository that is not there was synchronised")
	}
	if _, err := r.handler.AutoDeployGit(ctx, "g"); !errors.Is(err, ErrGitPull) || r.host.applies != 3 {
		t.Fatal(err, r.host.applies)
	}
}
