//go:build integration

package integration

import (
	"errors"
	"slices"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// A service that shares the network of another is asked before a restart or a
// replacement of that one takes it along, and a no of it leaves both.
func TestHostCanStopSharedNetwork(t *testing.T) {
	f := newApplyFixture(t)
	f.recipeWith(`jobs {
  ["tunnel"] { runIn = "vpn"; command { "true" } }
  ["idle"] { runIn = "app"; command { "sh"; "-c"; read("env:CHECK") } }
}`, map[string]string{
		"vpn": sleeper(`labels { ["v"] = read("env:VPN") }; hooks { canStop { "tunnel" } }`),
		"app": sleeper(`network { service = "vpn" }; hooks { canStop { "idle" } }`),
	})
	request := func(action host.Action, check, vpn string) host.Request {
		r := f.request()
		r.Action = action
		if action == host.Restart {
			r.Services = []string{"vpn"}
		}
		r.Recipe.Variables = map[string]string{"CHECK": check, "VPN": vpn, "VALUE": "one"}
		return r
	}
	apply := func(r host.Request) (host.Result, error) {
		p := f.plan(r)
		return f.h.Apply(f.ctx, host.ApplyRequest{RequestID: f.id(), Request: r, Digest: p.Digest}, nil)
	}
	succeeds := func(r host.Request) {
		t.Helper()
		if res, err := apply(r); err != nil || res.Outcome != host.OutcomeSucceeded {
			t.Fatal(r.Action, err, failureDetail(err), res)
		}
	}
	containers := func() (out [2]string) {
		for i, service := range []string{"vpn", "app"} {
			out[i] = runEngine(t, f.env, "inspect", "-f", "{{.Id}} {{.State.Running}} {{.State.StartedAt}}", f.stack+"_"+service)
		}
		return out
	}

	succeeds(request(host.Up, "exit 0", "one"))
	before := containers()
	const busy = "echo 3 players online; exit 1"
	for _, refused := range []host.Request{request(host.Restart, busy, "one"), request(host.Up, busy, "two")} {
		res, err := apply(refused)
		var failure *host.Error
		if !errors.As(err, &failure) || failure.Reason != host.ReasonNotNow || res.Outcome != host.OutcomeDeclined ||
			!slices.Equal(failure.NotNow, []host.NotNow{{Service: "app", Job: "idle", Said: "3 players online"}}) {
			t.Fatal(refused.Action, err, failureDetail(err), res.Outcome)
		}
		if after := containers(); after != before {
			t.Fatal("changed:", before, after)
		}
	}
	for _, allowed := range []host.Request{request(host.Restart, "exit 0", "one"), request(host.Up, "exit 0", "two")} {
		before = containers()
		succeeds(allowed)
		if after := containers(); after[0] == before[0] || after[1] == before[1] {
			t.Fatal(allowed.Action, "left one:", before, after)
		}
	}
}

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
