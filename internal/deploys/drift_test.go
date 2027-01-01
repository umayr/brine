package deploys

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/dill"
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

// variablesAhead marks a stack only when its recipe reads a changed variable;
// where the recipe cannot be read or reads something else, the mark stays.
func TestVariablesAhead(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T, recipe string) (*rig, *configvars.Store) {
		t.Helper()
		var vars *configvars.Store
		r := newRig(t, func(d *Deps) {
			v, err := configvars.New(t.TempDir(), d.Stacks)
			if err != nil {
				t.Fatal(err)
			}
			vars = v
			dd := dill.New()
			dd.Variables = vars
			d.Dill = dd
		})
		testutil.OK(t, r.stacks.WriteFile("web", "compose.pkl", recipe))
		return r, vars
	}
	// recorded is the last deploy's record, as a real one keeps per-variable
	// digests. The fake host leaves them out, so write them as plan.go does.
	recorded := func(t *testing.T, r *rig, vars map[string]string) *hostdeploy.Record {
		t.Helper()
		r.deploy(t)
		all, err := r.Requests.Store.List("web")
		testutil.OK(t, err)
		rec := all[0]
		rec.VariableDigests = map[string]string{}
		for name, value := range vars {
			rec.VariableDigests[name], err = r.Requests.Store.Digest(map[string]string{name: value})
			testutil.OK(t, err)
		}
		testutil.OK(t, r.Requests.Store.Save(rec))
		return rec
	}
	t.Run("reads the changed variable", func(t *testing.T) {
		r, vars := start(t, "amends \"x\"\nimport \"dill:helpers\" as dill\nservices { [\"web\"] { image = \"nginx\"; environment { [\"A\"] = dill.variable(\"ADDED\", \"1\") } } }\n")
		rec := recorded(t, r, map[string]string{"DILL_VAR_ADDED": "old"})
		testutil.OK(t, vars.SetContext(context.Background(), "web", "ADDED", "new", false, nil))
		eff, err := r.Variables("web")
		testutil.OK(t, err)
		ahead, known := r.variablesAhead(context.Background(), r.stack(t), rec, eff)
		if !ahead || !known {
			t.Fatalf("reads: ahead=%v known=%v", ahead, known)
		}
		if what := r.checkDrift(context.Background(), r.stack(t), rec, Stops{}).What; !slices.Contains(what, "variables") {
			t.Fatalf("reads: marked for %v", what)
		}
	})
	t.Run("does not read the changed variable", func(t *testing.T) {
		r, vars := start(t, "amends \"x\"\nservices { [\"web\"] { image = \"nginx\" } }\n")
		rec := recorded(t, r, nil)
		testutil.OK(t, vars.SetContext(context.Background(), "web", "ADDED", "new", false, nil))
		eff, err := r.Variables("web")
		testutil.OK(t, err)
		ahead, known := r.variablesAhead(context.Background(), r.stack(t), rec, eff)
		if ahead || !known {
			t.Fatalf("does not read: ahead=%v known=%v", ahead, known)
		}
		if what := r.checkDrift(context.Background(), r.stack(t), rec, Stops{}).What; slices.Contains(what, "variables") {
			t.Fatalf("does not read: marked for %v", what)
		}
	})
	t.Run("cannot tell when the recipe reads other things", func(t *testing.T) {
		r, vars := start(t, "amends \"x\"\nlocal f = read(\"other.txt\")\nservices { [\"web\"] { image = \"nginx\" } }\n")
		rec := recorded(t, r, map[string]string{"DILL_VAR_ADDED": "old"})
		testutil.OK(t, vars.SetContext(context.Background(), "web", "ADDED", "new", false, nil))
		eff, err := r.Variables("web")
		testutil.OK(t, err)
		ahead, known := r.variablesAhead(context.Background(), r.stack(t), rec, eff)
		if ahead || known {
			t.Fatalf("cannot tell: ahead=%v known=%v", ahead, known)
		}
		if what := r.checkDrift(context.Background(), r.stack(t), rec, Stops{}).What; !slices.Contains(what, "variables") {
			t.Fatalf("cannot tell: marked for %v", what)
		}
	})
}
