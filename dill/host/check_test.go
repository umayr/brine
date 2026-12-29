//go:build linux || darwin

package host_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

// web checks itself with "health", whose command fails from version 2 on.
const checkRecipe = `amends "../dill.pkl"
engine = "docker"
jobs {
  ["health"] { image = "curl"; command { if (read("env:VERSION") == "1") "true" else "false" } }
}
services {
  ["web"] { image = "busybox:" + read("env:VERSION"); restart = "no"; hooks { check { "health" } } }
}
`

func job(c *upContainer) bool { return c.labels["dill.job-name"] != "" }

// deploy plans and applies what the rig has now.
func (r *upRig) deploy() (host.Result, error) {
	r.t.Helper()
	plan, err := r.plan()
	if err != nil {
		r.t.Fatal("plan: ", err, detailOf(err))
	}
	return r.apply(plan, 0, "")
}

// left is how many containers of the service there are, set aside ones too.
func (r *upRig) left(service string) int {
	r.engine.mu.Lock()
	defer r.engine.mu.Unlock()
	n := 0
	for _, c := range r.engine.containers {
		if c.labels["dill.service"] == service {
			n++
		}
	}
	return n
}

func TestCheckPasses(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, checkRecipe, nil)
	res := r.up()
	wantSteps(t, res.Steps, "checking done", "starting app_web done", "check health done")
	if got := resource(t, res, host.JobRun, ""); got.State != host.ResourceDone || got.ContainerID == "" {
		t.Fatalf("%+v", got)
	}
}

func TestCheckThatFails(t *testing.T) {
	t.Parallel()
	for name, rollback := range map[string]bool{"rolled back": true, "left": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newUpRig(t, checkRecipe, nil)
			r.up()
			old := r.container("web").id
			r.vars["VERSION"], r.rollback = "2", rollback
			r.engine.logs = "connection refused\n"
			res, err := r.deploy()
			if err == nil || res.Outcome != host.OutcomeFailed || res.Reason != host.ReasonJobFailed || !strings.Contains(detailOf(err), `check "health" failed`) {
				t.Fatal(res.Outcome, res.Reason, err, detailOf(err))
			}
			web, check := resource(t, res, host.Container, "web"), resource(t, res, host.JobRun, "")
			if check.State != host.ResourceFailed || check.Reason != host.ReasonJobFailed {
				t.Fatalf("%+v", check)
			}
			if out := r.h.FailedOutput(res.RequestID); len(out) != 1 || out[0].Resource.Name != "health" || !slices.Equal(out[0].Lines, []string{"connection refused"}) {
				t.Fatalf("%+v", out)
			}
			now := r.container("web")
			if now.status != "running" || r.left("web") != 1 || (now.id == old) != rollback {
				t.Fatal(now, r.left("web"))
			}
			if rollback {
				wantSteps(t, res.Steps, "checking done", "replacing app_web done", "check health failed exited 1", "returning app_web done")
				if web.State != host.ResourceRestored || !strings.Contains(web.Detail, "health") {
					t.Fatalf("%+v", web)
				}
				return
			}
			wantSteps(t, res.Steps, "checking done", "replacing app_web done", "check health failed exited 1")
			if !strings.Contains(detailOf(err), "left in place: app_web") && !strings.Contains(detailOf(err), "left in place: web") {
				t.Fatal(detailOf(err))
			}
		})
	}
}

// A check that runs when the request is cancelled or out of time is stopped,
// and only then is the previous container put back.
func TestCheckStoppedBeforeRollback(t *testing.T) {
	t.Parallel()
	for name, cancelled := range map[string]bool{"cancelled": true, "out of time": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newUpRig(t, checkRecipe, nil)
			r.up()
			old := r.container("web").id
			r.vars["VERSION"], r.rollback = "2", true
			r.engine.hangs = job
			plan, err := r.plan()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var order []string
			r.engine.arrives = func(method, path string) {
				switch {
				case method != http.MethodPost:
				case strings.HasSuffix(path, "/wait"):
					if cancelled {
						time.AfterFunc(100*time.Millisecond, cancel)
					}
				case strings.HasSuffix(path, "/stop"), strings.HasSuffix(path, "/rename"):
					order = append(order, path[strings.LastIndex(path, "/")+1:])
				}
			}
			request := r.request()
			res, err := r.h.Apply(ctx, host.ApplyRequest{RequestID: newID(), Request: request, Digest: plan.Digest}, nil)
			want := host.OutcomeFailed
			if cancelled {
				want = host.OutcomeCancelled
			}
			if err == nil || res.Outcome != want {
				t.Fatal(res.Outcome, res.Reason, err, detailOf(err))
			}
			// Old stopped and set aside, check stopped, new stopped, old back.
			if now := r.container("web"); now.id != old || now.status != "running" || len(order) < 4 || !slices.Equal(order[:3], []string{"stop", "rename", "stop"}) {
				t.Fatal(order, now)
			}
			if web := resource(t, res, host.Container, "web"); web.State != host.ResourceRestored {
				t.Fatalf("%+v", web)
			}
			if check := resource(t, res, host.JobRun, ""); check.State != host.ResourceFailed {
				t.Fatalf("%+v", check)
			}
		})
	}
}

// One that cannot be stopped is unknown, and so is the request, as with a job.
// The previous container is back all the same.
func TestCheckThatCannotBeStopped(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, checkRecipe, nil)
	r.up()
	old := r.container("web").id
	r.vars["VERSION"], r.rollback = "2", true
	r.engine.hangs = job
	r.engine.refuse = func(method, path string) bool {
		return strings.HasSuffix(path, "/stop") && r.engine.find(strings.Split(path, "/")[3]) != nil && job(r.engine.find(strings.Split(path, "/")[3]))
	}
	res, err := r.deploy()
	if err == nil || res.Outcome != host.OutcomeUnknown {
		t.Fatal(res.Outcome, res.Reason, err, detailOf(err))
	}
	if check := resource(t, res, host.JobRun, ""); check.State != host.ResourceUnknown || !strings.Contains(check.Detail, "outcome unknown") {
		t.Fatalf("%+v", check)
	}
	if now := r.container("web"); now.id != old || now.status != "running" {
		t.Fatal(now)
	}
}

// A check the engine will not start failed: nothing of it ran.
func TestCheckThatDoesNotStart(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, checkRecipe, nil)
	r.up()
	old := r.container("web").id
	r.vars["VERSION"], r.rollback = "2", true
	r.engine.refuse = func(method, path string) bool {
		if !strings.HasSuffix(path, "/start") {
			return false
		}
		c := r.engine.find(strings.Split(path, "/")[3])
		return c != nil && job(c)
	}
	res, err := r.deploy()
	if err == nil || res.Outcome != host.OutcomeFailed || r.container("web").id != old {
		t.Fatal(res.Outcome, res.Reason, err, detailOf(err))
	}
	if check := resource(t, res, host.JobRun, ""); check.State != host.ResourceFailed {
		t.Fatalf("%+v", check)
	}
}

func TestCheckThatFailsATakeOver(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, checkRecipe, nil)
	r.vars["VERSION"] = "2"
	const old = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	r.engine.containers[old] = &upContainer{id: old, name: "app_web", image: "busybox:1", imageID: imageID("busybox:1"), status: "running",
		labels: map[string]string{"com.docker.compose.project": "app", "com.docker.compose.service": "web"}}
	r.timeout = unhurried // stopping the old container has to fit
	request := r.request()
	request.TakeOver = []string{old}
	plan, err := r.h.Plan(t.Context(), request)
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	res, err := r.h.Apply(t.Context(), host.ApplyRequest{RequestID: newID(), Request: request, Digest: plan.Digest}, nil)
	if err == nil || res.Outcome != host.OutcomeFailed || res.Reason != host.ReasonJobFailed {
		t.Fatal(res.Outcome, res.Reason, err, detailOf(err))
	}
	r.engine.mu.Lock()
	defer r.engine.mu.Unlock()
	if back := r.engine.containers[old]; back == nil || back.name != "app_web" || back.status != "running" || len(r.engine.containers) != 2 {
		t.Fatalf("%+v", back)
	}
}

// A job that is out of its own time is stopped and failed, not unknown.
func TestJobOutOfTimeInADeploy(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, `amends "../dill.pkl"
engine = "docker"
jobs { ["slow"] { image = "busybox"; command { "true" }; timeout = 1.s } }
services { ["web"] { image = "busybox"; restart = "no"; hooks { beforeUp { ["slow"] {} } } } }
`, nil)
	// One that traps the stop signal and ends with zero.
	r.engine.hangs = job
	r.timeout = unhurried
	res, err := r.deploy()
	if err == nil || res.Outcome != host.OutcomeFailed || res.Reason != host.ReasonJobFailed {
		t.Fatal(res.Outcome, res.Reason, err, detailOf(err))
	}
	if got := resource(t, res, host.JobRun, ""); got.State != host.ResourceFailed {
		t.Fatalf("%+v", got)
	}
}
