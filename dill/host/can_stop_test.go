//go:build linux || darwin

package host_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

// game is asked by a command in it, web by a command in it, and plain by
// nobody.
const canStopRecipe = `amends "../dill.pkl"
engine = "docker"
services {
  ["game"] { image = "game:" + read("env:VERSION"); restart = "no"; environment { ["TOKEN"] = "synthetic-token-1234" }
    hooks { canStop { "idle" } } }
  ["web"] { image = "web:" + read("env:VERSION"); restart = "no"; hooks { canStop { "quiet" } } }
  ["plain"] { image = "plain:" + read("env:VERSION"); restart = "no" }
}
jobs {
  ["idle"] { runIn = "game"; command { "idle" } }
  ["quiet"] { runIn = "web"; command { "quiet" } }
}
`

func canStopRig(t *testing.T, recipe string) *upRig {
	t.Helper()
	r := newUpRig(t, recipe, nil)
	r.timeout = unhurried
	r.up()
	return r
}

// answer has each command, by its first word, end so from now on.
func (r *upRig) answer(by map[string]execEnds) {
	r.set(func(e *upEngine) {
		e.ran = nil
		e.execs = func(_ *upContainer, command []string) execEnds { return by[command[0]] }
	})
}

func (r *upRig) asked() []string {
	r.engine.mu.Lock()
	defer r.engine.mu.Unlock()
	return slices.Clone(r.engine.ran)
}

// hurried is recipe with one second for the job, for a test of what takes longer.
func hurried(recipe, job string) string {
	command := `command { "` + job + `" }`
	return strings.Replace(recipe, command, command+"; timeout = 1.s", 1)
}

// writes are the calls since arm(0, "") that change anything. A command run in
// a container is how it is asked.
func (r *upRig) writes() []string {
	r.engine.mu.Lock()
	defer r.engine.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(r.engine.log), func(call string) bool {
		return strings.HasPrefix(call, "GET ") || strings.HasPrefix(call, "HEAD ") || strings.Contains(call, "/exec")
	})
}

// send plans a request, sets the engine to count its calls and applies it.
func (r *upRig) send(request host.Request, anyway ...string) (host.Result, error) {
	r.t.Helper()
	plan := r.planOf(request)
	r.engine.arm(0, "")
	return r.applyJob(host.ApplyRequest{RequestID: newID(), Request: request, Digest: plan.Digest, StopAnyway: anyway})
}

// notNow is the refusal an Apply ended with.
func notNow(t *testing.T, res host.Result, err error) []host.NotNow {
	t.Helper()
	failure, ok := errors.AsType[*host.Error](err)
	if !ok || failure.Reason != host.ReasonNotNow || res.Outcome != host.OutcomeDeclined {
		t.Fatalf("%v %s, outcome %q", err, detailOf(err), res.Outcome)
	}
	return failure.NotNow
}

func succeeded(t *testing.T, res host.Result, err error) {
	t.Helper()
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, detailOf(err), res.Outcome)
	}
}

func askedOf(plan host.Plan) (out []string) {
	for _, a := range plan.Asks {
		out = append(out, a.Service+":"+strings.Join(a.Jobs, ","))
	}
	return out
}

var busy = map[string]execEnds{"idle": {code: 1, out: "starting\n3 players online\n\n"}}

// Every request that takes a service down asks it first, and a no changes
// nothing.
func TestANoChangesNothing(t *testing.T) {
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
			r := canStopRig(t, canStopRecipe)
			r.answer(busy)
			before := r.containers()
			asked := request(r)

			// Planning names who would be asked and asks nothing.
			plan := r.planOf(asked)
			if !slices.Contains(askedOf(plan), "game:idle") || len(r.asked()) != 0 {
				t.Fatal(askedOf(plan), r.asked())
			}
			if !slices.Equal(plan.AsksFirst, []string{"game", "web"}) {
				t.Fatal(plan.AsksFirst)
			}

			res, err := r.send(asked)
			got := notNow(t, res, err)
			want := []host.NotNow{{Service: "game", Job: "idle", Said: "3 players online"}}
			if !slices.Equal(got, want) {
				t.Fatalf("%+v", got)
			}
			if w := r.writes(); len(w) != 0 {
				t.Fatal("changed: ", w)
			}
			if after := r.containers(); !slices.Equal(before, after) || r.container("game").status != "running" {
				t.Fatal(before, after)
			}
			// Nothing is left that holds up the next request.
			r.answer(nil)
			res, err = r.send(asked)
			succeeded(t, res, err)
		})
	}
}

// StopAnyway skips the services it names and no others.
func TestStopAnyway(t *testing.T) {
	t.Parallel()
	r := canStopRig(t, canStopRecipe)
	both := map[string]execEnds{"idle": {code: 1, out: "a\n"}, "quiet": {code: 1, out: "b\n"}}
	r.answer(both)
	stop := r.action(host.Stop)

	res, err := r.send(stop)
	if got := notNow(t, res, err); len(got) != 2 || got[0].Service != "game" || got[1].Service != "web" {
		t.Fatalf("%+v", got)
	}

	r.answer(both)
	res, err = r.send(stop, "game")
	if got := notNow(t, res, err); len(got) != 1 || got[0].Service != "web" {
		t.Fatalf("%+v", got)
	}
	if !slices.Equal(r.asked(), []string{"app_web quiet"}) || len(r.writes()) != 0 {
		t.Fatal(r.asked(), r.writes())
	}

	r.answer(both)
	res, err = r.send(stop, "game", "web")
	succeeded(t, res, err)
	if len(r.asked()) != 0 || r.container("game").status != "exited" {
		t.Fatal(r.asked(), r.container("game").status)
	}
}

func TestStopAnywayIsBounded(t *testing.T) {
	t.Parallel()
	r := canStopRig(t, canStopRecipe)
	plan := r.planOf(r.action(host.Stop))
	for _, anyway := range [][]string{{"../game"}, {""}, slices.Repeat([]string{"game"}, 101)} {
		_, err := r.applyJob(host.ApplyRequest{RequestID: newID(), Request: r.action(host.Stop), Digest: plan.Digest, StopAnyway: anyway})
		if failure, ok := errors.AsType[*host.Error](err); !ok || failure.Reason != host.ReasonInvalidRequest {
			t.Fatal(anyway[0], err)
		}
	}
}

// What a check answers, and one that cannot answer.
func TestWhatIsMadeOfAnAnswer(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		ends   execEnds
		failed bool
		said   string
	}{
		"no output":         {ends: execEnds{code: 3}, said: "exit 3 with no output"},
		"cannot be run":     {ends: execEnds{code: 126, out: "permission denied\n"}, failed: true, said: "permission denied"},
		"not there":         {ends: execEnds{code: 127}, failed: true, said: "exit 127 with no output"},
		"too long":          {ends: execEnds{hang: true, out: "looking\n"}, failed: true, said: "no answer within 1s"},
		"a secret":          {ends: execEnds{code: 1, out: "busy with synthetic-token-1234\n"}, said: "busy with [redacted]"},
		"a split secret":    {ends: execEnds{code: 1, out: "busy with synthetic-\x00token-1234\n"}, said: "busy with [redacted]"},
		"long":              {ends: execEnds{code: 1, out: strings.Repeat("é", 500) + "\n"}, said: strings.Repeat("é", 200)},
		"binary":            {ends: execEnds{code: 1, out: "\x1b[31mred\x1b[0m\x07 \xff\xfe\u202eend\n"}, said: "[31mred[0m end"},
		"more than is read": {ends: execEnds{code: 1, out: strings.Repeat("filler\n", 30000) + "the end\n"}, said: "the end"},
		"one endless line":  {ends: execEnds{code: 1, out: strings.Repeat("x", 100<<10)}, said: "(a line too long to show)"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			recipe := canStopRecipe
			if row.ends.hang {
				recipe = hurried(recipe, "idle")
			}
			r := canStopRig(t, recipe)
			r.answer(map[string]execEnds{"idle": row.ends})
			res, err := r.send(r.action(host.Restart, "game"))
			got := notNow(t, res, err)
			if len(got) != 1 || got[0].CheckFailed != row.failed || got[0].Said != row.said {
				t.Fatalf("%+v", got)
			}
			if strings.Contains(detailOf(err), "synthetic-token") {
				t.Fatal(detailOf(err))
			}
			// The service is never stopped for a check.
			if w := r.writes(); len(w) != 0 || r.container("game").status != "running" {
				t.Fatal("changed: ", w)
			}
		})
	}
}

// A paused service cannot be asked, and one that does not run, or is between
// two crashes, is not.
func TestWhoCanBeAsked(t *testing.T) {
	t.Parallel()
	for status, want := range map[string]string{"paused": "the service is paused", "restarting": "", "exited": "", "created": "", "absent": ""} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			r := canStopRig(t, canStopRecipe)
			r.answer(busy)
			r.set(func(e *upEngine) {
				if status == "absent" {
					delete(e.containers, e.find("app_game").id)
				} else {
					e.find("app_game").status = status
				}
			})
			r.vars["VERSION"] = "2"
			res, err := r.send(r.request())
			if want == "" {
				succeeded(t, res, err)
				if slices.Contains(r.asked(), "app_game idle") {
					t.Fatal(r.asked())
				}
				return
			}
			got := notNow(t, res, err)
			if len(got) != 1 || got[0].Said != want || got[0].CheckFailed != (status == "paused") {
				t.Fatalf("%+v", got)
			}
			if status == "paused" && len(r.asked()) != 1 {
				t.Fatal("asked: ", r.asked()) // web alone
			}
		})
	}
}

// rm removes only what does not run, so it asks nobody.
func TestRemoveAsksNobody(t *testing.T) {
	t.Parallel()
	r := canStopRig(t, canStopRecipe)
	r.answer(busy)
	res, err := r.send(r.action(host.Remove, "game"))
	succeeded(t, res, err)
	if len(r.asked()) != 0 || r.container("game").status != "running" {
		t.Fatal(r.asked(), r.container("game").status)
	}
}

// A request that takes nothing down asks nobody.
func TestNobodyIsAskedWithoutAStop(t *testing.T) {
	t.Parallel()
	r := canStopRig(t, canStopRecipe)
	r.answer(busy)
	res, err := r.send(r.request())
	succeeded(t, res, err)
	if len(r.asked()) != 0 {
		t.Fatal(r.asked())
	}
}

// A repeated request ID says why it was declined.
func TestANoIsRepeated(t *testing.T) {
	t.Parallel()
	r := canStopRig(t, canStopRecipe)
	r.answer(busy)
	request := r.action(host.Stop)
	apply := host.ApplyRequest{RequestID: newID(), Request: request, Digest: r.planOf(request).Digest}
	res, err := r.applyJob(apply)
	notNow(t, res, err)
	res, err = r.applyJob(apply)
	notNow(t, res, err)
}

// Cancelling stops waiting and changes nothing.
func TestACanceledAskChangesNothing(t *testing.T) {
	t.Parallel()
	r := canStopRig(t, canStopRecipe)
	r.answer(map[string]execEnds{"idle": {hang: true}})
	request := r.action(host.Stop)
	apply := host.ApplyRequest{RequestID: newID(), Request: request, Digest: r.planOf(request).Digest}
	r.engine.arm(0, "")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	began := time.Now()
	res, err := r.h.Apply(ctx, apply, nil)
	if failure, ok := errors.AsType[*host.Error](err); !ok || failure.Reason != host.ReasonCancelled && failure.Reason != host.ReasonTimeout {
		t.Fatal(err, detailOf(err), res.Outcome)
	}
	if time.Since(began) > 20*time.Second || len(r.writes()) != 0 {
		t.Fatal(time.Since(began), r.writes())
	}
}

// A yes that has aged while images were pulled is asked for again, before the
// first change.
func TestAskedAgainBeforeTheFirstChange(t *testing.T) {
	t.Parallel()
	r := canStopRig(t, canStopRecipe)
	r.vars["VERSION"] = "2"
	times := 0
	r.set(func(e *upEngine) {
		e.ran = nil
		e.missing = map[string]bool{"game:2": true}
		e.pullTakes = 11 * time.Second
		e.execs = func(_ *upContainer, command []string) execEnds {
			if command[0] != "idle" {
				return execEnds{}
			}
			if times++; times == 1 {
				return execEnds{}
			}
			return execEnds{code: 1, out: "someone joined\n"}
		}
	})
	res, err := r.send(r.request())
	got := notNow(t, res, err)
	if len(got) != 1 || got[0].Said != "someone joined" || times != 2 {
		t.Fatal(got, times)
	}
	for _, call := range r.writes() {
		if !strings.HasSuffix(call, "/images/create") {
			t.Fatal("changed: ", r.writes())
		}
	}
}

// A job that several services name is asked once.
func TestASharedJobIsAskedOnce(t *testing.T) {
	t.Parallel()
	recipe := strings.Replace(canStopRecipe, `canStop { "quiet" }`, `canStop { "idle" }`, 1)
	r := canStopRig(t, strings.Replace(recipe, `["quiet"] { runIn = "web"; command { "quiet" } }`, "", 1))
	r.answer(nil)
	res, err := r.send(r.action(host.Stop))
	succeeded(t, res, err)
	if !slices.Equal(r.asked(), []string{"app_game idle"}) {
		t.Fatal(r.asked())
	}
}

// Neither going back after a failed update nor the removal of a service that
// the recipe no longer has asks anyone.
func TestNotAsked(t *testing.T) {
	t.Parallel()
	t.Run("a service the recipe no longer has", func(t *testing.T) {
		t.Parallel()
		r := canStopRig(t, canStopRecipe)
		r.answer(busy)
		r.prune = true
		r.write("app/main.pkl", `amends "../dill.pkl"
engine = "docker"; services { ["plain"] { image = "plain:" + read("env:VERSION"); restart = "no" } }`)
		res, err := r.send(r.request())
		succeeded(t, res, err)
		if len(r.asked()) != 0 || r.container("game").id != "" {
			t.Fatal(r.asked())
		}
	})
	t.Run("a take-over", func(t *testing.T) {
		t.Parallel()
		r := newUpRig(t, canStopRecipe, nil)
		r.timeout = unhurried
		const old = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		r.engine.containers[old] = &upContainer{id: old, name: "app_game", image: "game:1", imageID: imageID("game:1"), status: "running",
			labels: map[string]string{"com.docker.compose.project": "app", "com.docker.compose.service": "game"}}
		r.answer(busy)
		request := r.request()
		request.TakeOver = []string{old}
		res, err := r.send(request)
		succeeded(t, res, err)
		if slices.Contains(r.asked(), "app_game idle") {
			t.Fatal(r.asked())
		}
	})
	t.Run("going back", func(t *testing.T) {
		t.Parallel()
		r := canStopRig(t, canStopRecipe)
		r.answer(nil)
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
		if err == nil || r.container("game").image != "game:1" {
			t.Fatal(err, res.Outcome, r.container("game").image)
		}
		got := r.asked()
		slices.Sort(got)
		if !slices.Equal(got, []string{"app_game idle", "app_web quiet"}) {
			t.Fatal(got)
		}
	})
}

// Replacing or restarting a service takes what shares its network with it, so
// that one is asked too, and a no of it leaves both.
func TestWhatSharesANetworkIsAsked(t *testing.T) {
	t.Parallel()
	const shared = `amends "../dill.pkl"
engine = "docker"
services {
  ["vpn"] { image = "vpn:" + read("env:VERSION"); restart = "no"; hooks { canStop { "tunnel" } } }
  ["app"] { image = "app"; restart = "no"; network { service = "vpn" }; hooks { canStop { "idle" } } }
}
jobs {
  ["tunnel"] { runIn = "vpn"; command { "tunnel" } }
  ["idle"] { runIn = "app"; command { "idle" } }
}
`
	for name, request := range map[string]func(*upRig) host.Request{
		"up that replaces": func(r *upRig) host.Request { r.vars["VERSION"] = "2"; return r.request() },
		"restart":          func(r *upRig) host.Request { return r.action(host.Restart, "vpn") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := canStopRig(t, shared)
			r.answer(busy)
			before := r.containers()
			asked := request(r)
			if got := askedOf(r.planOf(asked)); !slices.Equal(got, []string{"app:idle", "vpn:tunnel"}) {
				t.Fatal(got)
			}

			res, err := r.send(asked)
			got := notNow(t, res, err)
			if !slices.Equal(got, []host.NotNow{{Service: "app", Job: "idle", Said: "3 players online"}}) {
				t.Fatalf("%+v", got)
			}
			if w := r.writes(); len(w) != 0 || !slices.Equal(before, r.containers()) {
				t.Fatal("changed: ", w)
			}

			r.answer(nil)
			res, err = r.send(asked)
			succeeded(t, res, err)
			ran := r.asked()
			slices.Sort(ran)
			if !slices.Equal(ran, []string{"app_app idle", "app_vpn tunnel"}) {
				t.Fatal(ran)
			}
		})
	}
}

// A job with an image runs in a container of its own, which does not stay.
func TestAnImageJobIsAsked(t *testing.T) {
	t.Parallel()
	recipe := strings.Replace(canStopRecipe, `["idle"] { runIn = "game"; command { "idle" } }`,
		`["idle"] { image = "asker"; command { "idle" } }`, 1)
	for name, row := range map[string]struct {
		code   int
		hang   bool
		failed bool
		said   string
	}{
		"yes":      {},
		"no":       {code: 1, said: "3 players online"},
		"not run":  {code: 127, failed: true, said: "3 players online"},
		"too long": {hang: true, failed: true, said: "no answer within 1s"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			recipe := recipe
			if row.hang {
				recipe = hurried(recipe, "idle")
			}
			r := canStopRig(t, recipe)
			r.answer(nil)
			r.set(func(e *upEngine) {
				e.logs = "3 players online\n"
				e.started = func(c *upContainer) {
					if c.name == jobContainer("idle") && !row.hang {
						c.end = &upEnd{code: row.code}
					}
				}
				e.hangs = func(c *upContainer) bool { return row.hang && c.name == jobContainer("idle") }
			})
			before := r.containers()
			res, err := r.send(r.action(host.Restart, "game"))
			if row.code == 0 && !row.hang {
				succeeded(t, res, err)
			} else {
				got := notNow(t, res, err)
				want := []host.NotNow{{Service: "game", Job: "idle", CheckFailed: row.failed, Said: row.said}}
				if !slices.Equal(got, want) {
					t.Fatalf("%+v", got)
				}
				if !slices.Equal(before, r.containers()) || r.container("game").status != "running" {
					t.Fatal(before, r.containers())
				}
			}
			if c := r.job("idle"); c.id != "" {
				t.Fatal("left: ", c.status)
			}
		})
	}
}

// Naming the jobs of canStop changes no container.
func TestCanStopRecreatesNothing(t *testing.T) {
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
	with := strings.Replace(without, `restart = "no" }`, `restart = "no"; hooks { canStop { "idle"; "other" } } }`, 1)
	r.write("app/main.pkl", with+`jobs { ["idle"] { runIn = "game"; command { "idle" } }; ["other"] { image = "asker"; command { "true" } } }
`)
	r.answer(busy)
	plan := r.planOf(r.request())
	for _, c := range plan.Changes {
		if c.Resource.Kind == host.Container && c.Verb != host.VerbNone {
			t.Fatalf("%+v", plan.Changes)
		}
	}
	res, err := r.send(r.request())
	succeeded(t, res, err)
	if len(r.asked()) != 0 || !slices.Equal(before, r.containers()) || !maps.Equal(labels, r.container("game").labels) {
		t.Fatal(r.asked(), before, r.containers())
	}
}

// A save with the app stopped asks it, and a restore asks it and what it halts
// with it.
func TestANoStopsNoSaveAndNoRestore(t *testing.T) {
	t.Parallel()
	recipe := strings.Replace(saveRecipe, `["api"] { image = "api:" + read("env:VERSION"); restart = "no";`,
		`["front"] { image = "front"; restart = "no"; dependsOn { ["api"] {} }; hooks { canStop { "quiet" } } }
["api"] { hooks { canStop { "idle" } }; image = "api:" + read("env:VERSION"); restart = "no";`, 1) +
		`jobs { ["idle"] { runIn = "api"; command { "idle" } }; ["quiet"] { runIn = "front"; command { "quiet" } } }
`
	// A restore is refused while another container keeps the volume.
	recipe = strings.Replace(recipe, `["web"] { image = "web"; restart = "no"; mounts { ["/data"] { volume = "one" } } }`,
		`["web"] { image = "web"; restart = "no" }`, 1)
	rig := func(t *testing.T, while string) *upRig {
		r := newUpRig(t, recipe, nil)
		r.timeout = unhurried
		maps.Copy(r.vars, map[string]string{"API_SAVE": "dump", "API_WHILE": while, "KEEP": "3", "PRIVILEGED": "no"})
		r.up()
		return r
	}
	both := map[string]execEnds{"idle": {code: 1, out: "a\n"}, "quiet": {code: 1, out: "b\n"}}
	refused := func(t *testing.T, r *upRig, request host.Request) {
		t.Helper()
		before := r.containers()
		res, err := r.send(request)
		var services []string
		for _, n := range notNow(t, res, err) {
			services = append(services, n.Service)
		}
		if !slices.Contains(services, "api") || len(r.writes()) != 0 || !slices.Equal(before, r.containers()) || r.container("api").status != "running" {
			t.Fatal(services, r.writes())
		}
	}
	t.Run("save, stopped", func(t *testing.T) {
		t.Parallel()
		r := rig(t, "stopped")
		r.answer(both)
		refused(t, r, r.saveRequest("api"))
	})
	t.Run("save, running", func(t *testing.T) {
		t.Parallel()
		r := rig(t, "running")
		r.answer(both)
		res, err := r.send(r.saveRequest("api"))
		succeeded(t, res, err)
		if len(r.asked()) != 0 {
			t.Fatal(r.asked())
		}
	})
	t.Run("restore", func(t *testing.T) {
		t.Parallel()
		r := rig(t, "stopped")
		r.answer(nil)
		res, err := r.send(r.saveRequest("api"))
		succeeded(t, res, err)
		saved := r.snapshots()[0]
		r.restore = map[string]string{"api": saved.ID}
		r.images = map[string]string{"api": saved.ImageID, "db": imageID("db:1"), "web": imageID("web"), "front": imageID("front")}
		r.answer(both)
		refused(t, r, r.request())
		if got := r.asked(); !slices.Contains(got, "app_front quiet") {
			t.Fatal("the halted dependent was not asked: ", got)
		}
	})
}
