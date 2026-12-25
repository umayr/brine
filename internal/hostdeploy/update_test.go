package hostdeploy

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/umayr/brine/internal/agentapi"
)

// An update is Dill's up with every image pulled: the same plan, review and
// apply, on this machine and on a paired host, and a success is a deploy.
func TestUpdateIsAReviewedUpThatPulls(t *testing.T) {
	for _, host := range []string{LocalHost, "h1"} {
		t.Run(host, func(t *testing.T) {
			f := lifecycleHost()
			f.deploy.SecretFiles = false
			s, in := setup(t, f)
			in.Host, in.Action, in.Timeout = host, ActionUpdate, time.Minute
			rec, err := s.Plan(context.Background(), in)
			if err != nil || rec.State != StateReviewed || rec.ActionName() != ActionUpdate {
				t.Fatalf("plan: %+v %v", rec, err)
			}
			planned := f.planReqs[0].GetRequest()
			if planned.GetAction() != agentapi.DeployAction_DEPLOY_ACTION_UP || planned.GetPull() != agentapi.PullPolicy_PULL_POLICY_ALWAYS ||
				planned.GetForceRecreate() || planned.GetRecipe() == nil || planned.GetTimeout().AsDuration() != time.Minute {
				t.Fatalf("planned %v", planned)
			}
			succeeds(f)
			apply := applyIn(rec, in)
			apply.TakeOver = rec.TakeOver // a paired host's containers are not yet Brine's
			run, err := s.Apply(context.Background(), apply)
			if err != nil {
				t.Fatal(err)
			}
			wait(t, run)
			if !proto.Equal(f.lastReq.GetRequest(), planned) || f.lastReq.GetDigest() != planDigest(t, rec) {
				t.Fatalf("applied %v %q, reviewed %v", f.lastReq.GetRequest(), f.lastReq.GetDigest(), planned)
			}
			got, err := s.Store.Load("web", rec.RequestID)
			if err != nil || got.Outcome != OutcomeSucceeded {
				t.Fatalf("saved %+v %v", got, err)
			}
			if deployed, err := s.Store.Deployed("web", host, time.Time{}); err != nil || !deployed {
				t.Fatalf("deployed: %v %v", deployed, err)
			}
			// The drift check plans the deployed files without the pull, or every
			// updated stack would look changed.
			f.planReqs = nil
			if _, err := s.DriftPlan(context.Background(), got, in.Variables); err != nil {
				t.Fatal(err)
			}
			drift := f.planReqs[0].GetRequest()
			if drift.GetPull() != agentapi.PullPolicy_PULL_POLICY_UNSPECIFIED || drift.GetRecipe().GetSnapshotId() != got.SnapshotID {
				t.Fatalf("drift planned %v", drift)
			}
		})
	}
}

// An ordinary up never overrides the project's pull policy.
func TestUpDoesNotPullByItself(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	if _, err := s.Plan(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if got := f.planReqs[0].GetRequest().GetPull(); got != agentapi.PullPolicy_PULL_POLICY_UNSPECIFIED {
		t.Fatalf("up pulls %v", got)
	}
}

func TestUpdateWithAFailedPullIsFailed(t *testing.T) {
	f := lifecycleHost()
	f.deploy.SecretFiles = false
	s, in := setup(t, f)
	in.Action = ActionUpdate
	rec, err := s.Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	f.apply = &applyStream{msgs: []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Result{Result: &agentapi.DeployResult{Outcome: string(OutcomeFailed), Reason: "image_unavailable"}}}}}
	apply := applyIn(rec, in)
	apply.TakeOver = rec.TakeOver
	run, err := s.Apply(context.Background(), apply)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, run)
	got, err := s.Store.Load("web", rec.RequestID)
	if err != nil || got.Outcome != OutcomeFailed || got.Reason != "image_unavailable" || f.applies != 1 {
		t.Fatalf("saved %+v %v applies=%d", got, err, f.applies)
	}
}

// A host that does not offer up offers no update, and a saved update whose
// request lost its pull policy is never sent.
func TestUpdateRefusals(t *testing.T) {
	s, in := setup(t, removalHost("stop"))
	in.Action = ActionUpdate
	if _, err := s.Plan(context.Background(), in); !errors.Is(err, ErrNotDeployable) {
		t.Fatalf("plan on a host without up: %v", err)
	}
	s, in = setup(t, newFake())
	rec, err := s.Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	rec.Action = ActionUpdate
	if _, err := s.Request(rec, in.Variables); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("an up request under an update record: %v", err)
	}
}

func planDigest(t *testing.T, r *Record) string {
	t.Helper()
	p, err := PlanOf(r)
	if err != nil {
		t.Fatal(err)
	}
	return p.GetDigest()
}

// A never-pull service whose image another service pulls is not listed as
// left alone, but still counts against overriding never.
func TestPullsOfAnImageSharedWithANeverService(t *testing.T) {
	plan := &agentapi.DeployPlan{Images: &agentapi.PlanImages{Items: []*agentapi.PlannedImage{
		{Reference: "shared:1", Pull: "missing", Services: []string{"a"}},
		{Reference: "shared:1", Pull: "never", Services: []string{"b"}},
		{Reference: "local:1", Pull: "never", Services: []string{"c"}},
	}}}
	got, err := PullsOf(plan, true)
	if err != nil || !slices.Equal(got.Refs(), []string{"shared:1"}) || !slices.Equal(got.Kept, []string{"b", "c"}) || !slices.Equal(got.NotPulled, []string{"c"}) {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestPullsOfJobsAndPlatforms(t *testing.T) {
	plan := &agentapi.DeployPlan{Images: &agentapi.PlanImages{Items: []*agentapi.PlannedImage{
		{Reference: "app:1", Platform: "linux/arm64", Pull: "missing", Services: []string{"web"}},
		{Reference: "always:1", Pull: "always", Jobs: []string{"migrate"}},
		{Reference: "present:1", Pull: "missing", Id: "sha256:1", Jobs: []string{"seed"}},
		{Reference: "absent:1", Pull: "missing", Jobs: []string{"init"}},
	}}}
	got, err := PullsOf(plan, true)
	if err != nil || !slices.Equal(got.Refs(), []string{"absent:1", "always:1", "app:1"}) || len(got.Platform) != 0 || got.Images[0] != (Pull{"app:1", "linux/arm64"}) {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err = PullsOf(plan, false); err != nil || !slices.Equal(got.Platform, []string{"web"}) {
		t.Fatalf("without platform pulls: %+v %v", got, err)
	}
	if _, err := PullsOf(&agentapi.DeployPlan{}, true); !errors.Is(err, ErrNoImages) {
		t.Fatalf("a plan without images: %v", err)
	}
}
