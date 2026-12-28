package deploys

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

func shortRef(t *testing.T, r *rig) string {
	t.Helper()
	repo, _ := r.stacks.RepoDir("g")
	ref, err := r.git.ShortRef(t.Context(), repo)
	if err != nil || ref == "" {
		t.Fatalf("short ref: %q %v", ref, err)
	}
	return ref
}

// A local Git stack with auto-deploy on is pulled and deployed through Brine's
// own agent, each new commit once, and records which commit Git deployed.
func TestGitAutoDeploySendsEachNewCommitOnce(t *testing.T) {
	r := newRig(t)
	push := r.gitRepo(t)
	ctx := t.Context()

	out, err := r.AutoDeployGit(ctx, "g")
	first := shortRef(t, r)
	if err != nil || !out.Deploy.Sent || out.Commit != first || r.host.Applies != 1 {
		t.Fatalf("first commit: %+v %v (applies %d)", out, err, r.host.Applies)
	}
	rec := out.Deploy.Record
	if rec == nil || rec.Host != hostdeploy.LocalHost || rec.Actor != GitActor+first || rec.Revision != first || rec.Source != "git" {
		t.Fatalf("record: %+v", rec)
	}

	// Nothing new upstream: the commit was sent, so nothing is planned.
	plans := len(r.host.PlanReqs)
	if out, err = r.AutoDeployGit(ctx, "g"); err != nil || !out.AlreadySent || out.Deploy.Sent || r.host.Applies != 1 || len(r.host.PlanReqs) != plans {
		t.Fatalf("same commit: %+v %v (applies %d)", out, err, r.host.Applies)
	}

	// A new commit upstream is pulled and sent.
	push("amends \"dill.pkl\"\n// two\n")
	out, err = r.AutoDeployGit(ctx, "g")
	if second := shortRef(t, r); err != nil || !out.Deploy.Sent || out.Commit != second || second == first || r.host.Applies != 2 {
		t.Fatalf("second commit: %+v %v (applies %d)", out, err, r.host.Applies)
	}
}

// A paired host's Git stack auto-deploys the same way, to its host.
func TestGitAutoDeployOfAHostStackGoesToItsHost(t *testing.T) {
	r := newRig(t)
	r.gitRepo(t)
	if err := r.stacks.SetHost("g", "h1"); err != nil {
		t.Fatalf("a stack with auto-deploy moves to a host: %v", err)
	}
	out, err := r.AutoDeployGit(t.Context(), "g")
	if err != nil || !out.Deploy.Sent || out.Deploy.Record == nil || out.Deploy.Record.Host != "h1" || r.host.Applies != 1 {
		t.Fatalf("%+v %v (applies %d)", out, err, r.host.Applies)
	}
}

// With local deploys off, local Git auto-deploy stays paused: the dill program
// has no unattended review, so nothing is pulled or deployed.
func TestLocalGitAutoDeployIsPausedWithoutBrinesOwnAgent(t *testing.T) {
	r := newRig(t, func(d *Deps) { d.Hosts.Local = nil })
	r.gitRepo(t)
	st, _ := r.stacks.Get("g")
	if r.AutoDeploys(st) {
		t.Fatal("a local stack auto-deploys on the dill program")
	}
	if _, err := r.AutoDeployGit(t.Context(), "g"); !errors.Is(err, ErrAutoDeployOff) || r.host.Applies != 0 || len(r.host.PlanReqs) != 0 {
		t.Fatalf("%v (applies %d)", err, r.host.Applies)
	}
}

// Turning auto-deploy off stops it.
func TestGitAutoDeployRunsOnlyWhenItIsOn(t *testing.T) {
	r := newRig(t)
	r.gitRepo(t)
	st, _ := r.stacks.Get("g")
	src := *st.Git
	src.AutoDeploy = false
	testutil.OK(t, r.stacks.UpdateGitSource("g", &src))
	if _, err := r.AutoDeployGit(t.Context(), "g"); !errors.Is(err, ErrAutoDeployOff) || r.host.Applies != 0 {
		t.Fatalf("off: %v", err)
	}
}

// A pull that fails deploys nothing.
func TestGitAutoDeployWithAFailedPullDeploysNothing(t *testing.T) {
	r := newRig(t)
	r.gitRepo(t)
	repo, _ := r.stacks.RepoDir("g")
	c := exec.Command("git", "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
	c.Dir = repo
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	out, err := r.AutoDeployGit(t.Context(), "g")
	if !errors.Is(err, ErrGitPull) || out.Deploy.Sent || r.host.Applies != 0 || len(r.host.PlanReqs) != 0 {
		t.Fatalf("%+v %v", out, err)
	}
}

// A refusal sends nothing, so the next pass tries the same commit again; a
// deploy that was sent and failed is not sent again for that commit.
func TestGitAutoDeployRetriesARefusalButNotAFailure(t *testing.T) {
	r := newRig(t)
	r.gitRepo(t)
	ctx := t.Context()

	// The broker's label is refused before anything is applied.
	r.host.Existing = []*agentapi.Container{{Stack: "g", Labels: map[string]string{"dill.broker-handle": "x"}}}
	out, err := r.AutoDeployGit(ctx, "g")
	if !errors.Is(err, hostdeploy.ErrTakeOverLabel) || out.Deploy.Sent || r.host.Applies != 0 {
		t.Fatalf("refused: %+v %v", out, err)
	}
	if recs, _ := r.Requests.Store.List("g"); len(recs) != 0 {
		t.Fatalf("a refusal left records: %d", len(recs))
	}

	// Once the label is gone, the same commit is sent, and it fails.
	r.host.Existing = nil
	r.host.Outcome = "failed"
	if out, err = r.AutoDeployGit(ctx, "g"); err != nil || !out.Deploy.Sent || r.host.Applies != 1 {
		t.Fatalf("retried: %+v %v", out, err)
	}
	if rec := out.Deploy.Record; rec == nil || rec.Outcome != hostdeploy.OutcomeFailed {
		t.Fatalf("record: %+v", rec)
	}

	// The failure was sent, so the commit is not sent again.
	plans := len(r.host.PlanReqs)
	if out, err = r.AutoDeployGit(ctx, "g"); err != nil || !out.AlreadySent || r.host.Applies != 1 || len(r.host.PlanReqs) != plans {
		t.Fatalf("after the failure: %+v %v (applies %d)", out, err, r.host.Applies)
	}
}

// The stack's lock is held from the pull until the plan has read the source, so
// a person's pull or push cannot change the commit the record names, and it is
// let go before the deploy is applied.
func TestGitAutoDeployHoldsTheStackUntilThePlanIsMade(t *testing.T) {
	runner := dill.New()
	r := newRig(t, func(d *Deps) { d.Dill = runner })
	r.gitRepo(t)
	tryLock := func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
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
	out, err := r.AutoDeployGit(t.Context(), "g")
	if err != nil || !out.Deploy.Sent {
		t.Fatalf("%+v %v", out, err)
	}
	if duringPlan || !duringApply || !tryLock() {
		t.Fatalf("lock free while planning %v, while applying %v", duringPlan, duringApply)
	}
}

// The files of a stack that is being moved stay as they are, too.
func TestGitAutoDeployPullsNothingOfAMovingStack(t *testing.T) {
	r := newRig(t)
	r.gitRepo(t)
	r.Requests.Moving = func(store.StackID) error { return hostdeploy.ErrStackMoving }
	out, err := r.AutoDeployGit(t.Context(), "g")
	if !errors.Is(err, hostdeploy.ErrStackMoving) || out.Deploy.Sent || r.host.Applies != 0 {
		t.Fatalf("%+v %v (applies %d)", out, err, r.host.Applies)
	}
}

// A pass whose commit was already sent says so and names that deploy's record.
func TestGitAutoDeployNamesTheEarlierSend(t *testing.T) {
	r := newRig(t)
	r.gitRepo(t)
	first, err := r.AutoDeployGit(t.Context(), "g")
	if err != nil || !first.Deploy.Sent {
		t.Fatalf("%+v %v", first, err)
	}
	again, err := r.AutoDeployGit(t.Context(), "g")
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
	ctx := t.Context()
	rig := func(t *testing.T) (*rig, func(string)) {
		r := newRig(t)
		r.host.Volumes = volumes
		return r, r.gitRepo(t)
	}
	t.Run("containers exist", func(t *testing.T) {
		r, _ := rig(t)
		r.host.Existing = []*agentapi.Container{{Name: "g-web-1", Stack: "g"}}
		if out, err := r.AutoDeployGit(ctx, "g"); err != nil || !out.Deploy.Sent || r.host.Applies != 1 {
			t.Fatalf("%+v %v", out, err)
		}
	})
	t.Run("deployed before", func(t *testing.T) {
		r, push := rig(t)
		r.host.Volumes = nil
		if _, err := r.AutoDeployGit(ctx, "g"); err != nil {
			t.Fatal(err)
		}
		r.host.Volumes = volumes // and no container, as after a Teardown
		push("amends \"dill.pkl\"\n// two\n")
		if out, err := r.AutoDeployGit(ctx, "g"); err != nil || !out.Deploy.Sent || r.host.Applies != 2 {
			t.Fatalf("%+v %v", out, err)
		}
	})
	t.Run("only volumes", func(t *testing.T) {
		r, _ := rig(t)
		var takeOver *hostdeploy.TakeOverError
		if out, err := r.AutoDeployGit(ctx, "g"); !errors.As(err, &takeOver) || out.Deploy.Sent || r.host.Applies != 0 {
			t.Fatalf("%+v %v", out, err)
		}
	})
}

// Git auto-deploy rolls back by the stack's setting, which is on for a new
// stack. A rolled-back commit is not sent again and does not become the deployed
// revision.
func TestGitAutoDeployRollsBackAndDoesNotResend(t *testing.T) {
	for _, target := range []string{"local", "paired"} {
		t.Run(target, func(t *testing.T) {
			r := newRig(t)
			r.gitRepo(t)
			if target == "paired" {
				testutil.OK(t, r.stacks.SetHost("g", "h1"))
			}
			r.host.Outcome, r.host.Resources = "failed", []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "g-app"}, Verb: "recreate", State: "restored"}}
			ctx := t.Context()
			out, err := r.AutoDeployGit(ctx, "g")
			if err != nil || !out.Deploy.Sent || !r.host.Applied.GetRequest().GetRollback() || out.Deploy.Record.RollbackState() != hostdeploy.RolledBack {
				t.Fatalf("%+v %v", out, err)
			}
			if status := recordStatus(out.Deploy.Record); status.State != "failed" || status.Reason != "rolled_back" {
				t.Fatalf("status: %+v", status)
			}
			if out, err = r.AutoDeployGit(ctx, "g"); err != nil || !out.AlreadySent || r.host.Applies != 1 {
				t.Fatalf("resent: %+v %v (applies %d)", out, err, r.host.Applies)
			}
		})
	}
}

// A Dill that refuses to roll back is sent nothing. Turning the setting off
// deploys without.
func TestGitAutoDeployNeverDropsRollback(t *testing.T) {
	r := newRig(t)
	r.host.RollbackRefusal = "the project has a pre-deploy job"
	r.gitRepo(t)
	testutil.OK(t, r.stacks.SetHost("g", "h1"))
	ctx := t.Context()
	out, err := r.AutoDeployGit(ctx, "g")
	if !errors.Is(err, hostdeploy.ErrRollbackRefused) || out.Deploy.Sent || r.host.Applies != 0 {
		t.Fatalf("%+v %v (applies %d)", out, err, r.host.Applies)
	}
	testutil.OK(t, r.stacks.SetAutoRollback("g", false))
	if out, err = r.AutoDeployGit(ctx, "g"); err != nil || !out.Deploy.Sent || r.host.Applied.GetRequest().GetRollback() {
		t.Fatalf("off: %+v %v", out, err)
	}
}

func TestPauseAutoDeploy(t *testing.T) {
	r := newRig(t)
	r.gitRepo(t)
	testutil.OK(t, r.PauseAutoDeploy("g"))
	if stack, err := r.stacks.Get("g"); err != nil || stack.Git.AutoDeploy {
		t.Fatalf("%+v %v", stack, err)
	}
	if err := r.PauseAutoDeploy("web"); !errors.Is(err, ErrPauseAutoDeploy) {
		t.Fatal(err)
	}
}

// An auto-deploy that was being planned when a go back paused it sends nothing.
func TestAutoDeployPausedWhilePlanningSendsNothing(t *testing.T) {
	r := newRig(t)
	r.gitRepo(t)
	r.host.OnPlan = func() {
		if err := r.PauseAutoDeploy("g"); err != nil {
			t.Error(err)
		}
	}
	if _, err := r.AutoDeployGit(context.Background(), "g"); !errors.Is(err, ErrAutoDeployOff) || r.host.Applies != 0 {
		t.Fatalf("%v, %d applies", err, r.host.Applies)
	}
}

// After the remote is rewound, or a person goes back, the branch's commit was
// sent before and another one runs: the status names that one, and does not say
// that the commit succeeded. Whether the commit is sent does not change.
func TestGitAutoDeployDoesNotSayAnEarlierCommitRuns(t *testing.T) {
	r := newRig(t)
	push := r.gitRepo(t)
	ctx := t.Context()
	first, err := r.AutoDeployGit(ctx, "g")
	testutil.OK(t, err)
	push("amends \"dill.pkl\"\n// two\n")
	second, err := r.AutoDeployGit(ctx, "g")
	testutil.OK(t, err)
	repo, _ := r.stacks.RepoDir("g")
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("--git-dir="+git("-C", repo, "remote", "get-url", "origin"), "update-ref", "refs/heads/main", git("-C", repo, "rev-parse", "HEAD~1"))
	remote, err := r.git.ReviewRemote(ctx, repo, "main")
	testutil.OK(t, err)
	_, err = r.git.UseRemote(ctx, repo, "main", remote.Token, nil)
	testutil.OK(t, err)

	status := func(why string) AutoDeployStatus {
		t.Helper()
		out, err := r.AutoDeployGit(ctx, "g")
		if err != nil || !out.AlreadySent || out.Commit != first.Commit || r.host.Applies != 2 {
			t.Fatalf("%s: %+v %v (applies %d)", why, out, err, r.host.Applies)
		}
		got, _ := gitAutoStatus(out, err, r.Reason, time.Now())
		return got
	}
	want := AutoDeployStatus{Commit: first.Commit, State: "superseded", Last: second.Commit, At: second.Deploy.Record.Sent()}
	if got := status("rewound"); got != want {
		t.Fatalf("rewound: %+v, want %+v", got, want)
	}
	// One the host declined replaced nothing, so the first commit still runs.
	declined := *second.Deploy.Record
	declined.Outcome = hostdeploy.OutcomeDeclined
	testutil.OK(t, r.Requests.Store.Save(&declined))
	if got := status("declined"); got.State != "succeeded" || got.Last != "" {
		t.Fatalf("declined: %+v", got)
	}
}

// Auto-deploy turned on again after a go back deploys the branch's commit as it
// does a new one: once, unless that commit runs or a request is open, and with
// the same refusals.
func TestAutoDeployTurnedOnAfterAGoBack(t *testing.T) {
	ctx := t.Context()
	turn := func(r *rig, on bool) {
		st, err := r.stacks.Get("g")
		testutil.OK(t, err)
		src := *st.Git
		src.AutoDeploy = on
		testutil.OK(t, r.stacks.UpdateGitSource("g", &src))
	}
	for name, tc := range map[string]struct {
		back   hostdeploy.Outcome // of the go back
		lost   bool               // the go back has no known outcome
		stays  bool               // the go back leaves auto-deploy on
		before func(r *rig)       // auto-deploy is turned on
		sends  int                // requests of three passes
		says   bool               // the switch says that the commit is deployed
		err    error              // of the first pass
		state  string             // after the last pass
	}{
		"sent once":               {sends: 1, says: true, state: "succeeded"},
		"it fails":                {before: func(r *rig) { r.host.Outcome = hostdeploy.OutcomeFailed }, sends: 1, says: true, state: "failed"},
		"the go back failed":      {back: hostdeploy.OutcomeFailed, before: func(r *rig) { r.host.Outcome = "" }, sends: 1, says: true, state: "succeeded"},
		"the commit runs":         {back: hostdeploy.OutcomeDeclined, before: func(r *rig) { r.host.Outcome = "" }, state: "succeeded"},
		"no known outcome":        {lost: true, before: func(r *rig) { r.host.NoResult = false }, err: new(hostdeploy.BlockedError), state: "refused"},
		"it was never turned off": {stays: true, state: "superseded"},
		"a second person approves": {before: func(r *rig) { testutil.OK(t, r.stacks.SetApproval("g", true, "owner")) },
			says: true, err: hostdeploy.ErrNeedsApproval, state: "waiting"},
		"a check refuses it": {before: func(r *rig) {
			r.host.Existing = []*agentapi.Container{{Stack: "g", Labels: map[string]string{"dill.broker-handle": "x"}}}
		}, says: true, err: hostdeploy.ErrTakeOverLabel, state: "refused"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			push := r.gitRepo(t)
			r.host.Images = []*agentapi.PlannedImage{hosttest.PlannedImage(hosttest.WebImage, "web")}
			r.host.Resources = []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "g-web", Service: "web"}, Verb: "create", State: "done", ImageId: "sha256:old"}}
			first, err := r.AutoDeployGit(ctx, "g")
			testutil.OK(t, err)
			push("amends \"dill.pkl\"\n// two\n")
			second, err := r.AutoDeployGit(ctx, "g")
			testutil.OK(t, err)
			rec := first.Deploy.Record
			r.host.Snapshots = []*agentapi.Snapshot{{SnapshotId: rec.SnapshotID, Stack: "g", Digest: rec.ArchiveDigest}}
			r.host.Outcome, r.host.NoResult = tc.back, tc.lost
			if back, err := r.GoBack(ctx, "g", "api: admin", rec.RequestID, !tc.stays); !back.Sent || back.Paused == tc.stays {
				t.Fatalf("go back: %+v %v", back, err)
			}
			if tc.before != nil {
				tc.before(r)
			}
			st, err := r.stacks.Get("g")
			testutil.OK(t, err)
			if got := r.TurnsOnWith(st, second.Commit); got != tc.says {
				t.Errorf("the switch says so: %v", got)
			}
			turn(r, true)
			applies := r.host.Applies
			for pass := range 3 {
				out, err := r.AutoDeployGit(ctx, "g")
				switch _, open := tc.err.(*hostdeploy.BlockedError); {
				case pass > 0:
				case open:
					if _, ok := errors.AsType[*hostdeploy.BlockedError](err); !ok {
						t.Fatalf("%+v %v", out, err)
					}
				case !errors.Is(err, tc.err):
					t.Fatalf("%+v %v", out, err)
				}
				status, _ := gitAutoStatus(out, err, r.Reason, time.Now())
				if pass == 2 && (status.State != tc.state || out.Commit != second.Commit) {
					t.Errorf("status: %+v", status)
				}
				turn(r, true) // saving the settings again changes nothing
			}
			if got := r.host.Applies - applies; got != tc.sends {
				t.Errorf("sent %d times, want %d", got, tc.sends)
			}
		})
	}
}
