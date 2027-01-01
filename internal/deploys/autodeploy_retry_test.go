package deploys

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// A deploy the host declined for a passing reason changed nothing, so the same
// commit is sent again, three times in all.
func TestGitAutoDeploySendsADeclinedCommitAgain(t *testing.T) {
	for name, refusal := range map[string]*agentapi.Refusal{
		"lock":   {Reason: "stack_busy"},
		"engine": {Reason: "engine_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.gitRepo(t)
			r.host.ApplyRefusal = refusal
			for try := 1; try <= 3; try++ {
				out, err := r.AutoDeployGit(t.Context(), "g")
				if err != nil || !out.Deploy.Sent || r.host.Applies != try || out.Deploy.Record.Outcome != hostdeploy.OutcomeDeclined {
					t.Fatalf("try %d: %+v %v (applies %d)", try, out, err, r.host.Applies)
				}
			}
			out, err := r.AutoDeployGit(t.Context(), "g")
			if err != nil || !out.AlreadySent || string(out.Sent.Reason) != refusal.Reason || r.host.Applies != 3 {
				t.Fatalf("after the limit: %+v %v (applies %d)", out, err, r.host.Applies)
			}
		})
	}
}

// Anything else is sent once: the answer may not be nothing, or will not change.
func TestGitAutoDeployDoesNotSendTheRestAgain(t *testing.T) {
	for _, reason := range []string{"data_unknown", "check_failed", "snapshot_failed", "image_unavailable", "ownership_conflict"} {
		t.Run(reason, func(t *testing.T) {
			r := newRig(t)
			r.gitRepo(t)
			r.host.ApplyRefusal = &agentapi.Refusal{Reason: reason}
			if out, err := r.AutoDeployGit(t.Context(), "g"); err != nil || !out.Deploy.Sent {
				t.Fatalf("%+v %v", out, err)
			}
			if out, err := r.AutoDeployGit(t.Context(), "g"); err != nil || !out.AlreadySent || r.host.Applies != 1 {
				t.Fatalf("again: %+v %v (applies %d)", out, err, r.host.Applies)
			}
		})
	}
}

// Waiting for the stack's lock in vain is not a failed pull.
func TestGitAutoDeploySaysTheStackIsBusy(t *testing.T) {
	r := newRig(t)
	r.gitRepo(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := r.AutoDeployGit(ctx, "g")
	if !errors.Is(err, ErrGitBusy) || errors.Is(err, ErrGitPull) || r.host.Applies != 0 {
		t.Fatalf("%v (applies %d)", err, r.host.Applies)
	}
}

// A stack that Stop all stopped is not deployed by Git auto-deploy, which says
// why and raises no alert.
func TestGitAutoDeployLeavesAStackStoppedForMaintenance(t *testing.T) {
	r := newRig(t)
	push := r.gitRepo(t)
	stopped := true
	r.Maintained = func(*store.Stack) bool { return stopped }
	push("amends \"x\"\n// newer\n")
	checkout := func() string {
		t.Helper()
		text, err := r.stacks.ReadFile("g", "compose.pkl")
		testutil.OK(t, err)
		return text
	}
	was, told := checkout(), 0
	g := NewAutoDeployer(r.Service, func(context.Context, store.StackID, string) { told++ })
	g.Poll(t.Context())
	g.workers.Wait()
	st, err := r.stacks.Get("g")
	testutil.OK(t, err)
	last := r.LastAutoDeploy(st)
	if r.host.Applies != 0 || checkout() != was || told != 0 || last == nil || last.State != "maintenance" {
		t.Fatalf("applies %d, told %d, last %+v, checkout %q", r.host.Applies, told, last, checkout())
	}
	if _, err := r.AutoDeployGit(t.Context(), "g"); !errors.Is(err, ErrMaintained) || r.Reason(err) != webhooks.ReasonMaintenance {
		t.Fatalf("%v, %q", err, r.Reason(err))
	}
	// Once it is back, the commit is deployed.
	stopped = false
	if out, err := r.AutoDeployGit(t.Context(), "g"); err != nil || !out.Deploy.Sent {
		t.Fatalf("%+v %v", out, err)
	}
}

// A Stop all that comes while a commit is pulled and planned keeps it from
// being sent.
func TestStopAllWhileACommitIsPlannedSendsNothing(t *testing.T) {
	r := newRig(t)
	push := r.gitRepo(t)
	asks := 0
	r.Maintained = func(*store.Stack) bool { asks++; return asks > 1 }
	push("amends \"x\"\n// newer\n")
	if out, err := r.AutoDeployGit(t.Context(), "g"); !errors.Is(err, ErrMaintained) || out.Deploy.Sent || r.host.Applies != 0 {
		t.Fatalf("%+v %v, applies %d", out, err, r.host.Applies)
	}
	records, err := r.Records("g")
	testutil.OK(t, err)
	if slices.ContainsFunc(records, func(r *hostdeploy.Record) bool { return r.State == hostdeploy.StateReviewed }) {
		t.Error("a plan is left open")
	}
}
