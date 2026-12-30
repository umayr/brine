//go:build linux || darwin

package host_test

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// report needs db, shares a volume with writer and reader, and binds a folder of
// the host and a shipped one.
const inWayRecipe = `amends "../dill.pkl"
engine = "docker"
volumes { ["data"] {} }
jobs {
  ["report"] { image = "busybox"; command { "true" }; dependsOn { "db" }
    when (read("env:HOOK") == "") { trigger = "manual" }
    mounts {
      ["/data"] { volume = "data"; readOnly = read("env:JOB_RO") == "yes" }
      ["/host"] { bind = "/srv/made-up/in/job" }
      ["/conf"] { bind = "./conf"; readOnly = true }
    } }
  ["aside"] { image = "busybox"; command { "true" } }
}
services {
  ["db"] { image = "busybox:" + read("env:DB"); healthcheck { test { "true" } } }
  ["writer"] { image = "busybox:" + read("env:WRITER"); restart = "no"; mounts { ["/data"] { volume = "data" } } }
  ["reader"] { image = "busybox:" + read("env:READER"); restart = "no"; mounts { ["/data"] { volume = "data"; readOnly = true } } }
  ["folder"] { image = "busybox:" + read("env:FOLDER_V"); restart = "no"; mounts { ["/host"] { bind = read("env:FOLDER") } } }
  ["config"] { image = "busybox"; restart = "no"; mounts { ["/conf"] { bind = "./conf"; readOnly = true } } }
  ["other"] { image = "busybox:" + read("env:OTHER"); restart = "no"; mounts { ["/conf"] { bind = "./conf-2"; readOnly = true } }
    when (read("env:HOOK") != "") { hooks { beforeUp { [read("env:HOOK")] {} } } } }
  when (read("env:NEW") == "yes") { ["new"] { image = "busybox"; restart = "no"; mounts { ["/data"] { volume = "data" } } } }
}
`

// hangReport keeps report's containers running until they are stopped.
func (r *upRig) hangReport() {
	r.set(func(e *upEngine) {
		e.hangs = func(c *upContainer) bool { return c.name == jobContainer("report") }
	})
}

// about names what of a request a run is in the way of.
func about(run host.PlanRun) []string {
	var out []string
	for _, r := range run.About {
		name := cmp.Or(r.Service, r.Name)
		if r.Kind == host.File {
			name = r.Name
		}
		out = append(out, string(r.Kind)+" "+name)
	}
	slices.Sort(out)
	return out
}

func (r *upRig) planOf(request host.Request) host.Plan {
	r.t.Helper()
	plan, err := r.h.Plan(context.Background(), request)
	if err != nil {
		r.t.Fatal("plan: ", err, detailOf(err))
	}
	return plan
}

func (r *upRig) action(action host.Action, services ...string) host.Request {
	request := r.request()
	request.Action, request.Services, request.Recipe.ShipBinds = action, services, false
	switch action {
	case host.Stop, host.Down, host.Remove, host.Teardown:
		request.Timeout = 0 // they take none
	}
	return request
}

func TestWhatARunIsInTheWayOf(t *testing.T) {
	t.Parallel()
	type vars = map[string]string
	for name, row := range map[string]struct {
		was, then vars
		files     map[string]string
		engine    func(*upRig)
		request   func(*upRig) host.Request
		want      []string
	}{
		"nothing changes":                    {},
		"a service it needs":                 {then: vars{"DB": "2"}, want: []string{"container db"}},
		"another service":                    {then: vars{"OTHER": "2"}},
		"a new service on its volume":        {then: vars{"NEW": "yes"}},
		"a writer of the volume it reads":    {was: vars{"JOB_RO": "yes"}, then: vars{"WRITER": "2"}, want: []string{"container writer"}},
		"a reader of the volume it reads":    {was: vars{"JOB_RO": "yes"}, then: vars{"READER": "2"}},
		"a reader of the volume it writes":   {then: vars{"READER": "2"}, want: []string{"container reader"}},
		"a folder around the one it binds":   {was: vars{"FOLDER": "/srv/made-up/in"}, then: vars{"FOLDER_V": "2"}, want: []string{"container folder"}},
		"a folder inside the one it binds":   {was: vars{"FOLDER": "/srv/made-up/in/job/deeper"}, then: vars{"FOLDER_V": "2"}, want: []string{"container folder"}},
		"a sibling folder of the same start": {was: vars{"FOLDER": "/srv/made-up/in/job-2"}, then: vars{"FOLDER_V": "2"}},
		"a shipped file it binds":            {files: map[string]string{"app/conf/a": "two"}, want: []string{"file app/conf/a"}},
		"a shipped file beside it":           {files: map[string]string{"app/conf-2/a": "two"}},
		"its job in a hook":                  {was: vars{"HOOK": "report"}, then: vars{"OTHER": "2"}, want: []string{"job report"}},
		"another job in a hook":              {was: vars{"HOOK": "aside"}, then: vars{"OTHER": "2"}},
		"a restart of a writer":              {request: func(r *upRig) host.Request { return r.action(host.Restart, "writer") }, want: []string{"container writer"}},
		"a restart of a stopped writer": {engine: func(r *upRig) { r.set(func(e *upEngine) { e.find("app_writer").status = "exited" }) },
			request: func(r *upRig) host.Request { return r.action(host.Restart, "writer") }},
		"a start of a stopped writer": {engine: func(r *upRig) { r.set(func(e *upEngine) { e.find("app_writer").status = "exited" }) },
			request: func(r *upRig) host.Request { return r.action(host.Start, "writer") }},
		"a stop of a writer":                        {request: func(r *upRig) host.Request { return r.action(host.Stop, "writer") }, want: []string{"container writer"}},
		"a stop of a reader of the volume it reads": {was: vars{"JOB_RO": "yes"}, request: func(r *upRig) host.Request { return r.action(host.Stop, "reader") }},
		"a job whose container is gone": {then: vars{"DB": "2"}, engine: func(r *upRig) {
			r.set(func(e *upEngine) { delete(e.containers, e.find(jobContainer("report")).id) })
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newUpRig(t, inWayRecipe, map[string]string{"app/conf/a": "one", "app/conf-2/a": "one"})
			r.timeout = unhurried
			maps.Copy(r.vars, vars{"DB": "1", "WRITER": "1", "READER": "1", "FOLDER_V": "1", "OTHER": "1",
				"FOLDER": "/srv/made-up/aside", "JOB_RO": "no", "NEW": "no", "HOOK": ""})
			maps.Copy(r.vars, row.was)
			r.set(func(e *upEngine) { e.health = func(*upContainer) string { return "healthy" } })
			r.up()
			r.hangReport()
			id := r.startJob()
			maps.Copy(r.vars, row.then)
			for path, body := range row.files {
				r.write(path, body)
			}
			if row.engine != nil {
				row.engine(r)
			}
			request := r.request()
			if row.request != nil {
				request = row.request(r)
			}
			plan := r.planOf(request)
			if row.want == nil {
				if len(plan.Runs) != 0 {
					t.Fatalf("in the way: %+v", plan.Runs)
				}
				return
			}
			if len(plan.Runs) != 1 || plan.Runs[0].Run != id || !slices.Equal(about(plan.Runs[0]), row.want) {
				t.Fatalf("%+v, want %v", plan.Runs, row.want)
			}
		})
	}
}

// job mounts the volume of api, which a save stops or leaves running.
const inWaySaveRecipe = `amends "../dill.pkl"
engine = "docker"; volumes { ["one"] {}; ["copies"] {} }
jobs { ["report"] { image = "busybox"; command { "true" }; trigger = "manual"; mounts { ["/data"] { volume = "one"; readOnly = true } } } }
services {
["api"] { image = "api"; restart = "no"
  mounts { ["/data"] { volume = "one" } }
  snapshot { image = "tool"; save { "dump" }; restore { "load" }; remove { "forget" }
    saveWhile = read("env:API_WHILE")
    keep { count = 3 }
    mounts { ["/data"] { volume = "one" }; ["/copies"] { volume = "copies" } } } }
}
`

// A save is in the way for the services it stops, and a restore for the one it
// puts data back into.
func TestARunInTheWayOfASaveOrARestore(t *testing.T) {
	t.Parallel()
	for _, while := range []string{"running", "stopped"} {
		t.Run(while, func(t *testing.T) {
			t.Parallel()
			r := newUpRig(t, inWaySaveRecipe, nil)
			r.timeout = unhurried
			r.vars["API_WHILE"] = while
			r.up()
			r.hangReport()
			saved, err := r.save()
			if err != nil {
				t.Fatal(err, detailOf(err), saved)
			}
			r.startJob()
			plan := r.savePlan(r.saveRequest())
			if while == "running" {
				if len(plan.Runs) != 0 {
					t.Fatalf("in the way: %+v", plan.Runs)
				}
			} else if len(plan.Runs) != 1 || !slices.Equal(about(plan.Runs[0]), []string{"container api"}) {
				t.Fatalf("%+v", plan.Runs)
			}

			records := r.snapshots()
			r.restore = map[string]string{"api": records[0].ID}
			r.images = map[string]string{"api": records[0].ImageID}
			plan = r.planOf(r.request())
			if len(plan.Runs) != 1 || !slices.Equal(about(plan.Runs[0]), []string{"container api"}) {
				t.Fatalf("%+v", plan.Runs)
			}
		})
	}
}
