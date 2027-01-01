//go:build integration

package integration

import (
	"errors"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// The beforeStop jobs of a service run while it still does, and a failure of one
// leaves it running. The afterStart jobs run after every start of it, and not for
// a container that ran already. By commands in it and by jobs with an image.
func TestHostHooksAroundAStopAndAStart(t *testing.T) {
	for name, job := range map[string]string{
		"runIn": `runIn = "web"`,
		"image": `image = "` + applyImage + `"; pullPolicy = "missing"`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newApplyFixture(t)
			f.recipeWith(`jobs {
  ["save"] { `+job+`; command { "sh"; "-c"; read("env:SAVE") }; timeout = 10.s }
  ["open"] { `+job+`; command { "sh"; "-c"; "echo open >> /tmp/opened" } }
}`, map[string]string{"web": sleeper(`hooks { beforeStop { "save" }; afterStart { "open" } }`)})
			const saves, full = "echo saved >> /tmp/saved", "echo disk full >&2; exit 1"
			request := func(action host.Action, save, value string) host.Request {
				r := f.request()
				r.Action = action
				if action == host.Stop || action == host.Down {
					r.Timeout = 0
				}
				r.Recipe.Variables = map[string]string{"SAVE": save, "VALUE": value}
				return r
			}
			apply := func(r host.Request, anyway ...string) (host.Result, error) {
				p := f.plan(r)
				return f.h.Apply(f.ctx, host.ApplyRequest{RequestID: f.id(), Request: r, Digest: p.Digest, StopAnyway: anyway}, nil)
			}
			succeeds := func(r host.Request, anyway ...string) {
				t.Helper()
				if res, err := apply(r, anyway...); err != nil || res.Outcome != host.OutcomeSucceeded {
					t.Fatal(r.Action, err, failureDetail(err), res)
				}
			}
			web := func() string {
				return runEngine(t, f.env, "inspect", "-f", "{{.Id}} {{.State.Running}} {{.State.StartedAt}}", f.stack+"_web")
			}
			// A job with an image writes in a container of its own.
			wrote := func(file string, lines int) {
				t.Helper()
				if name != "runIn" {
					return
				}
				if got := runEngine(t, f.env, "exec", f.stack+"_web", "sh", "-c", "cat "+file+" 2>/dev/null || true"); len(strings.Fields(got)) != lines {
					t.Fatalf("%s: %q, want %d lines", file, got, lines)
				}
			}
			noJobs := func() {
				t.Helper()
				if left := runEngine(t, f.env, "ps", "-aq", "--filter", "label=dill.stack="+f.stack, "--filter", "label=dill.job"); left != "" {
					t.Fatal("a job container stayed:", left)
				}
			}

			succeeds(request(host.Up, saves, "one"))
			wrote("/tmp/opened", 1)
			succeeds(request(host.Up, saves, "one"))
			wrote("/tmp/opened", 1)
			noJobs()

			before := web()
			for _, refused := range []host.Request{request(host.Stop, full, "one"), request(host.Restart, full, "one"), request(host.Up, full, "two"), request(host.Down, full, "one")} {
				res, err := apply(refused)
				var failure *host.Error
				if !errors.As(err, &failure) || failure.Reason != host.ReasonJobFailed || res.Outcome != host.OutcomeFailed ||
					!strings.Contains(failure.Detail, `beforeStop job "save"`) {
					t.Fatal(refused.Action, err, failureDetail(err), res.Outcome)
				}
				if after := web(); after != before {
					t.Fatal(refused.Action, "changed:", before, after)
				}
				noJobs()
			}

			// A command past its limit has failed, and going ahead ends it with
			// its container.
			stops := full
			if name == "runIn" {
				stops = "sleep 300"
				res, err := apply(request(host.Stop, stops, "one"))
				var failure *host.Error
				if !errors.As(err, &failure) || failure.Reason != host.ReasonJobFailed || res.Outcome != host.OutcomeFailed ||
					!strings.Contains(failure.Detail, "no answer within 10s") || web() != before {
					t.Fatal(err, failureDetail(err), res.Outcome)
				}
			}
			succeeds(request(host.Stop, stops, "one"), "web")
			if !strings.Contains(web(), " false ") {
				t.Fatal("not stopped:", web())
			}
			succeeds(request(host.Start, saves, "one"))
			wrote("/tmp/opened", 2)
			succeeds(request(host.Restart, saves, "one"))
			wrote("/tmp/opened", 3)
			wrote("/tmp/saved", 1)
			before = web()
			succeeds(request(host.Up, saves, "two"))
			if web() == before {
				t.Fatal("not replaced")
			}
			wrote("/tmp/opened", 1)
			succeeds(request(host.Down, saves, "two"))
			noJobs()
		})
	}
}
