//go:build integration

package integration

import (
	"net/http"
	"os/exec"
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
	if len(p.Changes) != 2 || p.Changes[0].Verb != host.VerbRemove {
		t.Fatal("plan", p)
	}
	res, err = f.apply(down, p)
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("down:", err, failureDetail(err), res)
	}
	for _, item := range res.Resources {
		if item.State != host.ResourceDone || item.ContainerID != "" {
			t.Fatal("item", item)
		}
	}
	for _, id := range []string{web, db} {
		if exec.Command(engineBinaryName(f.env), "inspect", id).Run() == nil {
			t.Fatal("not removed", id)
		}
	}
	// Nothing is left to do.
	if p = f.plan(down); len(p.Changes) != 0 {
		t.Fatal("changes after down", p.Changes)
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
		if e.Kind == host.EventResourceFinished {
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
