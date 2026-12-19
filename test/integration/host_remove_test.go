//go:build integration

package integration

import (
	"net/http"
	"os/exec"
	"strings"
	"testing"

	"github.com/umayr/dill/host"
)

// up runs the recipe and returns its result.
func (f *applyFixture) up(t *testing.T) host.Result {
	t.Helper()
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": "x"}
	res, err := f.apply(r, f.plan(r))
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("up:", err, failureDetail(err), res)
	}
	return res
}

// removal is a request to stop or down the stack, with the recipe or without.
func (f *applyFixture) removal(action host.Action, recipe bool) host.Request {
	r := host.Request{Action: action, Stack: f.stack}
	if recipe {
		r.Recipe = &host.Recipe{Root: f.root, Entrypoint: "main.pkl", Variables: map[string]string{"VALUE": "x"}}
	}
	return r
}

func TestHostApplyStopDown(t *testing.T) {
	f := newApplyFixture(t)
	f.recipe(map[string]string{"web": sleeper(""), "db": sleeper("")})
	up := f.up(t)
	web, db := serviceResult(up, "web").ContainerID, serviceResult(up, "db").ContainerID

	// Stop with a recipe keeps the containers, stopped.
	stop := f.removal(host.Stop, true)
	p := f.plan(stop)
	if p.Action != host.Stop || len(p.Changes) != 2 || p.Changes[0].Verb != host.VerbStop {
		t.Fatal("plan", p)
	}
	res, err := f.apply(stop, p)
	if err != nil || res.Outcome != host.OutcomeSucceeded || res.Action != host.Stop {
		t.Fatal("stop:", err, failureDetail(err), res)
	}
	for _, id := range []string{web, db} {
		if state := containerState(t, f.env, id); state == "running" {
			t.Fatal("still running", id)
		}
	}
	// A second stop has nothing to do.
	again := f.plan(stop)
	for _, change := range again.Changes {
		if change.Verb != host.VerbNone {
			t.Fatal("a stopped container is planned for", change.Verb)
		}
	}

	// Down without a recipe finds the stack by its labels.
	down := f.removal(host.Down, false)
	p = f.plan(down)
	if len(p.Changes) != 3 || p.Changes[0].Verb != host.VerbRemove {
		t.Fatal("plan", p)
	}
	res, err = f.apply(down, p)
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("down:", err, failureDetail(err), res)
	}
	for _, item := range res.Resources {
		if item.Resource.Kind == host.Network {
			continue
		}
		if item.State != host.ResourceDone || item.ContainerID != "" {
			t.Fatal("item", item)
		}
	}
	for _, id := range []string{web, db} {
		if exec.Command(engineBinaryName(f.env), "inspect", id).Run() == nil {
			t.Fatal("not removed", id)
		}
	}
	// The network is asked for last. The engines keep it, and that is kept.
	network := resultOf(res, host.Network, f.stack)
	if network == nil || network.State != host.ResourceKept || !strings.Contains(network.Detail, "retained") {
		t.Fatal("network", network, res.Resources)
	}
	if res.Resources[len(res.Resources)-1].Resource.Kind != host.Network {
		t.Fatal("the network is not last", res.Resources)
	}
	// Nothing but the network is left to ask for.
	if p = f.plan(down); len(p.Changes) != 1 || p.Changes[0].Resource.Kind != host.Network {
		t.Fatal("changes after down", p.Changes)
	}
}

// Down without a recipe also removes the container a job left.
func TestHostApplyDownJobs(t *testing.T) {
	f := newApplyFixture(t)
	jobs := `jobs { ["seed"] { image = "` + applyImage + `"; command = List("true") } }`
	f.recipeWith(jobs, map[string]string{"web": sleeper(`hooks { afterUp { new { job = "seed" } } }`)})
	f.up(t)
	down := f.removal(host.Down, false)
	p := f.plan(down)
	res, err := f.apply(down, p)
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("down:", err, failureDetail(err), res)
	}
	removed := 0
	for _, item := range res.Resources {
		if strings.HasPrefix(item.Resource.Name, "dill-job-") && item.State == host.ResourceDone {
			removed++
		}
	}
	if removed != 1 {
		t.Fatal("job container", res.Resources)
	}
	if again := f.plan(down); len(again.Changes) != 1 {
		t.Fatal("left", again.Changes)
	}
}

// Stop of selected services leaves the others running.
func TestHostApplyStopServices(t *testing.T) {
	f := newApplyFixture(t)
	f.recipe(map[string]string{"web": sleeper(""), "db": sleeper("")})
	up := f.up(t)
	stop := f.removal(host.Stop, true)
	stop.Services = []string{"web"}
	res, err := f.apply(stop, f.plan(stop))
	if err != nil || res.Outcome != host.OutcomeSucceeded || len(res.Resources) != 1 {
		t.Fatal("stop:", err, failureDetail(err), res)
	}
	if state := containerState(t, f.env, serviceResult(up, "web").ContainerID); state == "running" {
		t.Fatal("web is running")
	}
	if state := containerState(t, f.env, serviceResult(up, "db").ContainerID); state != "running" {
		t.Fatal("db is", state)
	}
}

// A consumer of a network owner is removed before the owner, found by what the
// engine says and not by a recipe.
func TestHostApplyDownNetworkOwner(t *testing.T) {
	f := newApplyFixture(t)
	f.recipe(map[string]string{"vpn": sleeper(""), "web": sleeper(`networkOwner = "vpn"`)})
	f.up(t)
	down := f.removal(host.Down, false)
	events := &recordedEvents{}
	res, err := f.h.Apply(f.ctx, host.ApplyRequest{RequestID: f.id(), Request: down, Digest: f.plan(down).Digest}, events.add)
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("down:", err, failureDetail(err), res)
	}
	var order []string
	events.mu.Lock()
	defer events.mu.Unlock()
	for _, e := range events.events {
		if e.Kind == host.EventResourceFinished && e.Resource.Kind == host.Container {
			order = append(order, e.Resource.Service)
		}
	}
	if len(order) != 2 || order[0] != "web" {
		t.Fatal("order", order)
	}
}

// A container that took the place of a reviewed one is not touched.
func TestHostApplyDownReplaced(t *testing.T) {
	f := newApplyFixture(t)
	f.recipe(map[string]string{"web": sleeper("")})
	f.up(t)
	down := f.removal(host.Down, false)
	p := f.plan(down)
	again := f.request()
	again.Recipe.Variables, again.ForceRecreate = map[string]string{"VALUE": "x"}, true
	if res, err := f.apply(again, f.plan(again)); err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("recreate:", err, res)
	}
	res, err := f.apply(down, p)
	if reasonOf(t, err) != host.ReasonReviewChanged || res.Outcome != host.OutcomeDeclined {
		t.Fatal(err, res)
	}
}

// A stop the engine does not answer may have happened: unknown, and nothing
// else is changed.
func TestHostApplyStopNoAnswer(t *testing.T) {
	f, proxy := proxied(t)
	f.recipe(map[string]string{"web": sleeper(""), "db": sleeper("")})
	f.up(t)
	down := f.removal(host.Down, true)
	p := f.plan(down)
	cut := proxy.add(call(http.MethodPost, `/containers/[^/]+/stop`), true, 0)
	cut.armed.Store(true)
	res, err := f.apply(down, p)
	if res.Outcome != host.OutcomeUnknown || reasonOf(t, err) != host.ReasonEngineUnavailable {
		t.Fatal(err, res)
	}
	unknown, untouched := 0, 0
	for _, item := range res.Resources {
		if item.Resource.Kind != host.Container {
			continue
		}
		switch item.State {
		case host.ResourceUnknown:
			unknown++
		case host.ResourceNotAttempted:
			untouched++
		}
	}
	if unknown != 1 || untouched != 1 {
		t.Fatal("items", res.Resources)
	}
}
