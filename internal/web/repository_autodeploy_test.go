package web

import (
	"context"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/repos"
	"github.com/umayr/brine/internal/store"
)

const repoRecipe = "amends \"dill.pkl\"\n"

// repoDeployRig has the stack g, which deploys by itself, of a repository at
// origin.
type repoDeployRig struct {
	*deployRig
	t        *testing.T
	service  *repos.Service
	origin   string
	repo, at string // the repository's id, and the stack's copy
}

func newRepoDeployRig(t *testing.T) *repoDeployRig {
	t.Helper()
	local, _ := newLocalDeployRig(t)
	r := &repoDeployRig{deployRig: local, t: t, origin: filepath.Join(t.TempDir(), "origin")}
	r.host.Actions = []string{"up", "recover"}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	r.commit(r.origin, "g/compose.pkl", repoRecipe)

	ctx := context.Background()
	var err error
	if r.at, err = r.store.RepoDir("g"); err != nil { // <data>/stacks/g/repo
		t.Fatal(err)
	}
	r.service = repos.New(filepath.Dir(filepath.Dir(filepath.Dir(r.at))), r.store, r.handler.git, r.handler.deploys.Lock)
	r.handler.EnableRepositories(r.service)
	r.remake(t)
	repo, err := r.service.Connect(ctx, repos.Spec{URL: "file://" + r.origin})
	if err != nil {
		t.Fatal(err)
	}
	r.repo = repo.ID
	st, err := r.service.Add(ctx, repo.ID, "g", "g", "", "")
	if err != nil {
		t.Fatal(err)
	}
	src := *st.Git
	src.AutoDeploy = true
	if err := r.store.UpdateGitSource("g", &src); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *repoDeployRig) commit(origin, name, body string) {
	r.t.Helper()
	if err := os.MkdirAll(filepath.Join(origin, filepath.Dir(name)), 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(origin, name), []byte(body), 0o600); err != nil {
		r.t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."}, {"-c", "user.email=t@example.invalid", "-c", "user.name=t", "commit", "-qm", "c"}} {
		if out, err := exec.Command("git", append([]string{"-C", origin}, args...)...).CombinedOutput(); err != nil {
			r.t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
}

// pass is what Brine does by itself, which has then deployed that many times.
func (r *repoDeployRig) pass(sends int) {
	r.t.Helper()
	if _, err := r.service.Sync(context.Background(), r.repo); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.handler.deploys.AutoDeployGit(context.Background(), "g"); err != nil || r.host.Applies != sends {
		r.t.Fatalf("applies %d, want %d: %v", r.host.Applies, sends, err)
	}
}

// A stack added from a repository deploys a commit only when its folder changed,
// and nothing while the repository cannot be fetched.
func TestRepositoryStackAutoDeploy(t *testing.T) {
	r := newRepoDeployRig(t)
	ctx, service, origin := context.Background(), r.service, r.origin
	st, err := r.store.Get("g")
	if err != nil {
		t.Fatal(err)
	}
	r.pass(1)
	r.commit(origin, "elsewhere/file", "x")
	r.pass(1)
	r.commit(origin, "g/compose.pkl", repoRecipe+"// two\n")
	r.pass(2)

	// Text typed in Brine deploys once its push has arrived, and not before.
	if out, err := exec.Command("git", "-C", origin, "config", "receive.denyCurrentBranch", "ignore").CombinedOutput(); err != nil {
		t.Fatal(err, out)
	}
	if err := errors.Join(service.SetAllowChanges(r.repo, true), service.WriteFile(ctx, st, "compose.pkl", repoRecipe+"// three\n", "alice")); err != nil {
		t.Fatal(err)
	}
	r.pass(2)
	review, err := service.Review(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Push(ctx, st, review.Token, ""); err != nil {
		t.Fatal(err)
	}
	r.pass(3)

	if err := os.Rename(origin, origin+".away"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Sync(ctx, r.repo); err == nil {
		t.Fatal("a repository that is not there was synchronised")
	}
	if _, err := r.handler.deploys.AutoDeployGit(ctx, "g"); !errors.Is(err, deploys.ErrGitPull) || r.host.Applies != 3 {
		t.Fatal(err, r.host.Applies)
	}
}

// move gives the repository the address to, as alice.
func (r *repoDeployRig) move(to string) repos.StackMove {
	r.t.Helper()
	to = "file://" + to
	change := repos.PlaceChange{URL: &to}
	review, err := r.service.ReviewPlace(context.Background(), r.repo, change)
	if err == nil {
		err = r.service.ChangePlace(context.Background(), r.repo, change, review.Token, "alice")
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return review.Stacks[0]
}

func (r *repoDeployRig) apply(sends int) {
	r.t.Helper()
	id := requestID(r.t, r.post("/web/stacks/g/host/plan", nil).Body.String())
	if w := r.post("/web/stacks/g/host/apply", url.Values{"request": {id}, "take_over": {"on"}}); w.Code != 200 || r.host.Applies != sends {
		r.t.Fatal(w.Code, w.Body)
	}
}

// approving has the stack need a second person, and backs it up with the job
// "save". What was sent before counts as approved.
func (r *repoDeployRig) approving() (backup func() error) {
	r.host.Actions = append(r.host.Actions, "job")
	set := &store.Approval{Required: true, By: "alice", At: time.Now().UTC()}
	r.svc.Approval = func(string) (*store.Approval, error) { return set, nil }
	return func() error {
		sent := r.host.Applies
		out, err := r.handler.deploys.Backup(context.Background(), "g", "save", "id", nil)
		if out.Sent != (err == nil) || r.host.Applies != sent && err != nil {
			r.t.Fatal(out.Sent, err)
		}
		return err
	}
}

// Other files at the new place are a person's to deploy first, and then
// auto-deploy goes on.
func TestMovedRepositoryWaitsForAPerson(t *testing.T) {
	r := newRepoDeployRig(t)
	ctx := context.Background()
	r.pass(1)
	other := filepath.Join(t.TempDir(), "other")
	text := repoRecipe + "// elsewhere\n"
	r.commit(other, "g/compose.pkl", text)
	if m := r.move(other); m.Same || !m.Held {
		t.Fatal(m)
	}

	held := func() {
		t.Helper()
		if _, err := r.service.Sync(ctx, r.repo); err != nil {
			t.Fatal(err)
		}
		if _, err := r.handler.deploys.AutoDeployGit(ctx, "g"); !errors.Is(err, hostdeploy.ErrMovedSource) || r.host.Applies != 1 {
			t.Fatal(err, r.host.Applies)
		}
		if _, err := r.handler.deploys.Backup(ctx, "g", "save", "id", nil); !errors.Is(err, hostdeploy.ErrMovedSource) {
			t.Fatal(err)
		}
	}
	held()
	r.commit(other, "g/compose.pkl", text+"// later\n")
	held()
	if page := r.page("/stacks/g"); !strings.Contains(page, `id="stack-moved-source"`) {
		t.Fatal("the stack's page does not say so")
	}

	// Nor is there a plan while the new place is only half there.
	unfinished := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(r.at))), "repositories", r.repo, "next")
	if err := os.Mkdir(unfinished, 0o700); err != nil {
		t.Fatal(err)
	}
	if w := r.post("/web/stacks/g/host/plan", nil); strings.Contains(w.Body.String(), "data-request=") {
		t.Fatal("planned", w.Body)
	}
	if err := os.Remove(unfinished); err != nil {
		t.Fatal(err)
	}
	r.apply(2)
	r.commit(other, "g/compose.pkl", text+"// last\n")
	r.pass(3)
}

// A stack with the same files goes on: its backup runs, also where that wants the
// files last approved, and auto-deploy sends the next change and not these again.
func TestMovedRepositoryWithTheSameFilesGoesOn(t *testing.T) {
	r := newRepoDeployRig(t)
	for name, text := range map[string]string{"g/conf/site.conf": "a", "g/run.sh": "#!/bin/sh\n"} {
		r.commit(r.origin, name, text)
	}
	if err := errors.Join(os.Chmod(filepath.Join(r.origin, "g/run.sh"), 0o700), os.Symlink("conf/site.conf", filepath.Join(r.origin, "g/link"))); err != nil {
		t.Fatal(err)
	}
	r.commit(r.origin, "g/more", "x")
	r.svc.BackupJob = func(context.Context, string) (string, error) { return "save", nil }
	r.pass(1)
	// Its files are older than the new copy will be.
	old := time.Now().Add(-48 * time.Hour)
	for _, name := range []string{"g/compose.pkl", "g/conf/site.conf", "g/conf"} {
		if err := os.Chtimes(filepath.Join(r.at, name), old, old); err != nil {
			t.Fatal(err)
		}
	}
	r.apply(2)
	backup := r.approving()
	if err := backup(); err != nil {
		t.Fatal(err)
	}

	last := r.host.Applies
	for _, name := range []string{"second", "third"} { // and once more from there
		other := filepath.Join(t.TempDir(), name)
		if out, err := exec.Command("git", "clone", "-q", r.origin, other).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
		r.commit(other, "README", name)
		r.commit(other, "g/README", name)
		if out, err := exec.Command("git", "-C", other, "rm", "-q", "g/README").CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
		r.commit(other, "README", name+" again")
		if m := r.move(other); !m.Same || m.Held {
			t.Fatal(m)
		}
		r.pass(last) // these files were sent
		if err := backup(); err != nil {
			t.Fatal(name, err)
		}
		last++
		r.origin = other
	}
	if page := r.page("/stacks/g"); strings.Contains(page, `id="stack-moved-source"`) {
		t.Fatal("it is held")
	}

	r.svc.Approval = func(string) (*store.Approval, error) { return nil, nil }
	r.commit(r.origin, "g/compose.pkl", repoRecipe+"// next\n")
	r.pass(last + 1)
}

// The names and contents alone are not all of it.
func TestMovedRepositoryWithAnotherModeIsHeld(t *testing.T) {
	r := newRepoDeployRig(t)
	r.pass(1)
	other := filepath.Join(t.TempDir(), "other")
	r.commit(other, "g/compose.pkl", repoRecipe)
	if err := os.Chmod(filepath.Join(other, "g/compose.pkl"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.commit(other, "README", "x")
	if m := r.move(other); m.Same || !m.Held || m.Note == "" {
		t.Fatal(m)
	}
}
