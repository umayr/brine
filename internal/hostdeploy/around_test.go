package hostdeploy

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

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

// A job that runs in a service's container has no image of its own: a deploy
// with one can be gone back to, and clean-up keeps what it ran.
func TestAJobRunInAServiceNeedsNoImage(t *testing.T) {
	t.Parallel()
	s, agent, _ := diskRig(t)
	agent.images = append(agent.images, "8")
	rec := &Record{RequestID: strings.Repeat("8", 32), Stack: "hooked", StackID: "hooked", Host: "h", EngineID: "e1",
		CreatedAt: time.Now(), State: StateRecorded, Outcome: OutcomeSucceeded,
		Plan: encode(&agentapi.DeployPlan{
			Images: &agentapi.PlanImages{Items: []*agentapi.PlannedImage{{Id: diskImage("8"), Services: []string{"web"}}}},
			Hooks:  []*agentapi.PlannedHook{{Phase: "beforeStop", Job: "save", Exec: true}, {Phase: "afterStart", Job: "open", Exec: true}},
		}),
		Result: encode(&agentapi.DeployResult{Resources: []*agentapi.ResourceResult{
			{Resource: &agentapi.DeployResource{Kind: "container", Service: "web"}, State: "done", ImageId: diskImage("8")},
		}})}
	testutil.OK(t, s.Store.Save(rec))
	if _, _, err := recordedImages(rec); err != nil {
		t.Error("go back: ", err)
	}
	if got := ids(look(t, s).Kept()); !slices.Contains(got, "8") {
		t.Error("clean-up does not keep it: ", got)
	}
}

// A person goes ahead over a failed beforeStop job by sending the same request
// again, and names every service whose job it passes over.
func TestAFailedBeforeStopIsPassedOverByTheSameRequest(t *testing.T) {
	t.Parallel()
	f := newFake()
	s, in := setup(t, f)
	owner := signedIn(t, auth.RoleOwner)
	f.plan.GetPlan().Hooks = []*agentapi.PlannedHook{
		{Phase: "beforeStop", Job: "save", Services: []string{"game"}},
		{Phase: "beforeStop", Job: "drain", Services: []string{"web"}},
	}
	fails := func(outcome Outcome, state string, jobs ...string) {
		result := &agentapi.DeployResult{Outcome: string(outcome), Reason: string(host.ReasonJobFailed)}
		for _, job := range jobs {
			result.Steps = append(result.Steps, &agentapi.DeployStep{Kind: "exec", State: state, Resource: &agentapi.DeployResource{Kind: "job", Name: job}})
		}
		f.apply = &applyStream{msgs: []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Result{Result: result}}}}
	}
	send := func(action Action, anyway ...string) (*Record, error) {
		t.Helper()
		in := in
		in.Action = action
		rec := planAs(t, s, owner, in)
		ask := applyIn(rec, in)
		ask.StopAnyway = anyway
		run, err := s.Apply(owner, ask)
		if err != nil {
			return nil, err
		}
		wait(t, run)
		return s.Store.Load(rec.StackID, rec.RequestID)
	}
	refused := func(why string, action Action, anyway ...string) {
		t.Helper()
		sent := f.applies
		_, err := send(action, anyway...)
		var held *HeldError
		if !errors.As(err, &held) || !held.NotNow || f.applies != sent {
			t.Fatalf("%s: %v, sent %d", why, err, f.applies-sent)
		}
	}

	fails(OutcomeFailed, "failed", "save")
	_, err := send(ActionUp)
	testutil.OK(t, err)
	refused("another request", ActionStop, "game")
	refused("a job that did not fail", ActionUp, "web")

	// The next job fails too: going on names both.
	fails(OutcomeFailed, "failed", "save", "drain")
	second, err := send(ActionUp, "game")
	testutil.OK(t, err)
	if got := NotNowNames(second.FailedBeforeStop()); !slices.Equal(got, []string{"web", "game"}) {
		t.Fatal(got)
	}
	f.apply = done()
	_, err = send(ActionUp, "web", "game")
	testutil.OK(t, err)
	refused("it has gone ahead since", ActionUp, "game")

	// A command that may still be running is not gone past.
	fails(OutcomeUnknown, "unknown", "save")
	unknown, err := send(ActionUp)
	testutil.OK(t, err)
	if got := unknown.FailedBeforeStop(); got != nil || unknown.MayGoAnyway() {
		t.Fatalf("its end is unknown: %v", got)
	}
}
