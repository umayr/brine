//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

type applyFixture struct {
	t       *testing.T
	ctx     context.Context
	h       *host.Host
	options host.Options
	root    string
	stack   string
	bin     string
	env     string
	socket  string // the engine's own socket
}

func newApplyFixture(t *testing.T) *applyFixture { return newApplyFixtureOn(t, nil) }

// newApplyFixtureOn opens the host on the socket change returns for the
// engine's, and with the options change leaves.
func newApplyFixtureOn(t *testing.T, change func(socket string, o *host.Options)) *applyFixture {
	env := integrationEnv(t)
	socket := hostSocket(env.engine)
	if !strings.HasPrefix(socket, "unix:///") {
		t.Skip("set DILL_ENGINE_SOCKET to a unix socket")
	}
	pkl := os.Getenv("DILL_PKL_PATH")
	if pkl == "" {
		var err error
		if pkl, err = exec.LookPath("pkl"); err != nil {
			t.Fatal("pinned Pkl required")
		}
	}
	pkl, err := filepath.Abs(pkl)
	if err != nil {
		t.Fatal(err)
	}
	repo := repoRoot(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join(repo, "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "dill.pkl"), schema, 0o600); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	if err := os.Chmod(state, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	t.Cleanup(cancel)
	options := host.Options{Engine: host.EngineKind(env.engine), Socket: socket, StateDir: state,
		SecretsDir: "/run/dill/secrets", PklPath: pkl, PklCacheDir: t.TempDir()}
	if change != nil {
		change(socket, &options)
	}
	h, err := host.Open(ctx, options)
	if err != nil {
		t.Fatal(err, failureDetail(err))
	}
	forgetMarker(t, env.engine, options.StateDir)
	t.Cleanup(func() { h.Close() })
	f := &applyFixture{t: t, ctx: ctx, h: h, options: options, root: root, bin: dillBinary(t, repo), env: env.engine, socket: socket,
		stack: fmt.Sprintf("dill-it-apply-%d", time.Now().UnixNano())}
	cleanupStack(t, f.bin, "", f.stack)
	return f
}

// recipe writes main.pkl with the services given as Pkl bodies.
func (f *applyFixture) recipe(services map[string]string) { f.recipeWith("", services) }

// recipeWith also declares the jobs, given as Pkl, and a name.
func (f *applyFixture) recipeWith(extra string, services map[string]string) {
	f.t.Helper()
	var body []string
	for name, service := range services {
		body = append(body, fmt.Sprintf("[%q] { %s }", name, service))
	}
	text := "amends \"dill.pkl\"\nconfig { engine = \"" + f.env + "\"; " + extra + " services {\n" + strings.Join(body, "\n") + "\n} }\n"
	if err := os.WriteFile(filepath.Join(f.root, "main.pkl"), []byte(text), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *applyFixture) request() host.Request {
	return host.Request{Action: host.Up, Stack: f.stack, Recipe: &host.Recipe{Root: f.root, Entrypoint: "main.pkl"}, Timeout: 20 * time.Second}
}

func (f *applyFixture) plan(r host.Request) host.Plan {
	f.t.Helper()
	p, err := f.h.Plan(f.ctx, r)
	if err != nil {
		f.t.Fatal(err, failureDetail(err))
	}
	return p
}

func failureDetail(err error) string {
	var failure *host.Error
	if errors.As(err, &failure) {
		return string(failure.Reason) + ": " + failure.Detail
	}
	return ""
}

var applyID uint64

func (f *applyFixture) id() string {
	applyID++
	return fmt.Sprintf("%032x", uint64(time.Now().UnixNano())+applyID)
}

type recordedEvents struct {
	mu     sync.Mutex
	events []host.Event
}

func (r *recordedEvents) add(e host.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

func resultOf(res host.Result, kind host.ResourceKind, name string) *host.ResourceResult {
	for i := range res.Resources {
		if res.Resources[i].Resource.Kind == kind && res.Resources[i].Resource.Name == name {
			return &res.Resources[i]
		}
	}
	return nil
}

func serviceResult(res host.Result, service string) *host.ResourceResult {
	for i := range res.Resources {
		if res.Resources[i].Resource.Kind == host.Container && res.Resources[i].Resource.Service == service {
			return &res.Resources[i]
		}
	}
	return nil
}

const applyImage = "docker.io/library/busybox:1.36"

func sleeper(extra string) string {
	return `image = "` + applyImage + `"; pullPolicy = "missing"; command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done"); environment { ["K"] = read("env:VALUE") } ` + extra
}

// Apply runs a reviewed up on a real engine and records what it did.
func TestHostApplyUp(t *testing.T) {
	f := newApplyFixture(t)
	f.recipe(map[string]string{"web": sleeper(""), "old": sleeper("")})
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": "planted-value-one"}
	reviewed := f.plan(r)

	// A review that has gone stale is declined with nothing changed.
	stale := r
	stale.Recipe = &host.Recipe{Root: f.root, Entrypoint: "main.pkl", Variables: map[string]string{"VALUE": "planted-value-two"}}
	staleID := f.id()
	res, err := f.h.Apply(f.ctx, host.ApplyRequest{RequestID: staleID, Request: stale, Digest: reviewed.Digest}, nil)
	var failure *host.Error
	if !errors.As(err, &failure) || failure.Reason != host.ReasonReviewChanged || res.Outcome != host.OutcomeDeclined || len(res.Resources) != 0 {
		t.Fatal("stale review:", err, res)
	}
	if again := f.plan(r); again.Digest != reviewed.Digest {
		t.Fatal("a declined apply changed the plan")
	}

	// The reviewed request runs, and says what it did.
	var seen recordedEvents
	id := f.id()
	res, err = f.h.Apply(f.ctx, host.ApplyRequest{RequestID: id, Request: r, Digest: reviewed.Digest}, seen.add)
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, failureDetail(err), res)
	}
	for _, service := range []string{"web", "old"} {
		got := serviceResult(res, service)
		if got == nil || got.State != host.ResourceDone || got.Verb != host.VerbCreate || got.ContainerID == "" || got.ImageID == "" {
			t.Fatal(service, got)
		}
	}
	// The engines may have the image already.
	if pulled := resultOf(res, host.Image, applyImage); pulled != nil && pulled.State != host.ResourceDone {
		t.Fatal("pull", pulled)
	}
	if res.EngineID == "" || res.Stack != f.stack || res.Action != host.Up {
		t.Fatal(res)
	}
	seen.mu.Lock()
	kinds := map[host.EventKind]int{}
	for i, e := range seen.events {
		kinds[e.Kind]++
		if e.Seq != uint64(i+1) || e.RequestID != id {
			t.Fatal("events out of order", seen.events)
		}
	}
	last := seen.events[len(seen.events)-1]
	seen.mu.Unlock()
	if kinds[host.EventOperationStarted] != 1 || last.Kind != host.EventOperationFinished || kinds[host.EventResourceFinished] < 2 {
		t.Fatal("events", kinds)
	}
	status, err := f.h.Status(f.ctx, id)
	if err != nil || status.Outcome != host.OutcomeSucceeded || len(status.Resources) != len(res.Resources) || status.Events != last.Seq {
		t.Fatal("status", err, status)
	}

	// The same ID with the same request runs nothing; with another it is refused.
	again, err := f.h.Apply(f.ctx, host.ApplyRequest{RequestID: id, Request: r, Digest: reviewed.Digest}, nil)
	if err != nil || again.Outcome != host.OutcomeSucceeded || serviceResult(again, "web").ContainerID != serviceResult(res, "web").ContainerID {
		t.Fatal("repeat", err, again)
	}
	other := r
	other.Services = []string{"web"}
	if _, err := f.h.Apply(f.ctx, host.ApplyRequest{RequestID: id, Request: other, Digest: reviewed.Digest}, nil); !errors.As(err, &failure) || failure.Reason != host.ReasonRequestIDReused {
		t.Fatal("reused id:", err)
	}
	// Nothing is left to change.
	for _, c := range f.plan(r).Changes {
		if c.Resource.Kind == host.Container && c.Verb != host.VerbNone {
			t.Fatal("not converged", c)
		}
	}

	// A changed variable recreates both containers, with new IDs.
	r.Recipe.Variables = map[string]string{"VALUE": "planted-value-two"}
	changed := f.plan(r)
	res2, err := f.h.Apply(f.ctx, host.ApplyRequest{RequestID: f.id(), Request: r, Digest: changed.Digest}, nil)
	if err != nil || res2.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, failureDetail(err), res2)
	}
	for _, service := range []string{"web", "old"} {
		before, after := serviceResult(res, service), serviceResult(res2, service)
		if after.Verb != host.VerbRecreate || after.State != host.ResourceDone || after.ContainerID == "" || after.ContainerID == before.ContainerID {
			t.Fatal(service, before, after)
		}
	}
	if strings.Contains(fmt.Sprint(res2), "planted") {
		t.Fatal("a value is in the result")
	}
}

// What Apply records when the engine answers with a failure.
func TestHostApplyFailures(t *testing.T) {
	f := newApplyFixture(t)
	// An image that cannot be pulled declines the request before any change.
	f.recipe(map[string]string{"web": sleeper(""), "ghost": `image = "docker.io/library/dill-no-such-image:0"; pullPolicy = "missing"`})
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": "x"}
	p := f.plan(r)
	res, err := f.h.Apply(f.ctx, host.ApplyRequest{RequestID: f.id(), Request: r, Digest: p.Digest}, nil)
	var failure *host.Error
	if !errors.As(err, &failure) || failure.Reason != host.ReasonImageUnavailable || res.Outcome != host.OutcomeDeclined {
		t.Fatal("unpullable image:", err, res)
	}
	for _, c := range f.plan(r).Changes {
		if c.Resource.Kind == host.Container && c.Verb != host.VerbCreate {
			t.Fatal("the declined request changed the stack", c)
		}
	}

	// A service that never becomes healthy fails the request. The service
	// started before it stays, as dill up leaves it.
	f.recipe(map[string]string{"web": sleeper(""), "sick": sleeper(`healthcheck { test = new ExecTest { argv { "false" } }; interval = 1.s; retries = 1 }`)})
	r.Timeout = 8 * time.Second
	p = f.plan(r)
	res, err = f.h.Apply(f.ctx, host.ApplyRequest{RequestID: f.id(), Request: r, Digest: p.Digest}, nil)
	if !errors.As(err, &failure) || res.Outcome != host.OutcomeFailed || res.Reason != failure.Reason {
		t.Fatal("unhealthy:", err, res)
	}
	// What this run created stays, and the result names it.
	for _, service := range []string{"web", "sick"} {
		got := serviceResult(res, service)
		if got == nil || got.ContainerID == "" || got.ImageID == "" || containerState(t, f.env, got.ContainerID) != "running" {
			t.Fatal(service, got)
		}
	}
	if got := serviceResult(res, "sick"); got.State != host.ResourceFailed || !strings.Contains(got.Detail, "left in place") {
		t.Fatal("sick", got)
	}
	// The next one finds nothing to change, and still does not succeed.
	p = f.plan(r)
	if res, err = f.h.Apply(f.ctx, host.ApplyRequest{RequestID: f.id(), Request: r, Digest: p.Digest}, nil); err == nil || res.Outcome != host.OutcomeFailed {
		t.Fatal("unhealthy, again:", err, res)
	}
	if failure.Reason != host.ReasonUnhealthy && failure.Reason != host.ReasonEngineError {
		t.Fatal(failure.Reason, failure.Detail)
	}
}
