//go:build integration

package integration

import (
	"context"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

func (f *applyFixture) names() string {
	return strings.Join(strings.Fields(stackContainerNames(f.t, f.env, f.stack)), " ")
}

// A failed or cancelled Up with Rollback leaves the containers that ran before.
func TestHostApplyRollback(t *testing.T) {
	f, proxy := proxied(t)
	recipe := func(health string) {
		check := `healthcheck { test = new ExecTest { argv { "` + health + `" } }; interval = 1.s; timeout = 5.s; retries = 2 }`
		f.recipe(map[string]string{
			"db":  sleeper(""),
			"web": sleeper(check + ` dependsOn { new Dependency { service = "db" } }`),
		})
	}
	request := func(value string) host.Request {
		r := f.request()
		r.Recipe.Variables = map[string]string{"VALUE": value}
		r.Rollback = true
		return r
	}
	inspect := func() string {
		return runEngine(t, f.env, "inspect", "--format", "{{.Id}} {{.State.Running}}", f.stack+"_db", f.stack+"_web")
	}

	recipe("true")
	r := request("first")
	res, err := f.apply(r, f.plan(r))
	if err != nil {
		t.Fatal(err, failureDetail(err))
	}
	before, names := inspect(), f.names()
	ids := map[string]string{"db": serviceResult(res, "db").ContainerID, "web": serviceResult(res, "web").ContainerID}
	restored := func(what string, res host.Result) {
		t.Helper()
		if after := inspect(); after != before || f.names() != names {
			t.Fatalf("%s: containers changed\nbefore: %s\nafter: %s (%s)", what, before, after, f.names())
		}
		recorded, err := f.h.Status(f.ctx, res.RequestID)
		if err != nil {
			t.Fatal(err)
		}
		for service, id := range ids {
			for _, item := range []*host.ResourceResult{serviceResult(res, service), serviceResult(recorded, service)} {
				if item.State != host.ResourceRestored || item.ContainerID != id || item.ImageID == "" {
					t.Fatalf("%s: %s: %+v", what, service, *item)
				}
			}
		}
	}

	// db is ready before web fails.
	recipe("false")
	r = request("second")
	res, err = f.apply(r, f.plan(r))
	if reasonOf(t, err) != host.ReasonUnhealthy || res.Outcome != host.OutcomeFailed {
		t.Fatal("unhealthy:", err, res)
	}
	restored("unhealthy", res)

	// Without Rollback a cancel leaves the new containers.
	ctx, cancel := context.WithCancel(f.ctx)
	r = request("third")
	p := f.plan(r)
	stop := hookAt(map[string]func(){"started": func() { time.AfterFunc(1500*time.Millisecond, cancel) }})
	res, err = f.h.Apply(ctx, host.ApplyRequest{RequestID: f.id(), Request: r, Digest: p.Digest}, nil)
	stop()
	cancel()
	if reasonOf(t, err) != host.ReasonCancelled || res.Outcome != host.OutcomeCancelled {
		t.Fatal("cancelled:", err, res)
	}
	if after := inspect(); after != before || f.names() != names {
		t.Fatalf("cancelled: containers changed\nbefore: %s\nafter: %s (%s)", before, after, f.names())
	}

	// A lost answer to the renames back: unknown, and the stack is refused
	// until it is settled.
	cut := proxy.add(func(r *http.Request) bool {
		return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/rename") && !strings.Contains(r.URL.Query().Get("name"), "previous")
	}, true, 0)
	cut.armed.Store(true)
	r = request("fourth")
	res, err = f.apply(r, f.plan(r))
	cut.armed.Store(false)
	if err == nil || res.Outcome != host.OutcomeUnknown {
		t.Fatal("lost rename:", err, res)
	}
	if _, err := f.h.Plan(f.ctx, r); reasonOf(t, err) != host.ReasonUpdateInterrupted {
		t.Fatal("plan after an interrupted update:", err)
	}
	if _, err := f.h.Acknowledge(f.ctx, res.RequestID); err != nil {
		t.Fatal(err)
	}

	// Recover needs no recipe, but a choice. Its plan tells old from new.
	settle := func(choice host.RecoverChoice) host.Request {
		return host.Request{Action: host.Recover, Stack: f.stack, Recover: choice}
	}
	if _, err := f.h.Plan(f.ctx, settle("")); reasonOf(t, err) != host.ReasonInvalidRequest {
		t.Fatal("recover without a choice:", err)
	}
	back := f.plan(settle(host.RecoverPrevious))
	seen := map[string]string{}
	for _, change := range back.Changes {
		if change.Container == nil || change.Container.ImageID == "" || change.Container.Created.IsZero() {
			t.Fatalf("a container is not described: %+v", change)
		}
		if change.Verb == host.VerbRestore {
			seen[change.Resource.Service] = change.Container.ID
		}
	}
	if !maps.Equal(seen, ids) {
		t.Fatalf("recover would restore %v, want %v", seen, ids)
	}
	// The replacements were removed before the renames failed: there is nothing
	// current to keep.
	if _, err := f.h.Plan(f.ctx, settle(host.RecoverCurrent)); reasonOf(t, err) != host.ReasonInvalidRequest {
		t.Fatal("kept a container that is not there:", err)
	}
	if res, err = f.apply(settle(host.RecoverPrevious), back); err != nil {
		t.Fatal(err, failureDetail(err), res)
	}
	for _, item := range res.Resources {
		if item.State != host.ResourceDone {
			t.Fatalf("recover: %+v", item)
		}
	}
	if after := inspect(); after != before || f.names() != names {
		t.Fatalf("recover: containers changed\nbefore: %s\nafter: %s (%s)", before, after, f.names())
	}
	if p := f.plan(settle(host.RecoverPrevious)); len(p.Changes) != 0 {
		t.Fatal("still something to recover:", p.Changes)
	}

	// Set aside again, for down.
	runEngine(t, f.env, "rename", f.stack+"_db", f.stack+"_db.dill-previous")

	// Down finds the containers that were set aside.
	down := host.Request{Action: host.Down, Stack: f.stack}
	if _, err := f.apply(down, f.plan(down)); err != nil {
		t.Fatal(err, failureDetail(err))
	}
	if left := f.names(); left != "" {
		t.Fatal("left after down:", left)
	}
}

// Declared with an image VOLUME, a container's data is in an anonymous volume.
// A replacement that cannot start must not stay in the way of the previous one.
func TestHostApplyRollbackCarriedVolume(t *testing.T) {
	f := newApplyFixture(t)
	service := func(command string) string {
		return `image = "docker.io/library/redis:7-alpine"; pullPolicy = "missing"; environment { ["K"] = read("env:VALUE") }; ` + command
	}
	f.recipe(map[string]string{"cache": service("")})
	r := f.request()
	r.Timeout = 2 * time.Minute
	r.Rollback = true
	r.Recipe.Variables = map[string]string{"VALUE": "first"}
	if _, err := f.apply(r, f.plan(r)); err != nil {
		t.Fatal(err, failureDetail(err))
	}
	inspect := func() string {
		return runEngine(t, f.env, "inspect", "--format", "{{.Id}} {{.State.Running}} {{range .Mounts}}{{.Name}}{{end}}", f.stack+"_cache")
	}
	before := inspect()
	f.recipe(map[string]string{"cache": service(`entrypoint = List("/no/such/file")`)})
	res, err := f.apply(r, f.plan(r))
	if err == nil {
		t.Fatal("a container without its entrypoint started")
	}
	if after := inspect(); after != before {
		t.Fatalf("containers changed: %v %+v\nbefore: %s\nafter: %s", err, res, before, after)
	}
	if item := serviceResult(res, "cache"); item.State != host.ResourceRestored {
		t.Fatalf("%+v", *item)
	}
}

// RecoverCurrent removes the previous container and leaves the new one alone.
func TestHostApplyRecoverCurrent(t *testing.T) {
	f := newApplyFixture(t)
	f.recipe(map[string]string{"web": sleeper("")})
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": "first"}
	if _, err := f.apply(r, f.plan(r)); err != nil {
		t.Fatal(err, failureDetail(err))
	}
	// As an update that was killed once its replacement ran.
	runEngine(t, f.env, "stop", f.stack+"_web")
	runEngine(t, f.env, "rename", f.stack+"_web", f.stack+"_web.dill-previous")
	runEngine(t, f.env, "run", "-d", "--name", f.stack+"_web", "--label", "dill.managed=true", "--label", "dill.stack="+f.stack,
		"--label", "dill.service=web", applyImage, "sleep", "600")
	current := runEngine(t, f.env, "inspect", "--format", "{{.Id}}", f.stack+"_web")
	keep := host.Request{Action: host.Recover, Stack: f.stack, Recover: host.RecoverCurrent}
	reviewed := f.plan(keep)
	other := keep
	other.Recover = host.RecoverPrevious
	if res, err := f.apply(other, reviewed); reasonOf(t, err) != host.ReasonReviewChanged || res.Outcome != host.OutcomeDeclined {
		t.Fatal("the other choice under this review:", err, res)
	}
	res, err := f.apply(keep, reviewed)
	if err != nil {
		t.Fatal(err, failureDetail(err), res)
	}
	states := map[host.Verb]host.ResourceState{}
	for _, item := range res.Resources {
		states[item.Verb] = item.State
	}
	if len(states) != 2 || states[host.VerbRemove] != host.ResourceDone || states[host.VerbKeep] != host.ResourceKept {
		t.Fatal("results:", res.Resources)
	}
	if f.names() != f.stack+"_web" || runEngine(t, f.env, "inspect", "--format", "{{.Id}} {{.State.Running}}", f.stack+"_web") != strings.TrimSpace(current)+" true" {
		t.Fatal("containers:", f.names())
	}
}
