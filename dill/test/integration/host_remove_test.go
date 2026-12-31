//go:build integration

package integration

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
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
	// The stack's network stays, and is listed as kept.
	if network := resultOf(res, host.Network, f.stack); network == nil || network.State != host.ResourceKept {
		t.Fatal("network", network, res.Resources)
	}
	if p = f.plan(down); len(p.Changes) != 1 || p.Changes[0].Resource.Kind != host.Network || p.Changes[0].Verb != host.VerbKeep {
		t.Fatal("changes after down", p.Changes)
	}
}

// Down without a recipe also removes the container a job left.
func TestHostApplyDownJobs(t *testing.T) {
	f := newApplyFixture(t)
	jobs := `jobs { ["seed"] { image = "` + applyImage + `"; command { "true" } } }`
	f.recipeWith(jobs, map[string]string{"web": sleeper(`hooks { afterUp { ["seed"] {} } }`)})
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
	f.recipe(map[string]string{"vpn": sleeper(""), "web": sleeper(`network { service = "vpn" }`)})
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

// The recipe no longer names web, or vpn, while web runs on vpn's network. The
// host removes web first either way, and its plan lists a down in that order.
func TestHostApplyNetworkOwnerLeftTheRecipe(t *testing.T) {
	f := newApplyFixture(t)
	engine := &ownerStack{t: t, engine: integrationEnv(t).engine, stack: f.stack}
	vpn := sleeper(`dependsOn { ["db"] {} }`)
	all := map[string]string{"db": sleeper(""), "vpn": vpn, "web": sleeper(`network { service = "vpn" }`)}
	apply := func(request host.Request) {
		t.Helper()
		if res, err := f.apply(request, f.plan(request)); err != nil || res.Outcome != host.OutcomeSucceeded {
			t.Fatal(request.Action, err, failureDetail(err), res)
		}
	}

	f.recipe(all)
	f.up(t)
	f.recipe(map[string]string{"db": all["db"], "vpn": vpn})
	down := f.removal(host.Down, true)
	var listed []string
	for _, c := range f.plan(down).Changes {
		if c.Resource.Kind == host.Container {
			listed = append(listed, c.Resource.Service)
		}
	}
	if !slices.Equal(listed, []string{"web", "vpn", "db"}) {
		t.Fatalf("the plan lists %v", listed)
	}
	since := time.Now()
	apply(down)
	engine.before(since, "web", "vpn")
	engine.before(since, "vpn", "db")

	f.recipe(all)
	f.up(t)
	f.recipe(map[string]string{"web": sleeper("")})
	up := f.request()
	up.Prune, up.Recipe.Variables = true, map[string]string{"VALUE": "x"}
	since = time.Now()
	apply(up)
	engine.before(since, "web", "vpn")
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

// A stop the engine does not answer may have happened: unknown, and what it
// depends on is not touched.
func TestHostApplyStopNoAnswer(t *testing.T) {
	unknown, untouched := stopUnanswered(t, map[string]string{"web": sleeper(`dependsOn { ["db"] {} }`), "db": sleeper("")})
	if unknown != 1 || untouched != 1 {
		t.Fatal(unknown, "unknown and", untouched, "untouched")
	}
}

// Containers that do not depend on each other are stopped four at a time, so no
// more than four can be unknown, and nothing is done to the others.
func TestHostApplyStopsNoAnswer(t *testing.T) {
	services := map[string]string{}
	for i := range 6 {
		services[fmt.Sprintf("s%d", i)] = sleeper("")
	}
	unknown, untouched := stopUnanswered(t, services)
	if unknown < 1 || unknown > 4 || unknown+untouched != len(services) {
		t.Fatal(unknown, "unknown and", untouched, "untouched of", len(services))
	}
}

// stopUnanswered takes a stack down on an engine that answers no stop, and
// counts the containers that are unknown and those nothing was done to.
func stopUnanswered(t *testing.T, services map[string]string) (unknown, untouched int) {
	t.Helper()
	f, proxy := proxied(t)
	f.recipe(services)
	f.up(t)
	down := f.removal(host.Down, true)
	p := f.plan(down)
	cut := proxy.add(call(http.MethodPost, pathStop), true, 0)
	cut.armed.Store(true)
	res, err := f.apply(down, p)
	if res.Outcome != host.OutcomeUnknown || reasonOf(t, err) != host.ReasonEngineUnavailable {
		t.Fatal(err, res)
	}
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
	return unknown, untouched
}

// Rm removes what is stopped and leaves what runs, with what it depends on.
func TestHostApplyRemove(t *testing.T) {
	f := newApplyFixture(t)
	f.recipe(map[string]string{"web": sleeper(""), "db": sleeper("")})
	up := f.up(t)
	web, db := serviceResult(up, "web").ContainerID, serviceResult(up, "db").ContainerID

	// Nothing is stopped yet: both run, so both stay.
	rm := f.removal(host.Remove, true)
	p := f.plan(rm)
	for _, change := range p.Changes {
		if change.Verb != host.VerbKeep {
			t.Fatal("a running container is planned for", change.Verb)
		}
	}
	res, err := f.apply(rm, p)
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("rm of running:", err, failureDetail(err), res)
	}
	for _, item := range res.Resources {
		if item.State != host.ResourceKept {
			t.Fatal("item", item)
		}
	}

	// Without a recipe the stack is found by its labels, and rm acts the same.
	bare := f.removal(host.Remove, false)
	if res, err := f.apply(bare, f.plan(bare)); err != nil || res.Outcome != host.OutcomeSucceeded || len(res.Resources) != 2 {
		t.Fatal("rm without a recipe:", err, failureDetail(err), res)
	} else {
		for _, item := range res.Resources {
			if item.State != host.ResourceKept {
				t.Fatal("a running container without a recipe", item)
			}
		}
	}

	// Stop one: it is removed, the other stays.
	stop := f.removal(host.Stop, true)
	stop.Services = []string{"web"}
	if res, err := f.apply(stop, f.plan(stop)); err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("stop:", err, res)
	}
	res, err = f.apply(rm, f.plan(rm))
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("rm:", err, failureDetail(err), res)
	}
	if exec.Command(engineBinaryName(f.env), "inspect", web).Run() == nil {
		t.Fatal("the stopped container is still there")
	}
	if state := containerState(t, f.env, db); state != "running" {
		t.Fatal("db is", state)
	}
	if got := serviceResult(res, "web"); got == nil || got.State != host.ResourceDone || got.ContainerID != "" {
		t.Fatal("web", got)
	}
	if got := serviceResult(res, "db"); got == nil || got.State != host.ResourceKept {
		t.Fatal("db", got)
	}
}

// Teardown removes the containers and the images of the recipe, and keeps the
// network and the volumes.
func TestHostApplyTeardown(t *testing.T) {
	f := newApplyFixture(t)
	image := "dill-it-teardown:" + f.stack[len(f.stack)-8:]
	// An image of its own, so that no other container or tag holds it.
	maker := "dill-it-maker-" + f.stack[len(f.stack)-8:]
	runEngine(t, f.env, "create", "--name", maker, applyImage, "true")
	runEngine(t, f.env, "commit", maker, image)
	runEngine(t, f.env, "rm", maker)
	t.Cleanup(func() { _ = exec.Command(engineBinaryName(f.env), "rmi", image).Run() })
	f.recipe(map[string]string{"web": `image = "` + image + `"; pullPolicy = "never"; command { "sh"; "-c"; "trap 'exit 0' TERM; while true; do sleep 1; done" }; environment { ["K"] = read("env:VALUE") }`})
	up := f.up(t)
	web := serviceResult(up, "web").ContainerID

	tear := f.removal(host.Teardown, true)
	p := f.plan(tear)
	kinds := map[host.ResourceKind]int{}
	for _, change := range p.Changes {
		kinds[change.Resource.Kind]++
	}
	if kinds[host.Container] != 1 || kinds[host.Image] != 1 || kinds[host.Network] != 1 {
		t.Fatal("plan", p.Changes)
	}
	res, err := f.apply(tear, p)
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("teardown:", err, failureDetail(err), res)
	}
	if exec.Command(engineBinaryName(f.env), "inspect", web).Run() == nil {
		t.Fatal("the container is still there")
	}
	if exec.Command(engineBinaryName(f.env), "image", "inspect", image).Run() == nil {
		t.Fatal("the image is still there")
	}
	if got := resultOf(res, host.Image, image); got == nil || got.State != host.ResourceDone || got.ImageID == "" {
		t.Fatal("image", got)
	}
	if got := resultOf(res, host.Network, f.stack); got == nil || got.State != host.ResourceDone {
		t.Fatal("network", got)
	}
}

// Rm without a recipe removes the stopped containers of the stack.
func TestHostApplyRemoveWithoutRecipe(t *testing.T) {
	f := newApplyFixture(t)
	f.recipe(map[string]string{"web": sleeper("")})
	web := serviceResult(f.up(t), "web").ContainerID
	stop := f.removal(host.Stop, false)
	if res, err := f.apply(stop, f.plan(stop)); err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("stop:", err, res)
	}
	rm := f.removal(host.Remove, false)
	res, err := f.apply(rm, f.plan(rm))
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("rm:", err, failureDetail(err), res)
	}
	if exec.Command(engineBinaryName(f.env), "inspect", web).Run() == nil {
		t.Fatal("the container is still there")
	}
}

// madeImage makes an image of its own, and removes it at the end if it is still there.
func (f *applyFixture) madeImage(t *testing.T, tag string) string {
	t.Helper()
	image := "dill-it-teardown:" + tag + f.stack[len(f.stack)-8:]
	maker := "dill-it-maker-" + tag + f.stack[len(f.stack)-8:]
	runEngine(t, f.env, "create", "--name", maker, applyImage, "true")
	runEngine(t, f.env, "commit", maker, image)
	runEngine(t, f.env, "rm", maker)
	t.Cleanup(func() { _ = exec.Command(engineBinaryName(f.env), "rmi", "-f", image).Run() })
	return image
}

func (f *applyFixture) recipeOf(image string) {
	f.recipe(map[string]string{"web": `image = "` + image + `"; pullPolicy = "never"; command { "sh"; "-c"; "trap 'exit 0' TERM; while true; do sleep 1; done" }; environment { ["K"] = read("env:VALUE") }`})
}

// A tag that moved since the review is a changed review, forced or not: nothing
// is removed, and the image the tag now names is not untagged.
func TestHostApplyTeardownMovedTag(t *testing.T) {
	t.Run("plain", func(t *testing.T) { movedTag(t, false) })
	t.Run("forced", func(t *testing.T) { movedTag(t, true) })
}

func movedTag(t *testing.T, force bool) {
	f := newApplyFixture(t)
	image := f.madeImage(t, "moved")
	other := f.madeImage(t, "other")
	f.recipeOf(image)
	web := serviceResult(f.up(t), "web").ContainerID
	tear := f.removal(host.Teardown, true)
	tear.ForceImageRemoval = force
	p := f.plan(tear)
	runEngine(t, f.env, "tag", other, image)
	res, err := f.apply(tear, p)
	if reasonOf(t, err) != host.ReasonReviewChanged || res.Outcome != host.OutcomeDeclined {
		t.Fatal(err, res)
	}
	if state := containerState(t, f.env, web); state != "running" {
		t.Fatal("the container was touched:", state)
	}
	if exec.Command(engineBinaryName(f.env), "image", "inspect", image).Run() != nil {
		t.Fatal("the tag no longer names an image")
	}
}

// An image that another container uses is kept by the engine, and the request
// says which and why without failing. Forcing does not change that: a teardown
// never removes a container it does not own, whether it is a stranger's or
// another stack's, and the image stays for it.
func TestHostApplyTeardownImageInUse(t *testing.T) {
	f := newApplyFixture(t)
	image := f.madeImage(t, "used")
	f.recipeOf(image)
	f.up(t)
	suffix := f.stack[len(f.stack)-8:]
	holders := map[string][]string{
		"dill-it-holder-" + suffix: nil,
		// A stopped container of another Dill stack, which is what a forced
		// removal used to take along.
		"dill-it-other-" + suffix: {"--label", "dill.managed=true", "--label", "dill.stack=dill-it-other-" + suffix},
	}
	for name, labels := range holders {
		runEngine(t, f.env, append(append([]string{"create", "--name", name}, labels...), image, "true")...)
		name := name
		t.Cleanup(func() { _ = exec.Command(engineBinaryName(f.env), "rm", "-f", name).Run() })
	}

	for _, force := range []bool{false, true} {
		tear := f.removal(host.Teardown, true)
		tear.ForceImageRemoval = force
		// Another container still uses the image, so the engine keeps it: the
		// teardown has done all it can, and that is not a failure.
		res, err := f.apply(tear, f.plan(tear))
		if err != nil || res.Outcome != host.OutcomeSucceeded {
			t.Fatal("force", force, err, failureDetail(err), res)
		}
		if got := resultOf(res, host.Image, image); got == nil || got.State != host.ResourceKept || got.Detail == "" {
			t.Fatal("force", force, "image", got)
		}
		if exec.Command(engineBinaryName(f.env), "image", "inspect", image).Run() != nil {
			t.Fatal("the image was removed, force", force)
		}
		for name := range holders {
			if exec.Command(engineBinaryName(f.env), "container", "inspect", name).Run() != nil {
				t.Fatal("a container that is not the stack's was removed:", name, "force", force)
			}
		}
	}
}

// Another tag that names the image keeps it from a plain teardown. Forcing
// removes the recipe's own tag and leaves the other: the image, and the name
// someone else holds, stay.
func TestHostApplyTeardownForceKeepsOtherTags(t *testing.T) {
	f := newApplyFixture(t)
	image := f.madeImage(t, "tagged")
	alias := image + "-alias"
	runEngine(t, f.env, "tag", image, alias)
	t.Cleanup(func() { _ = exec.Command(engineBinaryName(f.env), "rmi", "-f", alias).Run() })
	f.recipeOf(image)
	f.up(t)

	tear := f.removal(host.Teardown, true)
	res, err := f.apply(tear, f.plan(tear))
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("without force:", err, failureDetail(err), res)
	}
	if got := resultOf(res, host.Image, image); got == nil || got.State != host.ResourceKept {
		t.Fatal("without force, image", got)
	}
	if exec.Command(engineBinaryName(f.env), "image", "inspect", image).Run() != nil {
		t.Fatal("the image was removed without force")
	}

	tear.ForceImageRemoval = true
	res, err = f.apply(tear, f.plan(tear))
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("with force:", err, failureDetail(err), res)
	}
	if got := resultOf(res, host.Image, image); got == nil || got.State != host.ResourceDone {
		t.Fatal("with force, image", got)
	}
	if exec.Command(engineBinaryName(f.env), "image", "inspect", image).Run() == nil {
		t.Fatal("the recipe's tag is still there")
	}
	if err := exec.Command(engineBinaryName(f.env), "image", "inspect", alias).Run(); err != nil {
		t.Fatal("the other tag went with it:", err)
	}
}

// A tag that has gone since the review is a changed review too. The image stays,
// under the name it has left.
func TestHostApplyTeardownGoneTag(t *testing.T) {
	f := newApplyFixture(t)
	image := f.madeImage(t, "gone")
	alias := image + "-alias"
	f.recipeOf(image)
	web := serviceResult(f.up(t), "web").ContainerID
	tear := f.removal(host.Teardown, true)
	p := f.plan(tear)
	runEngine(t, f.env, "tag", image, alias)
	t.Cleanup(func() { _ = exec.Command(engineBinaryName(f.env), "rmi", "-f", alias).Run() })
	runEngine(t, f.env, "rmi", image)
	res, err := f.apply(tear, p)
	if reasonOf(t, err) != host.ReasonReviewChanged || res.Outcome != host.OutcomeDeclined {
		t.Fatal(err, res)
	}
	if state := containerState(t, f.env, web); state != "running" {
		t.Fatal("the container was touched:", state)
	}
	if exec.Command(engineBinaryName(f.env), "image", "inspect", alias).Run() != nil {
		t.Fatal("the image was removed")
	}
}

// started says when the container was last started.
func startedAt(t *testing.T, env, id string) string {
	t.Helper()
	return runEngine(t, env, "inspect", "--format", "{{.State.StartedAt}}", id)
}

// A start brings back what was stopped, a restart starts what runs again, and
// each leaves the ID alone.
func TestHostApplyStartRestart(t *testing.T) {
	f := newApplyFixture(t)
	f.recipe(map[string]string{
		"db":  sleeper(""),
		"web": sleeper(`dependsOn { ["db"] { condition = "started" } }`),
	})
	up := f.up(t)
	web, db := serviceResult(up, "web").ContainerID, serviceResult(up, "db").ContainerID
	stop := f.removal(host.Stop, true)
	if res, err := f.apply(stop, f.plan(stop)); err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("stop:", err, res)
	}

	start := f.removal(host.Start, true)
	p := f.plan(start)
	if len(p.Changes) != 2 || p.Changes[0].Resource.Service != "db" || p.Changes[0].Verb != host.VerbStart {
		t.Fatal("plan", p.Changes)
	}
	res, err := f.apply(start, p)
	if err != nil || res.Outcome != host.OutcomeSucceeded || res.Action != host.Start {
		t.Fatal("start:", err, failureDetail(err), res)
	}
	for _, id := range []string{web, db} {
		if state := containerState(t, f.env, id); state != "running" {
			t.Fatal("not running", id, state)
		}
	}
	// Starting what runs changes nothing.
	for _, change := range f.plan(start).Changes {
		if change.Verb != host.VerbNone {
			t.Fatal("a running container is planned for", change.Verb)
		}
	}

	// Restart of one service, and the dependency it needs is started too.
	before := startedAt(t, f.env, web)
	restart := f.removal(host.Restart, true)
	restart.Services, restart.NoDeps = []string{"web"}, true
	res, err = f.apply(restart, f.plan(restart))
	if err != nil || res.Outcome != host.OutcomeSucceeded || len(res.Resources) != 1 {
		t.Fatal("restart:", err, failureDetail(err), res)
	}
	if got := serviceResult(res, "web"); got == nil || got.State != host.ResourceDone || got.ContainerID != web {
		t.Fatal("web", got)
	}
	if startedAt(t, f.env, web) == before {
		t.Fatal("web was not restarted")
	}
}

// What start and restart refuse, as the dill command does.
func TestHostApplyStartRefusals(t *testing.T) {
	f := newApplyFixture(t)
	f.recipe(map[string]string{"web": sleeper("")})
	// No container yet.
	start := f.removal(host.Start, true)
	if _, err := f.h.Plan(f.ctx, start); reasonOf(t, err) != host.ReasonInvalidRequest {
		t.Fatal("start before up:", err)
	}
	f.up(t)
	for name, change := range map[string]func(*host.Request){
		"recipe":   func(r *host.Request) { r.Recipe = nil },
		"no deps":  func(r *host.Request) { r.NoDeps = true },
		"timeout":  func(r *host.Request) { r.Timeout = -time.Second },
		"prune":    func(r *host.Request) { r.Prune = true },
		"job name": func(r *host.Request) { r.JobName = "x" },
	} {
		r := f.removal(host.Restart, true)
		change(&r)
		if _, err := f.h.Plan(f.ctx, r); reasonOf(t, err) != host.ReasonInvalidRequest {
			t.Fatal(name, err)
		}
	}
}

// Whatever gives a network owner a new network restarts what runs in the old
// one, after it, and Docker's and Podman's own restart does not.
func TestHostApplyStartNetworkOwner(t *testing.T) {
	f := newApplyFixture(t)
	f.recipe(map[string]string{"vpn": sleeper(""), "web": sleeper(`network { service = "vpn" }`)})
	f.up(t)
	// Both go together at the end: the engine removes an owner only after its consumers.
	t.Cleanup(func() {
		down := f.removal(host.Down, false)
		if p, err := f.h.Plan(f.ctx, down); err == nil {
			f.apply(down, p)
		}
	})
	vpn, web := f.stack+"_vpn", f.stack+"_web"
	shares := func(after string) {
		t.Helper()
		links := runEngine(t, f.env, "exec", web, "ls", "/sys/class/net")
		if a, b := runEngine(t, f.env, "exec", vpn, "readlink", "/proc/self/ns/net"), runEngine(t, f.env, "exec", web, "readlink", "/proc/self/ns/net"); a != b {
			t.Fatalf("%s: web is in %s with %q, its owner in %s", after, b, links, a)
		}
	}
	act := func(action host.Action, want map[string]host.Verb, services ...string) {
		t.Helper()
		r := f.removal(action, true)
		r.Services = services
		p := f.plan(r)
		got := map[string]host.Verb{}
		for _, c := range p.Changes {
			got[c.Resource.Service] = c.Verb
		}
		if !maps.Equal(got, want) {
			t.Fatalf("%s %v: plan %v, want %v", action, services, got, want)
		}
		if res, err := f.apply(r, p); err != nil || res.Outcome != host.OutcomeSucceeded {
			t.Fatal(action, services, err, failureDetail(err), res)
		}
	}

	runEngine(t, f.env, "restart", "-t", "1", vpn)
	if links := runEngine(t, f.env, "exec", web, "ls", "/sys/class/net"); links != "lo" {
		t.Fatalf("web still has %q after the engine restarted its owner alone", links)
	}
	// What the keeper sends for it, which leaves the owner as it is.
	r := f.removal(host.Restart, true)
	r.Services, r.NoDeps = []string{"web"}, true
	if res, err := f.apply(r, f.plan(r)); err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("restart web alone:", err, failureDetail(err), res)
	}
	shares("restart of web")

	act(host.Restart, map[string]host.Verb{"vpn": host.VerbRestart, "web": host.VerbRestart}, "vpn")
	shares("restart of vpn")
	act(host.Restart, map[string]host.Verb{"vpn": host.VerbRestart, "web": host.VerbRestart})
	shares("restart of the stack")

	runEngine(t, f.env, "stop", "-t", "1", vpn)
	r = f.removal(host.Start, true)
	r.Services, r.NoDeps = []string{"web"}, true
	if _, err := f.h.Plan(f.ctx, r); reasonOf(t, err) != host.ReasonInvalidRequest {
		t.Fatal("web without its owner:", err)
	}
	act(host.Start, map[string]host.Verb{"vpn": host.VerbStart, "web": host.VerbRestart}, "vpn")
	shares("start of a stopped owner")

	// One that does not run is left so.
	runEngine(t, f.env, "stop", "-t", "1", web)
	act(host.Restart, map[string]host.Verb{"vpn": host.VerbRestart}, "vpn")
	if got := runEngine(t, f.env, "inspect", "--format", "{{.State.Status}}", web); got != "exited" {
		t.Fatal("web is", got)
	}
	act(host.Start, map[string]host.Verb{"vpn": host.VerbNone, "web": host.VerbStart}, "web")
	shares("start of web")
}

// jobRequest is a request for the job action.
func (f *applyFixture) jobRequest(name string) host.Request {
	r := f.removal(host.Job, true)
	r.JobName = name
	return r
}

// A job runs, and so do the jobs it says run before it; one that is manual and
// has not succeeded is refused before anything runs.
func TestHostApplyJob(t *testing.T) {
	f := newApplyFixture(t)
	jobs := `jobs {
  ["first"] { image = "` + applyImage + `"; command { "true" }; trigger = "manual" }
  ["second"] { image = "` + applyImage + `"; command { "true" }; trigger = "manual"; afterJobs { "first" } }
  ["bad"] { image = "` + applyImage + `"; command { "false" }; trigger = "manual" }
}`
	f.recipeWith(jobs, map[string]string{"web": sleeper("")})
	f.up(t)

	unknown := f.jobRequest("nope")
	if _, err := f.h.Plan(f.ctx, unknown); reasonOf(t, err) != host.ReasonInvalidRequest {
		t.Fatal("unknown job:", err)
	}
	// A manual job it runs after has to have succeeded first, as for dill job.
	second := f.jobRequest("second")
	_, err := f.h.Plan(f.ctx, second)
	if required, _ := errors.AsType[*host.Error](err); reasonOf(t, err) != host.ReasonJobRequired || required.Job != "first" {
		t.Fatal("manual prerequisite:", err)
	}
	first := f.jobRequest("first")
	if res, err := f.apply(first, f.plan(first)); err != nil || res.Outcome != host.OutcomeSucceeded || len(res.Resources) != 1 {
		t.Fatal("first:", err, failureDetail(err), res)
	}
	p := f.plan(second)
	if len(p.Changes) != 2 || p.Changes[0].Resource.Name != "first" || p.Changes[0].Verb != host.VerbKeep || p.Changes[1].Verb != host.VerbRun {
		t.Fatal("plan", p.Changes)
	}
	res, err := f.apply(second, p)
	if err != nil || res.Outcome != host.OutcomeSucceeded || res.Action != host.Job || len(res.Resources) != 2 {
		t.Fatal("job:", err, failureDetail(err), res)
	}
	if res.Resources[0].State != host.ResourceKept || res.Resources[1].State != host.ResourceDone {
		t.Fatal("items", res.Resources)
	}
	// A job that fails: failed, with the reason.
	bad := f.jobRequest("bad")
	res, err = f.apply(bad, f.plan(bad))
	if res.Outcome != host.OutcomeFailed || reasonOf(t, err) != host.ReasonJobFailed {
		t.Fatal("bad:", err, res)
	}
}

// The beforeDown jobs run before anything is stopped, the afterDown jobs after
// it is removed; a beforeDown that fails leaves the stack as it is.
func TestHostApplyDownHooks(t *testing.T) {
	f := newApplyFixture(t)
	job := func(command string) string {
		return `image = "` + applyImage + `"; command { "sh"; "-c"; "` + command + `" }`
	}
	jobs := `jobs { ["bye"] { ` + job("true") + ` }; ["after"] { ` + job("true") + ` } }`
	f.recipeWith(jobs, map[string]string{"web": sleeper(`hooks { beforeDown { "bye" } afterDown { "after" } }`)})
	f.up(t)
	down := f.removal(host.Down, true)
	p := f.plan(down)
	if len(p.Hooks) != 2 || p.Hooks[0].Phase != "beforeDown" || p.Hooks[1].Phase != "afterDown" {
		t.Fatal("hooks", p.Hooks)
	}
	res, err := f.apply(down, p)
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("down:", err, failureDetail(err), res)
	}
	for _, name := range []string{"bye", "after"} {
		var found bool
		for _, item := range res.Resources {
			if item.Resource.Kind == host.JobRun && item.Resource.Name == name && item.State == host.ResourceDone {
				found = true
			}
		}
		if !found {
			t.Fatal("job not run:", name, res.Resources)
		}
	}
	if names := stackContainerNames(t, f.env, f.stack); names != "" {
		t.Fatal("left:", names)
	}
	if jobs := runEngine(t, f.env, "ps", "-a", "--filter", "label=dill.job-stack="+f.stack, "--format", "{{.Names}}"); strings.TrimSpace(jobs) != "" {
		t.Fatal("job containers left:", jobs)
	}
}

func TestHostApplyDownHookFails(t *testing.T) {
	f := newApplyFixture(t)
	jobs := `jobs { ["bye"] { image = "` + applyImage + `"; command { "false" } } }`
	f.recipeWith(jobs, map[string]string{"web": sleeper(`hooks { beforeDown { "bye" } }`)})
	web := serviceResult(f.up(t), "web").ContainerID
	down := f.removal(host.Down, true)
	res, err := f.apply(down, f.plan(down))
	if res.Outcome != host.OutcomeFailed || reasonOf(t, err) != host.ReasonJobFailed {
		t.Fatal("down:", err, res)
	}
	if state := containerState(t, f.env, web); state != "running" {
		t.Fatal("the failed hook did not keep web:", state)
	}
	// Its hooks would run again on any down, and the job still fails: remove the
	// container by hand, so that the test's cleanup finds no hooks.
	t.Cleanup(func() { runEngine(t, f.env, "rm", "-f", web) })
}

// An Up removes what a job that left the recipe ran, when it succeeded. A failed
// one stays for its log, and a job the recipe has keeps its container.
func TestHostApplyForgetsJobsThatLeftTheRecipe(t *testing.T) {
	f := newApplyFixture(t)
	job := func(name, command string) string {
		return `["` + name + `"] { image = "` + applyImage + `"; command { "` + command + `" }; trigger = "manual" }`
	}
	services := map[string]string{"web": sleeper("")}
	f.recipeWith("jobs {\n"+job("stays", "true")+"\n"+job("gone", "true")+"\n"+job("bad", "false")+"\n}", services)
	f.up(t)
	for _, name := range []string{"stays", "gone", "bad"} {
		request := f.jobRequest(name)
		res, err := f.apply(request, f.plan(request))
		if res.Outcome == "" || (res.Outcome == host.OutcomeSucceeded) != (name != "bad") {
			t.Fatal(name, err, res)
		}
	}
	left := func() []string {
		var jobs []string
		for name := range strings.FieldsSeq(runEngine(t, f.env, "ps", "-a", "--filter", "label=dill.job-stack="+f.stack, "--format", "{{.Names}}")) {
			jobs = append(jobs, runEngine(t, f.env, "inspect", "--format", `{{index .Config.Labels "dill.job-name"}}`, name))
		}
		slices.Sort(jobs)
		return jobs
	}
	if got := left(); !slices.Equal(got, []string{"bad", "gone", "stays"}) {
		t.Fatal("jobs:", got)
	}
	f.recipeWith("jobs {\n"+job("stays", "true")+"\n}", services)
	f.up(t)
	if got := left(); !slices.Equal(got, []string{"bad", "stays"}) {
		t.Fatal("left:", got)
	}
}
