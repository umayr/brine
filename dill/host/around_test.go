//go:build linux || darwin

package host_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

// game and web have both hooks, and game a canStop besides.
const aroundRecipe = `amends "../dill.pkl"
engine = "docker"
services {
  ["game"] { image = "game:" + read("env:VERSION"); restart = "no"; environment { ["TOKEN"] = "synthetic-token-1234" }
    hooks { canStop { "idle" }; beforeStop { "save" }; afterStart { "open" } } }
  ["web"] { image = "web:" + read("env:VERSION"); restart = "no"; hooks { beforeStop { "drain" }; afterStart { "warm" } } }
  ["plain"] { image = "plain:" + read("env:VERSION"); restart = "no" }
}
jobs {
  ["idle"] { runIn = "game"; command { "idle" } }
  ["save"] { runIn = "game"; command { "save" }; timeout = 1.s }
  ["open"] { runIn = "game"; command { "open" } }
  ["drain"] { runIn = "web"; command { "drain" } }
  ["warm"] { runIn = "web"; command { "warm" } }
}
`

// timeline is what ran in containers and what was done to them, in order.
type timeline struct {
	mu  sync.Mutex
	all []string
}

func (l *timeline) add(what string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.all = append(l.all, what)
}

func (l *timeline) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.all
	l.all = nil
	return out
}

// traced records on a timeline each command run in a container, by its first
// word, and each stop and start of a service's container, by its service. by
// says how the commands end.
func (r *upRig) traced(by map[string]execEnds) *timeline {
	log := &timeline{}
	r.set(func(e *upEngine) {
		e.ran = nil
		e.execs = func(_ *upContainer, command []string) execEnds {
			log.add(command[0])
			return by[command[0]]
		}
		e.arrives = func(method, path string) {
			part := strings.Split(strings.Trim(path, "/"), "/")
			if method != "POST" || len(part) < 4 || part[1] != "containers" || part[3] != "stop" && part[3] != "start" {
				return
			}
			e.mu.Lock()
			defer e.mu.Unlock()
			if c := e.find(part[2]); c != nil && c.labels["dill.service"] != "" {
				log.add(part[3] + " " + c.labels["dill.service"])
			}
		}
	})
	return log
}

// only keeps what of a timeline is among these.
func only(all []string, these ...string) []string {
	return slices.DeleteFunc(slices.Clone(all), func(s string) bool { return !slices.Contains(these, s) })
}

// beforeAll checks that every one of first is there and ahead of any stop.
func beforeAll(t *testing.T, all []string, first ...string) {
	t.Helper()
	stop := slices.IndexFunc(all, func(s string) bool { return strings.HasPrefix(s, "stop ") })
	for _, job := range first {
		if i := slices.Index(all, job); i < 0 || stop >= 0 && i > stop {
			t.Fatalf("%s is not before the first stop: %q", job, all)
		}
	}
}

func hooksAt(plan host.Plan, phase string) (out []string) {
	for _, h := range plan.Hooks {
		if h.Phase == phase {
			out = append(out, h.Job+":"+strings.Join(h.Services, ","))
		}
	}
	return out
}

// execSteps are the jobs that a result has a step of a command for.
func execSteps(res host.Result) (out []string) {
	for _, s := range res.Steps {
		if s.Kind == host.StepExec {
			out = append(out, s.Resource.Name+":"+string(s.State))
		}
	}
	slices.Sort(out)
	return out
}

func jobResources(res host.Result) (out []string) {
	for _, item := range res.Resources {
		if item.Resource.Kind == host.JobRun {
			out = append(out, item.Resource.Name+":"+string(item.State))
		}
	}
	slices.Sort(out)
	return out
}

// Each request that takes services down runs beforeStop after the asking and
// before anything is stopped, and each that starts them runs afterStart.
func TestHooksAroundEachRequest(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		request func(*upRig) host.Request
		starts  bool
	}{
		"up that replaces": {func(r *upRig) host.Request { r.vars["VERSION"] = "2"; return r.request() }, true},
		"restart":          {func(r *upRig) host.Request { return r.action(host.Restart) }, true},
		"stop":             {func(r *upRig) host.Request { return r.action(host.Stop) }, false},
		"down":             {func(r *upRig) host.Request { return r.action(host.Down) }, false},
		"teardown":         {func(r *upRig) host.Request { return r.action(host.Teardown) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := canStopRig(t, aroundRecipe)
			log := r.traced(nil)
			request := row.request(r)
			plan := r.planOf(request)
			if got := hooksAt(plan, "beforeStop"); !slices.Equal(got, []string{"save:game", "drain:web"}) {
				t.Fatal(got)
			}
			want := []string{}
			if row.starts {
				want = []string{"open:game", "warm:web"}
			}
			if got := hooksAt(plan, "afterStart"); !slices.Equal(got, want) {
				t.Fatal(got)
			}
			if ran := log.take(); len(ran) != 0 {
				t.Fatal("planning ran: ", ran)
			}

			res, err := r.send(request)
			succeeded(t, res, err)
			all := log.take()
			if got := only(all, "idle", "save", "drain"); !slices.Equal(got, []string{"idle", "save", "drain"}) {
				t.Fatal(all)
			}
			beforeAll(t, all, "idle", "save", "drain")
			ran := []string{"drain:done", "save:done"}
			if row.starts {
				ran = []string{"drain:done", "open:done", "save:done", "warm:done"}
				for job, service := range map[string]string{"open": "game", "warm": "web"} {
					// A replaced container is started as it is created.
					if i := slices.Index(all, job); i < 0 || i < slices.Index(all, "drain") {
						t.Fatal(job, all)
					} else if j := slices.Index(all, "start "+service); j > i {
						t.Fatal(job, all)
					}
				}
			} else if got := only(all, "open", "warm"); len(got) != 0 {
				t.Fatal(all)
			}
			if got := execSteps(res); !slices.Equal(got, ran) {
				t.Fatal(got)
			}
			if got := jobResources(res); !slices.Equal(got, ran) {
				t.Fatal(got)
			}
		})
	}
}

// A beforeStop job that does not succeed leaves every service running.
func TestAFailedBeforeStopStopsNothing(t *testing.T) {
	t.Parallel()
	for name, request := range map[string]func(*upRig) host.Request{
		"up that replaces": func(r *upRig) host.Request { r.vars["VERSION"] = "2"; return r.request() },
		"restart":          func(r *upRig) host.Request { return r.action(host.Restart) },
		"stop":             func(r *upRig) host.Request { return r.action(host.Stop) },
		"down":             func(r *upRig) host.Request { return r.action(host.Down) },
		"teardown":         func(r *upRig) host.Request { return r.action(host.Teardown) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := canStopRig(t, aroundRecipe)
			log := r.traced(map[string]execEnds{"save": {code: 1, out: "saving synthetic-token-1234\ndisk full\n"}})
			before := r.containers()
			res, err := r.send(request(r))
			failedHook(t, res, err, `service "game": beforeStop job "save" failed: disk full`)
			if strings.Contains(detailOf(err), "saving") {
				t.Fatal(detailOf(err))
			}
			out := r.h.FailedOutput(res.RequestID)
			if len(out) != 1 || !slices.Equal(out[0].Lines, []string{"saving [redacted]", "disk full"}) {
				t.Fatalf("%+v", out)
			}
			if w := r.writes(); len(w) != 0 {
				t.Fatal("changed: ", w)
			}
			if !slices.Equal(before, r.containers()) || r.container("game").status != "running" || r.container("web").status != "running" {
				t.Fatal(before, r.containers())
			}
			// The first that fails ends them.
			if got := log.take(); !slices.Equal(got, []string{"idle", "save"}) {
				t.Fatal(got)
			}
			if got := execSteps(res); !slices.Equal(got, []string{"save:failed"}) {
				t.Fatal(got)
			}
		})
	}
}

// failedHook checks that a request failed over a job, and how it is told.
func failedHook(t *testing.T, res host.Result, err error, want string) {
	t.Helper()
	failure, ok := errors.AsType[*host.Error](err)
	if !ok || failure.Reason != host.ReasonJobFailed || res.Outcome != host.OutcomeFailed || !strings.Contains(failure.Detail, want) {
		t.Fatalf("%v %s, outcome %q", err, detailOf(err), res.Outcome)
	}
}

// What a job that cannot answer ends with.
func TestABeforeStopThatCannotRun(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		ends execEnds
		said string
	}{
		"not there": {execEnds{code: 127}, "exit 127 with no output"},
		"too long":  {execEnds{hang: true}, "no answer within 1s"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := canStopRig(t, aroundRecipe)
			r.traced(map[string]execEnds{"save": row.ends})
			res, err := r.send(r.action(host.Stop))
			failedHook(t, res, err, `beforeStop job "save" failed: `+row.said)
			if w := r.writes(); len(w) != 0 {
				t.Fatal("changed: ", w)
			}
		})
	}
	t.Run("its service has no container", func(t *testing.T) {
		t.Parallel()
		r := canStopRig(t, strings.Replace(aroundRecipe, `["drain"] { runIn = "web"`, `["drain"] { runIn = "plain"`, 1))
		r.traced(nil)
		r.set(func(e *upEngine) { delete(e.containers, e.find("app_plain").id) })
		res, err := r.send(r.action(host.Stop, "web"))
		failedHook(t, res, err, `beforeStop job "drain" failed: service "plain" has no container`)
		if w := r.writes(); len(w) != 0 {
			t.Fatal("changed: ", w)
		}
	})
}

// A command whose end is not known leaves the outcome unknown, neither failed
// nor done, and going ahead anyway does not pass what may still run.
func TestAHookWithNoKnownEnd(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		job    string
		ends   execEnds
		lost   bool
		action host.Action
		anyway []string
	}{
		"beforeStop, answer lost":                {job: "save", lost: true, action: host.Stop, anyway: []string{"game"}},
		"beforeStop, the engine lost its end":    {job: "save", ends: execEnds{code: -1}, action: host.Stop, anyway: []string{"game"}},
		"afterStart, answer lost":                {job: "open", lost: true, action: host.Restart},
		"afterStart, the engine lost how it did": {job: "open", ends: execEnds{code: -1}, action: host.Restart},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := canStopRig(t, aroundRecipe)
			var lose atomic.Bool
			r.set(func(e *upEngine) {
				e.execs = func(_ *upContainer, command []string) execEnds {
					if command[0] != row.job {
						return execEnds{}
					}
					lose.Store(row.lost)
					return row.ends
				}
				e.breaks = func(_, path string) fault {
					if lose.Load() && strings.Contains(path, "/exec/") && strings.HasSuffix(path, "/json") {
						return faultLost
					}
					return ""
				}
			})
			res, err := r.send(r.action(row.action), row.anyway...)
			if res.Outcome != host.OutcomeUnknown || !strings.Contains(detailOf(err), `job "`+row.job+`" outcome unknown`) {
				t.Fatal(err, detailOf(err), res.Outcome)
			}
			if got := jobResources(res); !slices.Contains(got, row.job+":unknown") {
				t.Fatal(got)
			}
			if w := r.writes(); row.job == "save" && len(w) != 0 {
				t.Fatal("changed: ", w)
			}
		})
	}
}

// A service that does not run is passed over, and nothing is planned for it.
func TestBeforeStopOfWhatDoesNotRun(t *testing.T) {
	t.Parallel()
	r := canStopRig(t, aroundRecipe)
	log := r.traced(nil)
	r.set(func(e *upEngine) { e.find("app_game").status = "exited" })
	request := r.action(host.Down)
	if got := hooksAt(r.planOf(request), "beforeStop"); !slices.Equal(got, []string{"drain:web"}) {
		t.Fatal(got)
	}
	res, err := r.send(request)
	succeeded(t, res, err)
	if got := only(log.take(), "idle", "save", "drain"); !slices.Equal(got, []string{"drain"}) {
		t.Fatal(got)
	}
}

// StopAnyway has the job run and its failure recorded, and stops all the same.
func TestStopAnywayPassesOverBeforeStop(t *testing.T) {
	t.Parallel()
	fails := map[string]execEnds{"save": {code: 1, out: "disk full\n"}}
	r := canStopRig(t, aroundRecipe)
	r.traced(fails)
	res, err := r.send(r.action(host.Stop), "web")
	failedHook(t, res, err, `beforeStop job "save"`)
	if r.container("game").status != "running" {
		t.Fatal("stopped")
	}

	log := r.traced(fails)
	res, err = r.send(r.action(host.Stop), "game")
	succeeded(t, res, err)
	all := log.take()
	if got := only(all, "idle", "save", "drain"); !slices.Equal(got, []string{"save", "drain"}) {
		t.Fatal(all)
	}
	beforeAll(t, all, "save", "drain")
	if r.container("game").status != "exited" {
		t.Fatal(r.container("game").status)
	}
	if got := jobResources(res); !slices.Equal(got, []string{"drain:done", "save:failed"}) {
		t.Fatal(got)
	}
	if got := execSteps(res); !slices.Equal(got, []string{"drain:done", "save:failed"}) {
		t.Fatal(got)
	}
}

// Every start of a container has its afterStart jobs run, and a container that
// ran already and was left alone has not.
func TestAfterStartFollowsEveryStart(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, aroundRecipe, nil)
	r.timeout = unhurried
	log := r.traced(nil)
	started := func(say string, res host.Result, err error, want ...string) {
		t.Helper()
		succeeded(t, res, err)
		got := only(log.take(), "open", "warm")
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatal(say, ": ", got)
		}
	}
	res, err := r.send(r.request())
	started("created", res, err, "open", "warm")

	res, err = r.send(r.request())
	started("no change", res, err)
	res, err = r.send(r.action(host.Start))
	started("start of what runs", res, err)
	if got := jobResources(res); len(got) != 0 {
		t.Fatal(got)
	}

	r.set(func(e *upEngine) { e.find("app_game").status = "exited" })
	request := r.request()
	if got := hooksAt(r.planOf(request), "afterStart"); !slices.Equal(got, []string{"open:game"}) {
		t.Fatal(got)
	}
	res, err = r.send(request)
	started("an up that starts", res, err, "open")

	r.set(func(e *upEngine) { e.find("app_web").status = "exited" })
	res, err = r.send(r.action(host.Start))
	started("start", res, err, "warm")

	res, err = r.send(r.action(host.Restart, "game"))
	started("restart", res, err, "open")
}

// A save that stops a service runs beforeStop first and afterStart when it runs
// again, and a restore does both.
func TestHooksAroundASaveAndARestore(t *testing.T) {
	t.Parallel()
	recipe := strings.Replace(saveRecipe, `["api"] { image = "api:" + read("env:VERSION"); restart = "no";`,
		`["api"] { hooks { beforeStop { "save" }; afterStart { "open" } }; image = "api:" + read("env:VERSION"); restart = "no";`, 1) +
		`jobs { ["save"] { runIn = "api"; command { "save" } }; ["open"] { runIn = "api"; command { "open" } } }
`
	recipe = strings.Replace(recipe, `["web"] { image = "web"; restart = "no"; mounts { ["/data"] { volume = "one" } } }`,
		`["web"] { image = "web"; restart = "no" }`, 1)
	rig := func(t *testing.T, while string) *upRig {
		r := newUpRig(t, recipe, nil)
		r.timeout = unhurried
		maps.Copy(r.vars, map[string]string{"API_SAVE": "dump", "API_WHILE": while, "KEEP": "3", "PRIVILEGED": "no"})
		r.up()
		return r
	}
	t.Run("save, stopped", func(t *testing.T) {
		t.Parallel()
		r := rig(t, "stopped")
		log := r.traced(nil)
		request := r.saveRequest("api")
		plan := r.planOf(request)
		if !slices.Equal(hooksAt(plan, "beforeStop"), []string{"save:api"}) || !slices.Equal(hooksAt(plan, "afterStart"), []string{"open:api"}) {
			t.Fatalf("%+v", plan.Hooks)
		}
		res, err := r.send(request)
		succeeded(t, res, err)
		if got := log.take(); !slices.Equal(only(got, "save", "stop api", "start api", "open"), []string{"save", "stop api", "start api", "open"}) {
			t.Fatal(got)
		}
		if got := execSteps(res); !slices.Equal(got, []string{"open:done", "save:done"}) {
			t.Fatal(got)
		}
	})
	t.Run("save, stopped, that fails before", func(t *testing.T) {
		t.Parallel()
		r := rig(t, "stopped")
		r.traced(map[string]execEnds{"save": {code: 1}})
		res, err := r.send(r.saveRequest("api"))
		failedHook(t, res, err, `beforeStop job "save"`)
		// Only the probe of the tool's image came and went.
		if w := r.writes(); slices.ContainsFunc(w, func(w string) bool { return strings.HasSuffix(w, "/stop") }) || len(r.snapshots()) != 0 || r.container("api").status != "running" {
			t.Fatal("changed: ", w)
		}
	})
	t.Run("save, running", func(t *testing.T) {
		t.Parallel()
		r := rig(t, "running")
		log := r.traced(nil)
		res, err := r.send(r.saveRequest("api"))
		succeeded(t, res, err)
		if got := only(log.take(), "save", "open"); len(got) != 0 {
			t.Fatal(got)
		}
	})
	t.Run("restore", func(t *testing.T) {
		t.Parallel()
		r := rig(t, "stopped")
		r.traced(nil)
		res, err := r.send(r.saveRequest("api"))
		succeeded(t, res, err)
		saved := r.snapshots()[0]
		r.restore = map[string]string{"api": saved.ID}
		r.images = map[string]string{"api": saved.ImageID, "db": imageID("db:1"), "web": imageID("web")}
		log := r.traced(nil)
		res, err = r.send(r.request())
		succeeded(t, res, err)
		got := log.take()
		beforeAll(t, got, "save")
		if !slices.Equal(only(got, "save", "open"), []string{"save", "open"}) {
			t.Fatal(got)
		}
	})
}

// An afterStart job that fails leaves the update applied, also with rollback.
func TestAFailedAfterStart(t *testing.T) {
	t.Parallel()
	for name, rollback := range map[string]bool{"without rollback": false, "with rollback": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := canStopRig(t, aroundRecipe)
			r.traced(map[string]execEnds{"open": {code: 2, out: "doors stuck\n"}})
			r.rollback = rollback
			r.vars["VERSION"] = "2"
			res, err := r.send(r.request())
			failedHook(t, res, err, `service "game": afterStart job "open" failed: doors stuck`)
			if r.container("game").image != "game:2" || r.container("game").status != "running" {
				t.Fatal(r.container("game").image)
			}
		})
	}
	t.Run("restart", func(t *testing.T) {
		t.Parallel()
		r := canStopRig(t, aroundRecipe)
		r.traced(map[string]execEnds{"open": {code: 2}})
		res, err := r.send(r.action(host.Restart))
		failedHook(t, res, err, `afterStart job "open"`)
		if r.container("game").status != "running" {
			t.Fatal(r.container("game").status)
		}
	})
}

// Going back runs afterStart for what is put back and started, and beforeStop
// no second time. The update's own failure is what is told.
func TestGoingBackRunsAfterStart(t *testing.T) {
	t.Parallel()
	for name, ends := range map[string]map[string]execEnds{"hooks succeed": nil, "afterStart fails too": {"open": {code: 1}}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := canStopRig(t, aroundRecipe)
			log := r.traced(ends)
			r.rollback = true
			r.vars["VERSION"] = "2"
			r.set(func(e *upEngine) {
				e.ends = func(c *upContainer) *upEnd {
					if c.image == "web:2" {
						return &upEnd{code: 1}
					}
					return nil
				}
			})
			res, err := r.send(r.request())
			failure, ok := errors.AsType[*host.Error](err)
			if !ok || failure.Reason == host.ReasonJobFailed || res.Outcome != host.OutcomeFailed || r.container("game").image != "game:1" {
				t.Fatal(err, detailOf(err), res.Outcome, r.container("game").image)
			}
			all := log.take()
			if got := only(all, "save", "drain"); !slices.Equal(got, []string{"save", "drain"}) {
				t.Fatal(all)
			}
			// The last open is of the container that is back.
			back := 0
			for i, what := range all {
				if what == "start game" {
					back = i
				}
			}
			if !slices.Contains(all[back:], "open") {
				t.Fatal(all)
			}
		})
	}
}

// A job with an image runs in a container of its own, is a job's step, and
// stops the request when it fails.
func TestAnImageJobAroundAStop(t *testing.T) {
	t.Parallel()
	recipe := strings.Replace(aroundRecipe, `["save"] { runIn = "game"; command { "save" }; timeout = 1.s }`,
		`["save"] { image = "saver"; command { "save" } }`, 1)
	rig := func(t *testing.T, code int) (*upRig, *timeline) {
		r := canStopRig(t, recipe)
		log := r.traced(nil)
		r.set(func(e *upEngine) {
			e.started = func(c *upContainer) {
				if c.name == jobContainer("save") {
					log.add("save")
					c.end = &upEnd{code: code}
				}
			}
		})
		return r, log
	}
	t.Run("succeeds", func(t *testing.T) {
		t.Parallel()
		r, log := rig(t, 0)
		res, err := r.send(r.action(host.Restart, "game"))
		succeeded(t, res, err)
		beforeAll(t, log.take(), "save")
		if got := jobResources(res); !slices.Equal(got, []string{"open:done", "save:done"}) {
			t.Fatal(got)
		}
	})
	t.Run("fails", func(t *testing.T) {
		t.Parallel()
		r, _ := rig(t, 1)
		res, err := r.send(r.action(host.Restart, "game"))
		failedHook(t, res, err, `service "game": beforeStop job "save" exited 1`)
		if r.container("game").status != "running" || !slices.Equal(jobResources(res), []string{"save:failed"}) {
			t.Fatal(jobResources(res))
		}
	})
	t.Run("fails, stopped anyway", func(t *testing.T) {
		t.Parallel()
		r, log := rig(t, 1)
		res, err := r.send(r.action(host.Restart, "game"), "game")
		succeeded(t, res, err)
		if got := only(log.take(), "stop game", "open"); !slices.Equal(got, []string{"stop game", "open"}) {
			t.Fatal(got)
		}
		if got := jobResources(res); !slices.Equal(got, []string{"open:done", "save:failed"}) {
			t.Fatal(got)
		}
	})
	t.Run("has no known end", func(t *testing.T) {
		t.Parallel()
		r, _ := rig(t, 0)
		r.set(func(e *upEngine) {
			e.breaks = func(_, path string) fault {
				if strings.HasSuffix(path, "/wait") {
					return faultLost
				}
				return ""
			}
		})
		res, err := r.send(r.action(host.Restart, "game"), "game")
		if res.Outcome != host.OutcomeUnknown || r.container("game").status != "running" {
			t.Fatal(err, detailOf(err), res.Outcome, r.container("game").status)
		}
	})
}

// Naming the jobs of the hooks changes no container, and neither does changing
// them.
func TestHooksRecreateNothing(t *testing.T) {
	t.Parallel()
	without := `amends "../dill.pkl"
engine = "docker"
services {
  ["game"] { image = "game"; restart = "no" }
  ["web"] { image = "web"; restart = "no"; dependsOn { ["game"] {} } }
}
`
	r := canStopRig(t, without)
	before := r.containers()
	labels := maps.Clone(r.container("game").labels)
	jobs := `jobs { ["a"] { runIn = "game"; command { "a" } }; ["b"] { image = "saver"; command { "true" } } }
`
	for _, hooks := range []string{`beforeStop { "a"; "b" }; afterStart { "a" }`, `beforeStop { "a" }; afterStart { "b" }`} {
		r.write("app/main.pkl", strings.Replace(without, `restart = "no" }`, `restart = "no"; hooks { `+hooks+` } }`, 1)+jobs)
		log := r.traced(nil)
		request := r.request()
		for _, c := range r.planOf(request).Changes {
			if c.Resource.Kind == host.Container && c.Verb != host.VerbNone {
				t.Fatalf("%+v", c)
			}
		}
		res, err := r.send(request)
		succeeded(t, res, err)
		// An up starts what already runs too, which changes nothing.
		if ran := only(log.take(), "a", "b", "stop game", "stop web"); len(ran) != 0 || !slices.Equal(before, r.containers()) || !maps.Equal(labels, r.container("game").labels) {
			t.Fatal(ran, before, r.containers())
		}
	}
}

// A save whose service does not become healthy again is a save all the same,
// and its result says that afterStart did not run.
func TestASaveSaysThatAfterStartDidNotRun(t *testing.T) {
	t.Parallel()
	recipe := strings.Replace(saveRecipe, `["api"] { image = "api:" + read("env:VERSION"); restart = "no";`,
		`["api"] { hooks { afterStart { "open" } }; healthcheck { test { "true" } }; image = "api:" + read("env:VERSION"); restart = "no";`, 1) +
		`jobs { ["open"] { runIn = "api"; command { "open" } } }
`
	recipe = strings.Replace(recipe, `["web"] { image = "web"; restart = "no"; mounts { ["/data"] { volume = "one" } } }`,
		`["web"] { image = "web"; restart = "no" }`, 1)
	r := newUpRig(t, recipe, nil)
	r.timeout = unhurried
	maps.Copy(r.vars, map[string]string{"API_SAVE": "dump", "API_WHILE": "stopped", "KEEP": "3", "PRIVILEGED": "no"})
	health := "healthy"
	r.set(func(e *upEngine) { e.health = func(*upContainer) string { return health } })
	r.up()
	log := r.traced(nil)
	r.set(func(*upEngine) { health = "unhealthy" })
	res, err := r.send(r.saveRequest("api"))
	succeeded(t, res, err)
	if got := only(log.take(), "open"); len(got) != 0 {
		t.Fatal(got)
	}
	if len(r.snapshots()) != 1 {
		t.Fatal(r.snapshots())
	}
	i := slices.IndexFunc(res.Resources, func(item host.ResourceResult) bool { return item.Resource.Kind == host.Snapshot })
	if i < 0 || res.Resources[i].State != host.ResourceDone || !strings.Contains(res.Resources[i].Detail, "did not become healthy, so its afterStart jobs did not run") {
		t.Fatalf("%+v", res.Resources)
	}
}

// A service that is renamed is asked, and has its jobs, in the containers that
// are its by their labels.
func TestHooksOfARenamedService(t *testing.T) {
	t.Parallel()
	renamed := strings.Replace(aroundRecipe, `["game"] { image`, `["game"] { containerName = "app-game-2"; image`, 1)
	rig := func(t *testing.T, by map[string]execEnds) (*upRig, *[]string) {
		r := canStopRig(t, aroundRecipe)
		var in []string
		r.set(func(e *upEngine) {
			e.execs = func(c *upContainer, command []string) execEnds {
				in = append(in, command[0]+" in "+c.name)
				return by[command[0]]
			}
		})
		r.write("app/main.pkl", renamed)
		r.prune = true
		return r, &in
	}
	t.Run("asked in the old one", func(t *testing.T) {
		t.Parallel()
		r, _ := rig(t, map[string]execEnds{"idle": {code: 1, out: "busy\n"}})
		res, err := r.send(r.request())
		if got := notNow(t, res, err); !slices.Equal(got, []host.NotNow{{Service: "game", Job: "idle", Said: "busy"}}) {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("replaced", func(t *testing.T) {
		t.Parallel()
		r, in := rig(t, nil)
		request := r.request()
		if got := hooksAt(r.planOf(request), "beforeStop"); !slices.Equal(got, []string{"save:game"}) {
			t.Fatal(got)
		}
		res, err := r.send(request)
		succeeded(t, res, err)
		want := []string{"idle in app_game", "save in app_game", "open in app-game-2"}
		if got := only(*in, want...); !slices.Equal(got, want) {
			t.Fatal(*in)
		}
	})
}

// A command past its time limit has failed. Without StopAnyway the request ends
// with everything running, and with it the request goes on, to the other
// services' jobs too, whether the limit is the job's or the request's.
func TestABeforeStopPastItsLimit(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		request func(*upRig) host.Request
		ofJob   bool // a stop takes no limit of its own
	}{
		"stop":    {func(r *upRig) host.Request { return r.action(host.Stop) }, true},
		"restart": {func(r *upRig) host.Request { return r.action(host.Restart) }, false},
		"up":      {func(r *upRig) host.Request { r.vars["VERSION"] = "2"; return r.request() }, false},
	} {
		for limit, said := range map[string]string{"the job's": "no answer within 1s", "the request's": "no answer within 3s"} {
			if limit == "the request's" && row.ofJob {
				continue
			}
			for _, anyway := range [][]string{nil, {"game"}} {
				t.Run(fmt.Sprintf("%s, %s limit, anyway %v", name, limit, anyway), func(t *testing.T) {
					t.Parallel()
					recipe := aroundRecipe
					if limit == "the request's" {
						recipe = strings.Replace(recipe, "; timeout = 1.s", "", 1)
					}
					r := canStopRig(t, recipe)
					log := r.traced(map[string]execEnds{"save": {hang: true}})
					if limit == "the request's" {
						r.timeout = 3 * time.Second
					}
					res, err := r.send(row.request(r), anyway...)
					all := log.take()
					if anyway == nil {
						failedHook(t, res, err, `beforeStop job "save" failed: `+said)
						if w := r.writes(); len(w) != 0 || r.container("game").status != "running" {
							t.Fatal("changed: ", w)
						}
						return
					}
					succeeded(t, res, err)
					if !slices.Contains(all, "drain") {
						t.Fatal(all)
					}
					for _, want := range []string{"drain:done", "save:failed"} {
						if got := jobResources(res); !slices.Contains(got, want) {
							t.Fatal(got)
						}
					}
				})
			}
		}
	}
}

// An afterStart job past its time limit fails as any other does.
func TestAnAfterStartPastItsLimit(t *testing.T) {
	t.Parallel()
	r := canStopRig(t, strings.Replace(aroundRecipe, `command { "open" } }`, `command { "open" }; timeout = 1.s }`, 1))
	r.traced(map[string]execEnds{"open": {hang: true}})
	res, err := r.send(r.action(host.Restart))
	failedHook(t, res, err, `afterStart job "open" failed: no answer within 1s`)
	if got := jobResources(res); !slices.Contains(got, "open:failed") || r.container("game").status != "running" {
		t.Fatal(got)
	}
}

// A request canceled while a command runs ends as canceled, not as unknown.
func TestACanceledHook(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		job    string
		action host.Action
		anyway []string
	}{
		"beforeStop":         {"save", host.Stop, nil},
		"beforeStop, anyway": {"save", host.Stop, []string{"game"}},
		"afterStart":         {"open", host.Restart, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := canStopRig(t, aroundRecipe)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r.set(func(e *upEngine) {
				e.execs = func(_ *upContainer, command []string) execEnds {
					if command[0] != row.job {
						return execEnds{}
					}
					cancel()
					return execEnds{hang: true}
				}
			})
			request := r.action(row.action)
			plan := r.planOf(request)
			r.engine.arm(0, "")
			res, err := r.h.Apply(ctx, host.ApplyRequest{RequestID: newID(), Request: request, Digest: plan.Digest, StopAnyway: row.anyway}, nil)
			if res.Outcome != host.OutcomeCancelled {
				t.Fatal(err, detailOf(err), res.Outcome)
			}
			if got := jobResources(res); slices.Contains(got, row.job+":unknown") || slices.Contains(got, row.job+":done") {
				t.Fatal(got)
			}
			if w := r.writes(); row.job == "save" && len(w) != 0 {
				t.Fatal("changed: ", w)
			}
		})
	}
}
