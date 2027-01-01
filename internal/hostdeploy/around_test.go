package hostdeploy

import (
	"slices"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/testutil"
)

// Only a beforeStop job that ended a request before anything was stopped, saved
// or replaced leaves it with nothing changed, and to be sent anyway.
func TestFailedBeforeStop(t *testing.T) {
	t.Parallel()
	step := func(kind, state, job string) *agentapi.DeployStep {
		return &agentapi.DeployStep{Kind: kind, State: state, Resource: &agentapi.DeployResource{Kind: "job", Name: job}}
	}
	plan, err := protojson.Marshal(&agentapi.DeployPlan{Hooks: []*agentapi.PlannedHook{
		{Phase: "beforeStop", Job: "save", Services: []string{"game"}},
		{Phase: "afterStart", Job: "open", Services: []string{"game"}},
	}})
	testutil.OK(t, err)
	for name, c := range map[string]struct {
		steps []*agentapi.DeployStep
		want  []string
	}{
		"it failed":                {steps: []*agentapi.DeployStep{step("checking", "done", ""), step("exec", "failed", "save")}, want: []string{"game"}},
		"one with an image failed": {steps: []*agentapi.DeployStep{step("job", "failed", "save")}, want: []string{"game"}},
		"another job failed":       {steps: []*agentapi.DeployStep{step("job", "failed", "migrate")}},
		"after start":              {steps: []*agentapi.DeployStep{step("starting", "done", ""), step("exec", "failed", "open")}},
		"passed over, then a stop": {steps: []*agentapi.DeployStep{step("exec", "failed", "save"), step("stopping", "failed", "")}},
	} {
		result, err := protojson.Marshal(&agentapi.DeployResult{Steps: c.steps})
		testutil.OK(t, err)
		r := &Record{Outcome: OutcomeFailed, Reason: host.ReasonJobFailed, Plan: plan, Result: result}
		got := NotNowNames(r.FailedBeforeStop())
		if !slices.Equal(got, c.want) || r.LeftNoChange() != (c.want != nil) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// The keeper mends what is broken, whose beforeStop job can fail for that.
func TestTheKeeperPassesOverBeforeStop(t *testing.T) {
	t.Parallel()
	f := newFake()
	s, in := setup(t, f)
	owner := signedIn(t, auth.RoleOwner)
	plan := f.plan.GetPlan()
	plan.AsksFirst = []string{"web"}
	plan.Hooks = []*agentapi.PlannedHook{{Phase: "beforeStop", Job: "save", Services: []string{"game", "web"}}}
	f.apply = done()
	rec := planAs(t, s, owner, in)
	ask := applyIn(rec, in)
	ask.Unasked = true
	run, err := s.Apply(owner, ask)
	testutil.OK(t, err)
	wait(t, run)
	if got := f.lastReq.GetStopAnyway(); !slices.Equal(got, []string{"game", "web"}) {
		t.Fatal(got)
	}
}
