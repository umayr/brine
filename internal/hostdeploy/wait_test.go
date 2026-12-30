package hostdeploy

import (
	"errors"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/testutil"
)

// On a protected stack another person's plan stays open beside the review that
// waits, and approving it is what replaces the wait.
func TestAWaitBesideAPlanThatWaitsForApproval(t *testing.T) {
	t.Parallel()
	f := newFake()
	s, in, _ := protect(t, f)
	owner := signedIn(t, auth.RoleOwner)
	load := func(rec *Record) *Record {
		got, err := s.Store.Load(rec.StackID, rec.RequestID)
		testutil.OK(t, err)
		return got
	}
	plan := f.plan.GetPlan()
	plan.Runs = []*agentapi.PlannedRun{{Run: "11111111111111111111111111111111", Job: "backup",
		OnDeploy: agentapi.JobOnDeploy_JOB_ON_DEPLOY_WAIT, State: agentapi.JobRunState_JOB_RUN_STATE_RUNNING}}
	old := planAs(t, s, owner, in)
	plannedBy(t, s, old, "sso:bob")
	_, err := s.MarkWaiting(owner, applyIn(old, in), Wait{By: "admin"})
	testutil.OK(t, err)

	plan.Runs = nil
	theirs := planAs(t, s, owner, in)
	plannedBy(t, s, theirs, "sso:carol")
	mine := planAs(t, s, owner, in)
	send := func(rec *Record) (*Run, error) {
		ask := applyIn(rec, in)
		ask.Seen = true
		return s.Apply(owner, ask)
	}
	if _, err := send(mine); !errors.Is(err, ErrOwnPlan) {
		t.Fatal(err)
	}
	if load(old).Waits == nil || load(theirs).State != StateReviewed {
		t.Fatal("a plan or a refused send removed one that waits")
	}

	f.apply = done()
	run, err := send(theirs)
	testutil.OK(t, err)
	wait(t, run)
	if got := load(old); got.Waits != nil || got.WaitEnded != WaitReplaced {
		t.Fatalf("%+v, %q", got.Waits, got.WaitEnded)
	}
	if got := load(theirs); got.ReplacedWait != "admin" {
		t.Fatalf("%q", got.ReplacedWait)
	}
}
