package deploys

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/testutil"
)

func TestAPlanThatOnlyChangesAJobIsSomethingToDo(t *testing.T) {
	t.Parallel()
	plan := &agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{{Verb: "none"}}}
	if !NothingToDo(plan) {
		t.Fatal("nothing changes")
	}
	plan.Jobs = []*agentapi.PlannedJob{{Job: "hello", Change: "added"}}
	if NothingToDo(plan) {
		t.Fatal("a job is added")
	}
	plan.Jobs, plan.SaveSchedules = nil, []*agentapi.PlannedSaveSchedule{{Service: "db", Change: "added"}}
	if NothingToDo(plan) {
		t.Fatal("a save schedule is added")
	}
}

// A saved change is planned once, and says it is not deployed only when a deploy
// would change something or the host does not answer.
func TestASavedChangeIsPlannedOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	was := r.recipe(t)
	check := func(what string, plans int, undeployed bool) {
		t.Helper()
		before := len(r.host.PlanReqs)
		r.checkSource(t.Context(), r.stack(t))
		r.checkSource(t.Context(), r.stack(t))
		if got := len(r.host.PlanReqs) - before; got != plans {
			t.Errorf("%s: %d plans, want %d", what, got, plans)
		}
		if got := r.Undeployed(r.stack(t)); got != undeployed {
			t.Errorf("%s: undeployed is %v", what, got)
		}
	}
	write := func(line string) {
		t.Helper()
		testutil.OK(t, r.stacks.WriteFile("web", "compose.pkl", was+line))
	}
	check("never deployed", 0, false)
	r.deploy(t)
	check("just deployed", 0, false)

	r.host.Verb = "none"
	write("// a comment\n")
	check("a change that changes nothing", 1, false)

	r.host.PlanJobs = []*agentapi.PlannedJob{{Job: "hello", Change: "changed"}}
	write("// a job's command\n")
	check("a change of a job alone", 1, true)
	r.host.PlanJobs, r.host.PlanSaveSchedules = nil, []*agentapi.PlannedSaveSchedule{{Service: "db", Change: "added"}}
	write("// when the data is saved\n")
	check("a change of a save schedule alone", 1, true)
	r.host.PlanSaveSchedules = nil

	r.host.Verb = "recreate"
	write("// a new image\n")
	check("a change to deploy", 1, true)

	write("// another\n")
	r.host.PlanErr = errors.New("no answer")
	check("a host that does not answer", 1, true)
	r.host.PlanErr, r.host.Verb = nil, "none"
	check("too soon to ask again", 0, true)
	r.Service.saved.by["web"] = savedCheck{r.Service.saved.by["web"].source, time.Now().Add(-time.Second)}
	check("asked again", 1, false)

	before := r.recipe(t)
	digest, err := r.stacks.SourceDigest("web")
	testutil.OK(t, err)
	testutil.OK(t, r.stacks.MarkAgentSource("web", digest))
	testutil.OK(t, r.stacks.WriteFile("web", "compose.pkl", before+"// an agent's\n"))
	check("source an agent wrote", 0, true)
}

func TestCheckSavedEnds(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.deploy(t)
	r.host.Verb = "none"
	testutil.OK(t, r.stacks.WriteFile("web", "compose.pkl", r.recipe(t)+"// one\n"))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); r.CheckSaved(ctx, time.Millisecond) }()
	for deadline := time.Now().Add(10 * time.Second); r.Undeployed(r.stack(t)) && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if r.Undeployed(r.stack(t)) {
		t.Fatal("the change was not checked")
	}
}
