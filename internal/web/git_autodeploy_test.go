package web

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// gitAutoDeployStack makes the Git stack "g", with auto-deploy on, as a clone of
// a local bare origin, and returns a function that pushes a new commit to it.
func gitAutoDeployStack(t *testing.T, r *deployRig) (push func(body string)) {
	t.Helper()
	// A new stack rolls back, so the agent must be able to.
	if r.host.Actions == nil {
		r.host.Actions = []string{"up", "recover"}
	}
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
	repo, err := r.store.RepoDir("g")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Dir(repo), 0o700); err != nil {
		t.Fatal(err)
	}
	git(base, "clone", "-q", "--branch", "main", origin, repo)
	if _, err = r.store.CreateFromGit("g", &store.GitSource{URL: origin, Branch: "main", AutoDeploy: true}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	return push
}

func shortRef(t *testing.T, r *deployRig) string {
	t.Helper()
	repo, _ := r.store.RepoDir("g")
	ref, err := r.handler.git.ShortRef(context.Background(), repo)
	if err != nil || ref == "" {
		t.Fatalf("short ref: %q %v", ref, err)
	}
	return ref
}

// A local Git stack with auto-deploy on is pulled and deployed through Brine's
// own agent, each new commit once, and records which commit Git deployed.
func TestGitAutoDeploySendsEachNewCommitOnce(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	push := gitAutoDeployStack(t, r)
	ctx := context.Background()

	out, err := r.handler.deploys.AutoDeployGit(ctx, "g")
	first := shortRef(t, r)
	if err != nil || !out.Deploy.Sent || out.Commit != first || r.host.Applies != 1 {
		t.Fatalf("first commit: %+v %v (applies %d)", out, err, r.host.Applies)
	}
	rec := out.Deploy.Record
	if rec == nil || rec.Host != hostdeploy.LocalHost || rec.Actor != deploys.GitActor+first || rec.Revision != first || rec.Source != "git" {
		t.Fatalf("record: %+v", rec)
	}

	// Nothing new upstream: the commit was sent, so nothing is planned.
	plans := len(r.host.PlanReqs)
	if out, err = r.handler.deploys.AutoDeployGit(ctx, "g"); err != nil || !out.AlreadySent || out.Deploy.Sent || r.host.Applies != 1 || len(r.host.PlanReqs) != plans {
		t.Fatalf("same commit: %+v %v (applies %d)", out, err, r.host.Applies)
	}

	// A new commit upstream is pulled and sent.
	push("amends \"dill.pkl\"\n// two\n")
	out, err = r.handler.deploys.AutoDeployGit(ctx, "g")
	if second := shortRef(t, r); err != nil || !out.Deploy.Sent || out.Commit != second || second == first || r.host.Applies != 2 {
		t.Fatalf("second commit: %+v %v (applies %d)", out, err, r.host.Applies)
	}
}

// A paired host's Git stack auto-deploys the same way, to its host.
func TestGitAutoDeployOfAHostStackGoesToItsHost(t *testing.T) {
	r := newDeployRig(t)
	gitAutoDeployStack(t, r)
	if err := r.store.SetHost("g", "h1"); err != nil {
		t.Fatalf("a stack with auto-deploy moves to a host: %v", err)
	}
	out, err := r.handler.deploys.AutoDeployGit(context.Background(), "g")
	if err != nil || !out.Deploy.Sent || out.Deploy.Record == nil || out.Deploy.Record.Host != "h1" || r.host.Applies != 1 {
		t.Fatalf("%+v %v (applies %d)", out, err, r.host.Applies)
	}
}

// With local deploys off, local Git auto-deploy stays paused: the dill program
// has no unattended review, so nothing is pulled or deployed.
func TestLocalGitAutoDeployIsPausedWithoutBrinesOwnAgent(t *testing.T) {
	r := newDeployRig(t) // hosts on, local deploys off
	gitAutoDeployStack(t, r)
	st, _ := r.store.Get("g")
	if r.handler.deploys.AutoDeploys(st) {
		t.Fatal("a local stack auto-deploys on the dill program")
	}
	if _, err := r.handler.deploys.AutoDeployGit(context.Background(), "g"); !errors.Is(err, deploys.ErrAutoDeployOff) || r.host.Applies != 0 || len(r.host.PlanReqs) != 0 {
		t.Fatalf("%v (applies %d)", err, r.host.Applies)
	}
}

// Turning auto-deploy off stops it.
func TestGitAutoDeployRunsOnlyWhenItIsOn(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	gitAutoDeployStack(t, r)
	st, _ := r.store.Get("g")
	src := *st.Git
	src.AutoDeploy = false
	if err := r.store.UpdateGitSource("g", &src); err != nil {
		t.Fatal(err)
	}
	if _, err := r.handler.deploys.AutoDeployGit(context.Background(), "g"); !errors.Is(err, deploys.ErrAutoDeployOff) || r.host.Applies != 0 {
		t.Fatalf("off: %v", err)
	}
}

// A pull that fails deploys nothing.
func TestGitAutoDeployWithAFailedPullDeploysNothing(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	gitAutoDeployStack(t, r)
	repo, _ := r.store.RepoDir("g")
	c := exec.Command("git", "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
	c.Dir = repo
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	out, err := r.handler.deploys.AutoDeployGit(context.Background(), "g")
	if !errors.Is(err, deploys.ErrGitPull) || out.Deploy.Sent || r.host.Applies != 0 || len(r.host.PlanReqs) != 0 {
		t.Fatalf("%+v %v", out, err)
	}
}

// A refusal sends nothing, so the next pass tries the same commit again; a
// deploy that was sent and failed is not sent again for that commit.
func TestGitAutoDeployRetriesARefusalButNotAFailure(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	gitAutoDeployStack(t, r)
	ctx := context.Background()

	// The broker's label is refused before anything is applied.
	r.host.Existing = []*agentapi.Container{{Stack: "g", Labels: map[string]string{"dill.broker-handle": "x"}}}
	out, err := r.handler.deploys.AutoDeployGit(ctx, "g")
	if !errors.Is(err, hostdeploy.ErrTakeOverLabel) || out.Deploy.Sent || r.host.Applies != 0 {
		t.Fatalf("refused: %+v %v", out, err)
	}
	if recs, _ := r.svc.Store.List("g"); len(recs) != 0 {
		t.Fatalf("a refusal left records: %d", len(recs))
	}

	// Once the label is gone, the same commit is sent, and it fails.
	r.host.Existing = nil
	r.host.Outcome = "failed"
	if out, err = r.handler.deploys.AutoDeployGit(ctx, "g"); err != nil || !out.Deploy.Sent || r.host.Applies != 1 {
		t.Fatalf("retried: %+v %v", out, err)
	}
	if rec := out.Deploy.Record; rec == nil || rec.Outcome != hostdeploy.OutcomeFailed {
		t.Fatalf("record: %+v", rec)
	}

	// The failure was sent, so the commit is not sent again.
	plans := len(r.host.PlanReqs)
	if out, err = r.handler.deploys.AutoDeployGit(ctx, "g"); err != nil || !out.AlreadySent || r.host.Applies != 1 || len(r.host.PlanReqs) != plans {
		t.Fatalf("after the failure: %+v %v (applies %d)", out, err, r.host.Applies)
	}
}

// The stack's lock is held from the pull until the plan has read the source, so
// a person's pull or push cannot change the commit the record names, and it is
// let go before the deploy is applied.
func TestGitAutoDeployHoldsTheStackUntilThePlanIsMade(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	gitAutoDeployStack(t, r)
	r.handler.agent = agent.NewLocalAgent(r.local, dill.New())
	r.remake(t)
	runner := r.handler.agent.Dill()
	tryLock := func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		unlock, err := runner.LockStackContext(ctx, "g")
		if err != nil {
			return false
		}
		unlock()
		return true
	}
	var duringPlan, duringApply bool
	r.host.OnPlan = func() { duringPlan = tryLock() }
	r.host.OnApply = func() { duringApply = tryLock() }
	out, err := r.handler.deploys.AutoDeployGit(context.Background(), "g")
	if err != nil || !out.Deploy.Sent {
		t.Fatalf("%+v %v", out, err)
	}
	if duringPlan || !duringApply || !tryLock() {
		t.Fatalf("lock free while planning %v, while applying %v", duringPlan, duringApply)
	}
}

// The files of a stack that is being moved stay as they are, too.
func TestGitAutoDeployPullsNothingOfAMovingStack(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	gitAutoDeployStack(t, r)
	r.handler.agent = agent.NewLocalAgent(r.local, dill.New())
	r.remake(t)
	r.handler.hostDeploy.Moving = func(string) error { return hostdeploy.ErrStackMoving }
	out, err := r.handler.deploys.AutoDeployGit(context.Background(), "g")
	if !errors.Is(err, hostdeploy.ErrStackMoving) || out.Deploy.Sent || r.host.Applies != 0 {
		t.Fatalf("%+v %v (applies %d)", out, err, r.host.Applies)
	}
}

// The stack page and the stack list show the last auto-deploy pass: what it came
// to, the commit, the reason word and when; and nothing from before it ran.
func TestGitAutoDeployStatusShowsOnTheStackPages(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	gitAutoDeployStack(t, r)
	page := func() string { return r.do("GET", "/stacks/g", r.session, nil).Body.String() }
	list := func() string { return r.do("GET", "/web/stacks", r.session, nil).Body.String() }
	if body := page(); !strings.Contains(body, `id="git-auto-deploy-last"`) || !strings.Contains(body, "None since Brine started") {
		t.Fatalf("before a pass: %s", body)
	}
	at := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	r.handler.deploys.NoteAutoDeploy("g", deploys.AutoDeployStatus{Commit: "abc1234", State: "refused", Reason: "plan_refused", At: at})
	body := page()
	for _, want := range []string{">Refused<", "abc1234", `data-git-auto-reason>plan_refused<`, `<time data-relative datetime="2026-12-19T10:00:00Z"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q: %s", want, body)
		}
	}
	if body = list(); !strings.Contains(body, ">auto-deploy refused<") || !strings.Contains(body, "Last auto-deploy: abc1234 Refused (plan_refused), 2026-12-19 10:00:00 UTC") {
		t.Fatalf("list: %s", body)
	}
	if !strings.Contains(body, `data-level="waiting"`) || strings.Contains(body, `data-level="wrong"`) {
		t.Fatalf("refused tone: %s", body)
	}
	// A failure has the error tone, as on the stack page.
	r.handler.deploys.NoteAutoDeploy("g", deploys.AutoDeployStatus{Commit: "abc1234", State: "failed", Reason: "engine_error", At: at})
	if body = list(); !strings.Contains(body, "Last auto-deploy: abc1234 Failed (engine_error), 2026-12-19 10:00:00 UTC") || !strings.Contains(body, `data-level="wrong"`) || !strings.Contains(body, ">auto-deploy failed<") {
		t.Fatalf("failed: %s", body)
	}
	r.handler.deploys.NoteAutoDeploy("g", deploys.AutoDeployStatus{Commit: "def5678", State: "succeeded", At: at})
	if body = list(); !strings.Contains(body, "Last auto-deploy: def5678 Succeeded") || strings.Contains(body, "auto-deploy refused") || strings.Contains(body, "auto-deploy failed") {
		t.Fatalf("succeeded: %s", body)
	}
	// With auto-deploy off, an earlier pass is not shown.
	st, _ := r.store.Get("g")
	src := *st.Git
	src.AutoDeploy = false
	if err := r.store.UpdateGitSource("g", &src); err != nil {
		t.Fatal(err)
	}
	if body = page(); strings.Contains(body, "git-auto-deploy-last") || strings.Contains(body, "def5678") {
		t.Fatalf("off: %s", body)
	}
}

// A pass whose commit was already sent says so and names that deploy's record.
func TestGitAutoDeployNamesTheEarlierSend(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	gitAutoDeployStack(t, r)
	first, err := r.handler.deploys.AutoDeployGit(context.Background(), "g")
	if err != nil || !first.Deploy.Sent {
		t.Fatalf("%+v %v", first, err)
	}
	again, err := r.handler.deploys.AutoDeployGit(context.Background(), "g")
	if err != nil || !again.AlreadySent || again.Sent == nil || again.Sent.RequestID != first.Deploy.Record.RequestID {
		t.Fatalf("%+v %v", again, err)
	}
}

// Upgrading to a Brine that asks about leftover volumes on this machine holds no
// auto-deploy of a stack that is there already: one whose containers exist, or
// one deployed before and since torn down. Only volumes that nothing accounts
// for wait for the confirmation.
func TestLocalGitAutoDeployAsksOnlyAboutUnaccountedVolumes(t *testing.T) {
	volumes := []*agentapi.Volume{{Name: "g_data", Stack: "g"}}
	ctx := context.Background()
	rig := func(t *testing.T) (*deployRig, func(string)) {
		r, _ := newLocalDeployRig(t)
		r.host.Volumes = volumes
		return r, gitAutoDeployStack(t, r)
	}
	t.Run("containers exist", func(t *testing.T) {
		r, _ := rig(t)
		r.host.Existing = []*agentapi.Container{{Name: "g-web-1", Stack: "g"}}
		if out, err := r.handler.deploys.AutoDeployGit(ctx, "g"); err != nil || !out.Deploy.Sent || r.host.Applies != 1 {
			t.Fatalf("%+v %v", out, err)
		}
	})
	t.Run("deployed before", func(t *testing.T) {
		r, push := rig(t)
		r.host.Volumes = nil
		if _, err := r.handler.deploys.AutoDeployGit(ctx, "g"); err != nil {
			t.Fatal(err)
		}
		r.host.Volumes = volumes // and no container, as after a Teardown
		push("amends \"dill.pkl\"\n// two\n")
		if out, err := r.handler.deploys.AutoDeployGit(ctx, "g"); err != nil || !out.Deploy.Sent || r.host.Applies != 2 {
			t.Fatalf("%+v %v", out, err)
		}
	})
	t.Run("only volumes", func(t *testing.T) {
		r, _ := rig(t)
		var takeOver *hostdeploy.TakeOverError
		if out, err := r.handler.deploys.AutoDeployGit(ctx, "g"); !errors.As(err, &takeOver) || out.Deploy.Sent || r.host.Applies != 0 {
			t.Fatalf("%+v %v", out, err)
		}
	})
}
