package deploys

import (
	"context"
	"testing"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/testutil"
)

// A request that ends while another check of the stack runs gives up rather
// than wait for it.
func TestDriftWaitGivesUpWithTheRequest(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.deploy(t)
	plans := len(r.host.PlanReqs)
	slot := r.drifts.slot("web")
	slot.turn <- struct{}{}
	defer func() { <-slot.turn }()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if v := r.Drift(ctx, r.stack(t), "local", false); !v.Pending || time.Since(start) > 2*time.Second {
		t.Fatalf("waited %v: %+v", time.Since(start), v)
	}
	if len(r.host.PlanReqs) != plans {
		t.Fatal("planned while another check ran")
	}
}

// The lists ask every few seconds, and read the source once per change.
func TestUndeployedReadsAChangeOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.deploy(t)
	if r.Undeployed(r.stack(t)) {
		t.Fatal("just deployed")
	}
	testutil.OK(t, r.stacks.WriteFile("web", "compose.pkl", r.recipe(t)+"// changed\n"))
	if !r.Undeployed(r.stack(t)) {
		t.Fatal("changed")
	}
	read := r.sources.by["web"].at
	if !r.Undeployed(r.stack(t)) || !r.sources.by["web"].at.Equal(read) {
		t.Fatal("read again")
	}
}

// A plan that finds nothing to change makes the source as good as deployed,
// until it changes again. No other plan does.
func TestAPlanThatChangesNothingCountsAsDeployed(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.deploy(t)
	was := r.recipe(t)
	write := func(line string) {
		t.Helper()
		testutil.OK(t, r.stacks.WriteFile("web", "compose.pkl", was+line))
	}
	undeployed := func(what string, want bool) {
		t.Helper()
		if got := r.Undeployed(r.stack(t)); got != want {
			t.Fatalf("%s: %v", what, got)
		}
	}
	plan := func(action hostdeploy.Action) {
		t.Helper()
		if _, err := r.Plan(t.Context(), "web", "admin", action); err != nil {
			t.Fatal(err)
		}
	}
	write("// one\n")
	for _, verb := range []string{"recreate", "create", "keep"} {
		r.host.Verb = verb
		plan(hostdeploy.ActionUp)
		undeployed("a plan to "+verb, true)
	}
	r.host.Verb = "none"
	plan(hostdeploy.ActionStop)
	undeployed("a plan to stop", true)

	plan(hostdeploy.ActionUp)
	undeployed("a plan that changes nothing", false)
	write("// two\n")
	undeployed("changed again", true)
	write("// one\n")
	undeployed("as it was planned", false)

	// What was found of one deploy says nothing of the next.
	write("// one\n")
	r.host.Verb = "recreate"
	r.deploy(t)
	write("// four\n")
	r.deploy(t)
	write("// one\n")
	undeployed("after another deploy", true)
}
