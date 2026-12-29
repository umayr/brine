package host_test

import (
	"context"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

const jobWaitRecipe = `amends "../dill.pkl"
engine = "docker"
jobs { ["report"] { image = "busybox"; command { "true" }; trigger = "manual"; dependsOn { "db" } } }
services { ["db"] { image = "busybox"; healthcheck { test { "true" } } } }
`

// A job run by hand waits for a service that is still starting, and says which
// one when it cannot start.
func TestAJobRunWaitsForItsServices(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		health func(look int) string
		stop   bool
		want   []string // the steps
		reason host.Reason
	}{
		"ready": {health: func(int) string { return "healthy" }, want: []string{"checking done", "job report done"}},
		"starting": {health: func(look int) string {
			if look < 3 {
				return "starting"
			}
			return "healthy"
		}, want: []string{"checking done", "health app_db done", "job report done"}},
		"unhealthy": {health: func(look int) string {
			if look < 3 {
				return "starting"
			}
			return "unhealthy"
		}, want: []string{"checking done", "health app_db failed unhealthy"}, reason: host.ReasonUnhealthy},
		"stopped": {stop: true, want: []string{"checking done", "health app_db failed exited 0"}, reason: host.ReasonUnhealthy},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newUpRig(t, jobWaitRecipe, nil)
			r.timeout = unhurried
			r.engine.health = func(*upContainer) string { return "healthy" }
			r.up()
			looks := 0
			r.engine.mu.Lock()
			if r.engine.logs = "db: not yet\n"; tc.health != nil {
				r.engine.health = func(c *upContainer) string {
					if c.labels["dill.service"] != "db" {
						return "healthy"
					}
					looks++
					return tc.health(looks)
				}
			}
			r.engine.mu.Unlock()
			if tc.stop {
				r.engine.mu.Lock()
				r.engine.find("app_db").status = "exited"
				r.engine.mu.Unlock()
			}
			request := r.request()
			request.Action, request.JobName, request.Timeout, request.Recipe.ShipBinds = host.Job, "report", 0, false
			plan, err := r.h.Plan(context.Background(), request)
			if err != nil {
				t.Fatal(err, detailOf(err))
			}
			began := time.Now()
			res, err := r.h.Apply(context.Background(), host.ApplyRequest{RequestID: newID(), Request: request, Digest: plan.Digest}, nil)
			if (err == nil) != (tc.reason == "") || res.Reason != tc.reason {
				t.Fatal(res.Outcome, res.Reason, err, detailOf(err))
			}
			wantSteps(t, res.Steps, tc.want...)
			if len(res.Resources) != 1 || res.Resources[0].Resource.Kind != host.JobRun {
				t.Fatalf("a service the job needs is told as one of its results: %+v", res.Resources)
			}
			if tc.reason == "" {
				return
			}
			if res.Outcome != host.OutcomeFailed || res.Resources[0].State != host.ResourceNotAttempted {
				t.Fatalf("%s %+v", res.Outcome, res.Resources)
			}
			if tc.stop && time.Since(began) > 20*time.Second {
				t.Fatal("waited for a service that is stopped")
			}
			if out := r.h.FailedOutput(res.RequestID); len(out) != 1 || out[0].Resource.Service != "db" {
				t.Fatalf("output: %+v", out)
			}
		})
	}
}
