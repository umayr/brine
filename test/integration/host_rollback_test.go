//go:build integration

package integration

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/umayr/dill/host"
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
