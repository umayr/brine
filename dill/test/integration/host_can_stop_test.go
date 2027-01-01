//go:build integration

package integration

import (
	"errors"
	"slices"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// A service is asked before it is stopped, by a command in it and by a job with
// an image: a no and a check that takes too long change nothing, and it is
// stopped on a yes or anyway.
func TestHostCanStop(t *testing.T) {
	for name, job := range map[string]string{
		"runIn": `runIn = "web"`,
		"image": `image = "` + applyImage + `"; pullPolicy = "missing"`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newApplyFixture(t)
			f.recipeWith(`jobs { ["idle"] { `+job+`; command { "sh"; "-c"; read("env:CHECK") }; timeout = 5.s } }`,
				map[string]string{"web": sleeper(`hooks { canStop { "idle" } }`)})
			request := func(action host.Action, check, value string) host.Request {
				r := f.request()
				r.Action = action
				if action == host.Stop {
					r.Timeout = 0
				}
				r.Recipe.Variables = map[string]string{"CHECK": check, "VALUE": value}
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
			noJobs := func() {
				t.Helper()
				if left := runEngine(t, f.env, "ps", "-aq", "--filter", "label=dill.stack="+f.stack, "--filter", "label=dill.job"); left != "" {
					t.Fatal("a job container stayed:", left)
				}
			}

			succeeds(request(host.Up, "exit 0", "one"))
			before := web()
			// An engine does not keep the order between stdout and stderr.
			const busy = "echo 3 players online >&2; exit 1"
			for _, refused := range []struct {
				request host.Request
				want    host.NotNow
			}{
				{request(host.Up, busy, "two"), host.NotNow{Service: "web", Job: "idle", Said: "3 players online"}},
				{request(host.Restart, busy, "one"), host.NotNow{Service: "web", Job: "idle", Said: "3 players online"}},
				{request(host.Stop, "exit 127", "one"), host.NotNow{Service: "web", Job: "idle", CheckFailed: true, Said: "exit 127 with no output"}},
				{request(host.Stop, "sleep 60", "one"), host.NotNow{Service: "web", Job: "idle", CheckFailed: true, Said: "no answer within 5s"}},
			} {
				res, err := apply(refused.request)
				var failure *host.Error
				if !errors.As(err, &failure) || failure.Reason != host.ReasonNotNow || res.Outcome != host.OutcomeDeclined ||
					!slices.Equal(failure.NotNow, []host.NotNow{refused.want}) {
					t.Fatal(err, failureDetail(err), res.Outcome)
				}
				if after := web(); after != before {
					t.Fatal("changed:", before, after)
				}
				noJobs()
			}

			succeeds(request(host.Restart, "exit 0", "one"))
			if web() == before {
				t.Fatal("not restarted")
			}
			noJobs()
			before = web()
			succeeds(request(host.Up, busy, "two"), "web")
			if web() == before {
				t.Fatal("not replaced")
			}
		})
	}
}
