//go:build linux || darwin

package host_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// saveRecipe has two services with a snapshot block, and one without that
// mounts the data of the first.
const saveRecipe = `amends "../dill.pkl"
engine = "docker"; volumes { ["one"] {}; ["two"] {}; ["copies"] {} }; services {
["api"] { image = "api:" + read("env:VERSION"); restart = "no"; privileged = read("env:PRIVILEGED") == "yes"
  mounts { ["/data"] { volume = "one" } }
  snapshot { image = "tool"; save { read("env:API_SAVE") }; restore { "load" }; remove { "forget" }
    saveWhile = if (read("env:API_WHILE") == "running") "running" else "stopped"
    keep { count = read("env:KEEP").toInt() }
    mounts { ["/data"] { volume = "one" }; ["/copies"] { volume = "copies" } } } }
["db"] { image = "db:" + read("env:VERSION"); restart = "no"
  mounts { ["/data"] { volume = "two" } }
  snapshot { image = "tool"; save { "dump" }; restore { "load" }; remove { "forget" }
    keep { count = read("env:KEEP").toInt() }
    mounts { ["/data"] { volume = "two" }; ["/copies"] { volume = "copies" } } } }
["web"] { image = "web"; restart = "no"; mounts { ["/data"] { volume = "one" } } }
}
`

// saveRig is an upRig of saveRecipe that is up.
func saveRig(t *testing.T) *upRig {
	t.Helper()
	r := newUpRig(t, saveRecipe, nil)
	maps.Copy(r.vars, map[string]string{"API_SAVE": "dump", "API_WHILE": "stopped", "KEEP": "3", "PRIVILEGED": "no"})
	return r
}

func upSaveRig(t *testing.T) *upRig {
	t.Helper()
	r := saveRig(t)
	r.up()
	return r
}

func (r *upRig) saveRequest(services ...string) host.Request {
	return host.Request{Action: host.Save, Stack: "app", Services: services,
		Recipe: &host.Recipe{Root: r.root, Entrypoint: "app/main.pkl", BindRoot: r.bindRoot, Variables: maps.Clone(r.vars)}}
}

func (r *upRig) savePlan(request host.Request) host.Plan {
	r.t.Helper()
	plan, err := r.h.Plan(context.Background(), request)
	if err != nil {
		r.t.Fatal("plan: ", err, detailOf(err))
	}
	return plan
}

func (r *upRig) applySave(ctx context.Context, request host.Request, plan host.Plan) (host.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	return r.h.Apply(ctx, host.ApplyRequest{RequestID: newID(), Request: request, Digest: plan.Digest}, nil)
}

// save plans a save of the whole stack and applies it.
func (r *upRig) save() (host.Result, error) {
	r.t.Helper()
	request := r.saveRequest()
	return r.applySave(context.Background(), request, r.savePlan(request))
}

// helperOf is the service whose snapshot container this is, or "".
func helperOf(c *upContainer) string {
	for _, service := range []string{"api", "db"} {
		if c != nil && c.name == orchestrator.SnapshotContainerName("app", service) {
			return service
		}
	}
	return ""
}

// called is what a request of the engine does, as "stop api" or "run db", or
// "". e.mu is held.
func (e *upEngine) called(method, path string) string {
	part := strings.Split(strings.Trim(path, "/"), "/")
	if method == "POST" && part[len(part)-1] == "create" && slices.Contains(part, "images") {
		return "pull"
	}
	i := slices.Index(part, "containers")
	if i < 0 || len(part) != i+3 {
		return ""
	}
	c, verb := e.find(part[i+1]), part[i+2]
	switch {
	case c == nil || verb != "start" && verb != "stop" && verb != "wait":
		return ""
	case helperOf(c) != "":
		if verb == "start" {
			return "run " + helperOf(c)
		}
		return ""
	case strings.HasPrefix(c.name, "app_"):
		return verb + " " + strings.TrimPrefix(c.name, "app_")
	}
	return ""
}

// watch records the stops, saves and starts from now on. then, if set, is told
// of each before the engine serves it.
func (r *upRig) watch(then func(string)) func() []string {
	var events []string
	r.engine.arm(0, "")
	r.engine.arrives = func(method, path string) {
		r.engine.mu.Lock()
		event := r.engine.called(method, path)
		if event != "" {
			events = append(events, event)
		}
		r.engine.mu.Unlock()
		if event != "" && then != nil {
			then(event)
		}
	}
	return func() []string {
		r.engine.mu.Lock()
		defer r.engine.mu.Unlock()
		return slices.Clone(events)
	}
}

func (r *upRig) snapshots() []host.SnapshotRecord {
	r.t.Helper()
	records, err := r.h.Snapshots(context.Background(), "app")
	if err != nil {
		r.t.Fatal(err)
	}
	return records
}

// states are the snapshots of a service, newest first, as "kind state".
func (r *upRig) states(service string) []string {
	var out []string
	for _, record := range r.snapshots() {
		if record.Service == service {
			out = append(out, string(record.Kind)+" "+string(record.State))
		}
	}
	return out
}

func resource(t *testing.T, res host.Result, kind host.ResourceKind, service string) host.ResourceResult {
	t.Helper()
	i := slices.IndexFunc(res.Resources, func(r host.ResourceResult) bool { return r.Resource.Kind == kind && r.Resource.Service == service })
	if i < 0 {
		t.Fatalf("no %s of %s: %+v", kind, service, res.Resources)
	}
	return res.Resources[i]
}

func wantEvents(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("events %v, want %v", got, want)
	}
}

// Each service is stopped, saved and started before the next one is stopped,
// with the image its container has, and no service is created or pulled.
func TestSaveTakesOneServiceAtATime(t *testing.T) {
	t.Parallel()
	r := upSaveRig(t)
	api, db := r.container("api"), r.container("db")
	// The recipe has moved on. Its images are not there.
	r.vars["VERSION"] = "2"
	r.engine.missing = map[string]bool{"api:2": true, "db:2": true, "tool": true}
	request := r.saveRequest()
	plan := r.savePlan(request)
	if len(plan.Snapshots) != 2 || len(plan.Changes) != 2 || plan.Changes[0].Verb != host.VerbRestart {
		t.Fatalf("plan: %+v %+v", plan.Snapshots, plan.Changes)
	}
	step := plan.Snapshots[0]
	if step.Service != "api" || step.Action != host.SnapshotSave || step.Kind != host.SnapshotScheduled || step.WhileRunning ||
		!slices.Equal(step.SharedWith, []string{"app_web"}) {
		t.Errorf("step: %+v", step)
	}
	events := r.watch(nil)
	res, err := r.applySave(context.Background(), request, plan)
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, detailOf(err), res)
	}
	// The block's own image is pulled before anything is stopped.
	wantEvents(t, events(), "pull", "stop api", "run api", "start api", "stop db", "run db", "start db")
	if now := r.container("api"); now.id != api.id || now.status != "running" || r.container("db").id != db.id {
		t.Error("a service was replaced or is not running")
	}
	for _, record := range r.snapshots() {
		if record.Kind != host.SnapshotScheduled || record.State != host.SnapshotSaved || record.ImageID != imageID(record.Service+":1") {
			t.Errorf("record: %+v", record)
		}
	}
	if len(r.snapshots()) != 2 {
		t.Error(r.snapshots())
	}
	for _, service := range []string{"api", "db"} {
		if got := resource(t, res, host.Snapshot, service); got.State != host.ResourceDone || !got.Stopped {
			t.Errorf("snapshot of %s: %+v", service, got)
		}
		if got := resource(t, res, host.Container, service); got.State != host.ResourceDone || got.Verb != host.VerbRestart {
			t.Errorf("container of %s: %+v", service, got)
		}
	}
}

func TestSaveOfNamedServices(t *testing.T) {
	t.Parallel()
	r := upSaveRig(t)
	events := r.watch(nil)
	request := r.saveRequest("db")
	res, err := r.applySave(context.Background(), request, r.savePlan(request))
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, detailOf(err), res)
	}
	wantEvents(t, events(), "stop db", "run db", "start db")
}

func TestSaveGoesOnAfterAFailedSave(t *testing.T) {
	t.Parallel()
	r := upSaveRig(t)
	r.vars["API_SAVE"] = "false" // the fake's command that exits 1
	events := r.watch(nil)
	res, err := r.save()
	if err == nil || res.Outcome != host.OutcomeFailed || res.Reason != host.ReasonSnapshotFailed {
		t.Fatal(err, res)
	}
	wantEvents(t, events(), "stop api", "run api", "start api", "stop db", "run db", "start db")
	if got := resource(t, res, host.Snapshot, "api"); got.State != host.ResourceFailed || !got.Restarted || !got.Stopped {
		t.Errorf("api: %+v", got)
	}
	if got := resource(t, res, host.Snapshot, "db"); got.State != host.ResourceDone {
		t.Errorf("db: %+v", got)
	}
	if got := r.states("api"); !slices.Equal(got, []string{"scheduled failed"}) {
		t.Error(got)
	}
	if got := r.states("db"); !slices.Equal(got, []string{"scheduled saved"}) {
		t.Error(got)
	}
	if detail := detailOf(err); !strings.Contains(detail, "exited 1") {
		t.Error(detail)
	}
}

// A save whose end is not known leaves the request unknown, and nothing more
// starts. Its service is started again only when its command has stopped.
func TestSaveWithAnUnknownEnd(t *testing.T) {
	t.Parallel()
	for name, writing := range map[string]bool{"stopped": false, "may still write": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := upSaveRig(t)
			lost := false
			r.engine.refuse = func(method, path string) bool {
				part := strings.Split(strings.Trim(path, "/"), "/")
				if len(part) < 4 || part[1] != "containers" || helperOf(r.engine.find(part[2])) != "api" {
					return false
				}
				if part[3] == "wait" {
					lost = true
					return true
				}
				// Then nothing says whether it stopped.
				return writing && lost && method == "GET" && part[3] == "json"
			}
			events := r.watch(nil)
			res, err := r.save()
			if err == nil || res.Outcome != host.OutcomeUnknown || res.Reason != host.ReasonSnapshotFailed {
				t.Fatal(err, res)
			}
			want := []string{"stop api", "run api", "start api"}
			status := "running"
			if writing {
				want, status = want[:2], "exited"
			}
			wantEvents(t, events(), want...)
			if got := r.container("api").status; got != status {
				t.Error("api is", got)
			}
			if got := r.container("db").status; got != "running" {
				t.Error("db is", got)
			}
			if got := resource(t, res, host.Snapshot, "api"); got.State != host.ResourceUnknown || got.Stopped == writing {
				t.Errorf("api: %+v", got)
			}
			if got := resource(t, res, host.Snapshot, "db"); got.State != host.ResourceNotAttempted {
				t.Errorf("db: %+v", got)
			}
			r.engine.refuse = nil
			request := r.saveRequest()
			if _, err := r.applySave(context.Background(), request, r.savePlan(request)); err == nil {
				t.Error("the stack was not blocked")
			} else if reason, _ := reasonDetail(t, err); reason != host.ReasonStackBlocked {
				t.Error(reason)
			}
		})
	}
}

// A cancel does not end the save at hand, and nothing starts after it.
func TestSaveCancelled(t *testing.T) {
	t.Parallel()
	r := upSaveRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request := r.saveRequest()
	plan := r.savePlan(request)
	events := r.watch(func(event string) {
		if event == "run api" {
			cancel()
		}
	})
	res, err := r.applySave(ctx, request, plan)
	if err == nil || res.Outcome != host.OutcomeCancelled {
		t.Fatal(err, detailOf(err), res)
	}
	wantEvents(t, events(), "stop api", "run api", "start api")
	if got := r.states("api"); !slices.Equal(got, []string{"scheduled saved"}) {
		t.Error(got)
	}
	if r.container("api").status != "running" || r.container("db").status != "running" || len(r.states("db")) != 0 {
		t.Error("not left as it should be", r.states("db"))
	}
	if got := resource(t, res, host.Container, "db"); got.State != host.ResourceNotAttempted {
		t.Errorf("db: %+v", got)
	}
}

func TestSaveOfAServiceThatDoesNotStartAgain(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		arrange func(*upRig)
		starts  int // how often it is tried
	}{
		"the engine refuses": {starts: 3, arrange: func(r *upRig) {
			id := r.container("api").id
			r.engine.refuse = func(method, path string) bool { return method == "POST" && strings.HasSuffix(path, id+"/start") }
		}},
		"it exits at once": {starts: 1, arrange: func(r *upRig) {
			r.engine.ends = func(c *upContainer) *upEnd {
				if c.name == "app_api" {
					return &upEnd{code: 1}
				}
				return nil
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := upSaveRig(t)
			test.arrange(r)
			events := r.watch(nil)
			res, err := r.save()
			if err == nil || res.Outcome != host.OutcomeFailed {
				t.Fatal(err, res)
			}
			wantEvents(t, events(), append([]string{"stop api", "run api"}, slices.Repeat([]string{"start api"}, test.starts)...)...)
			if got := resource(t, res, host.Container, "api"); got.State != host.ResourceFailed || !strings.Contains(got.Detail, "not running again") {
				t.Errorf("api: %+v", got)
			}
			// Its data was saved all the same.
			if got := resource(t, res, host.Snapshot, "api"); got.State != host.ResourceDone {
				t.Errorf("api: %+v", got)
			}
			if r.container("db").status != "running" || len(r.states("db")) != 0 {
				t.Error("db was touched")
			}
		})
	}
}

// A start that the engine refuses once is tried again, and the save goes on.
func TestSaveTriesToStartAgain(t *testing.T) {
	t.Parallel()
	r := upSaveRig(t)
	id, refused := r.container("api").id, atomic.Bool{}
	r.engine.refuse = func(method, path string) bool {
		return method == "POST" && strings.HasSuffix(path, id+"/start") && refused.CompareAndSwap(false, true)
	}
	events := r.watch(nil)
	res, err := r.save()
	if err != nil || res.Outcome != host.OutcomeSucceeded || !refused.Load() {
		t.Fatal(err, res)
	}
	wantEvents(t, events(), "stop api", "run api", "start api", "start api", "stop db", "run db", "start db")
	if r.container("api").status != "running" || r.container("db").status != "running" {
		t.Error("a service was left down")
	}
}

func TestSaveLeavesWhatDoesNotRun(t *testing.T) {
	t.Parallel()
	r := upSaveRig(t)
	r.engine.mu.Lock()
	r.engine.find("app_api").status = "exited"
	delete(r.engine.containers, r.engine.find("app_db").id)
	r.engine.mu.Unlock()
	request := r.saveRequest()
	plan := r.savePlan(request)
	if len(plan.Changes) != 1 || plan.Changes[0].Verb != host.VerbNone || len(plan.Snapshots) != 2 ||
		plan.Snapshots[0].Action != host.SnapshotSave || plan.Snapshots[1].Action != host.SnapshotNotNeeded {
		t.Fatalf("plan: %+v %+v", plan.Changes, plan.Snapshots)
	}
	events := r.watch(nil)
	res, err := r.applySave(context.Background(), request, plan)
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, detailOf(err), res)
	}
	wantEvents(t, events(), "run api")
	if r.container("api").status != "exited" || r.container("db").id != "" {
		t.Error("a service was started or created")
	}
	if got := resource(t, res, host.Snapshot, "db"); got.State != host.ResourceNotNeeded {
		t.Errorf("db: %+v", got)
	}
}

func TestSaveWhileRunning(t *testing.T) {
	t.Parallel()
	r := saveRig(t)
	r.vars["API_WHILE"] = "running"
	r.up()
	request := r.saveRequest("api")
	plan := r.savePlan(request)
	if !plan.Snapshots[0].WhileRunning || plan.Changes[0].Verb != host.VerbNone {
		t.Fatalf("plan: %+v %+v", plan.Changes, plan.Snapshots)
	}
	events := r.watch(nil)
	res, err := r.applySave(context.Background(), request, plan)
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, detailOf(err), res)
	}
	wantEvents(t, events(), "run api")

	r.engine.mu.Lock()
	r.engine.find("app_api").status = "exited"
	r.engine.mu.Unlock()
	plan = r.savePlan(request)
	if len(plan.Checks) != 1 || plan.Checks[0].Status != host.CheckFail || !strings.Contains(plan.Checks[0].Remedy, "leave it out of Services") {
		t.Fatalf("checks: %+v", plan.Checks)
	}
	res, err = r.applySave(context.Background(), request, plan)
	if err == nil || res.Outcome != host.OutcomeDeclined || res.Reason != host.ReasonCheckFailed {
		t.Fatal(err, detailOf(err), res)
	}
}

// refusedSave plans and applies a save that is to change nothing, and returns
// why it was refused.
func (r *upRig) refusedSave(request host.Request) (host.Reason, string) {
	r.t.Helper()
	events := r.watch(nil)
	defer func() { wantEvents(r.t, events()) }()
	plan, err := r.h.Plan(context.Background(), request)
	if err == nil {
		var res host.Result
		if res, err = r.applySave(context.Background(), request, plan); res.Outcome != host.OutcomeDeclined {
			r.t.Error("not declined", res)
		}
	}
	if err == nil {
		r.t.Fatal("not refused")
	}
	return reasonDetail(r.t, err)
}

func TestSaveRefusals(t *testing.T) {
	t.Parallel()
	r := upSaveRig(t)
	for name, change := range map[string]func(*host.Request){
		"job":           func(q *host.Request) { q.JobName = "x" },
		"retry":         func(q *host.Request) { q.RetryJob = true },
		"no deps":       func(q *host.Request) { q.NoDeps = true },
		"prune":         func(q *host.Request) { q.Prune = true },
		"recreate":      func(q *host.Request) { q.ForceRecreate = true },
		"pull":          func(q *host.Request) { q.Pull = host.PullAlways },
		"privileged":    func(q *host.Request) { q.AllowPrivileged = true },
		"image removal": func(q *host.Request) { q.ForceImageRemoval = true },
		"volumes":       func(q *host.Request) { q.DeleteVolumes = true },
		"broker":        func(q *host.Request) { q.AllowBrokerRemoval = true },
		"rollback":      func(q *host.Request) { q.Rollback = true },
		"recover":       func(q *host.Request) { q.Recover = host.RecoverCurrent },
		"take over":     func(q *host.Request) { q.TakeOver = []string{"x"} },
		"images":        func(q *host.Request) { q.Images = map[string]string{"api": imageID("api:1")} },
		"job images":    func(q *host.Request) { q.JobImages = map[string]string{"x": imageID("x")} },
		"skip":          func(q *host.Request) { q.SkipSnapshots = []string{"api"} },
		"restore":       func(q *host.Request) { q.Restore = map[string]string{"api": "x"} },
		"accept":        func(q *host.Request) { q.AcceptData = []string{"api"} },
		"draft":         func(q *host.Request) { q.Draft = true },
		"timeout":       func(q *host.Request) { q.Timeout = time.Minute },
		"defaults":      func(q *host.Request) { q.Defaults = host.HostDefaults{MemoryPercent: 50} },
		"free disk":     func(q *host.Request) { q.MinFreeDisk = 1 },
		"ship":          func(q *host.Request) { q.Recipe.ShipBinds = true },
		"no recipe":     func(q *host.Request) { q.Recipe = nil },
		"no block":      func(q *host.Request) { q.Services = []string{"web"} },
		"no service":    func(q *host.Request) { q.Services = []string{"gone"} },
	} {
		request := r.saveRequest()
		change(&request)
		if _, err := r.h.Plan(context.Background(), request); err == nil {
			t.Error(name, "planned")
		} else if reason, detail := reasonDetail(t, err); reason != host.ReasonInvalidRequest {
			t.Error(name, reason, detail)
		}
	}
}

func TestSaveNeedsABlock(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, faultPlain, nil)
	r.up()
	if reason, detail := r.refusedSave(r.saveRequest()); reason != host.ReasonInvalidRequest || !strings.Contains(detail, "nothing to save") {
		t.Error(reason, detail)
	}
}

func TestSaveRefusesWhatItMayNotTouch(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		arrange func(*upRig)
		reason  host.Reason
		detail  string
	}{
		"another's container": {func(r *upRig) {
			r.engine.mu.Lock()
			defer r.engine.mu.Unlock()
			c := r.engine.find("app_db")
			c.labels, c.config["Labels"] = map[string]string{}, json.RawMessage(`{}`)
		}, host.ReasonOwnershipConflict, ""},
		"a moving stack": {func(r *upRig) {
			r.engine.mu.Lock()
			defer r.engine.mu.Unlock()
			r.engine.base.volumes[orchestrator.MoveMarkName("app")] = map[string]string{orchestrator.MoveMarkLabel: "app",
				orchestrator.MoveLabel: strings.Repeat("a", 32), orchestrator.MoveRoleLabel: "source", orchestrator.MoveHostLabel: "nas"}
		}, host.ReasonStackMoving, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := upSaveRig(t)
			test.arrange(r)
			if reason, detail := r.refusedSave(r.saveRequest()); reason != test.reason || !strings.Contains(detail, test.detail) {
				t.Error(reason, detail)
			}
		})
	}
}

// A privileged service is not stopped, since start would not start it. Saved
// while it runs, it is not stopped.
func TestSaveOfAPrivilegedService(t *testing.T) {
	t.Parallel()
	r := saveRig(t)
	r.vars["PRIVILEGED"] = "yes"
	request := r.request()
	request.AllowPrivileged = true
	plan, err := r.h.Plan(context.Background(), request)
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	if res, err := r.applySave(context.Background(), request, plan); err != nil {
		t.Fatal(err, detailOf(err), res)
	}
	if reason, detail := r.refusedSave(r.saveRequest()); reason != host.ReasonPrivilegeRequired {
		t.Error(reason, detail)
	}
	r.vars["API_WHILE"] = "running"
	if res, err := r.save(); err != nil {
		t.Error(err, detailOf(err), res)
	}
}

// An earlier save's container that still runs is stopped before the data is
// saved again. One that cannot be stopped leaves everything as it is.
func TestSaveAfterAnEarlierSaveThatStillRuns(t *testing.T) {
	t.Parallel()
	for name, stops := range map[string]bool{"stops": true, "does not": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := upSaveRig(t)
			r.engine.mu.Lock()
			labels := map[string]string{orchestrator.JobStackLabel: "app", orchestrator.JobNameLabel: "snapshot:api"}
			config, _ := json.Marshal(labels)
			left := strings.Repeat("f", 64)
			r.engine.containers[left] = &upContainer{id: left, name: orchestrator.SnapshotContainerName("app", "api"),
				labels: labels, status: "running", config: map[string]json.RawMessage{"Labels": config}}
			r.engine.mu.Unlock()
			if !stops {
				r.engine.refuse = func(method, path string) bool { return strings.HasSuffix(path, strings.Repeat("f", 64)+"/stop") }
			}
			events := r.watch(nil)
			res, err := r.save()
			if stops {
				if err != nil || res.Outcome != host.OutcomeSucceeded {
					t.Fatal(err, detailOf(err), res)
				}
				return
			}
			if err == nil || res.Outcome != host.OutcomeUnknown {
				t.Fatal(err, detailOf(err), res)
			}
			wantEvents(t, events())
			if len(r.snapshots()) != 0 {
				t.Error(r.snapshots())
			}
		})
	}
}

func TestSaveAfterARestoreThatFailed(t *testing.T) {
	t.Parallel()
	r := upSaveRig(t)
	if res, err := r.save(); err != nil {
		t.Fatal(err, detailOf(err), res)
	}
	saved := r.snapshots()[0]
	r.restore, r.images = map[string]string{saved.Service: saved.ID}, map[string]string{"api": imageID("api:1"), "db": imageID("db:1"), "web": imageID("web")}
	plan, err := r.plan()
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	r.engine.refuse = func(method, path string) bool {
		part := strings.Split(strings.Trim(path, "/"), "/")
		if len(part) < 4 || part[3] != "wait" {
			return false
		}
		c := r.engine.find(part[2])
		return c != nil && strings.Contains(string(c.config["Cmd"]), "load")
	}
	res, err := r.apply(plan, 0, "")
	if err == nil {
		t.Fatal("restored", res)
	}
	r.engine.refuse, r.restore, r.images = nil, nil, nil
	if res.Outcome == host.OutcomeUnknown {
		if _, err := r.h.Acknowledge(context.Background(), res.RequestID); err != nil {
			t.Fatal(err)
		}
	}
	before := len(r.snapshots())
	if reason, detail := r.refusedSave(r.saveRequest()); reason != host.ReasonDataUnknown {
		t.Error(reason, detail)
	}
	if len(r.snapshots()) != before {
		t.Error("it saved", r.snapshots())
	}
}

// Records that cannot be read stop a save before anything is changed.
func TestSaveWithUnreadableRecords(t *testing.T) {
	t.Parallel()
	r := upSaveRig(t)
	if res, err := r.save(); err != nil {
		t.Fatal(err, detailOf(err), res)
	}
	broken := 0
	err := filepath.WalkDir(r.h.StateDirForTest(), func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil || !bytes.HasPrefix(data, []byte(`{"records":`)) {
			return err
		}
		broken++
		return os.WriteFile(path, []byte("{"), 0o600)
	})
	if err != nil || broken != 1 {
		t.Fatal(err, broken)
	}
	if reason, detail := r.refusedSave(r.saveRequest()); reason != host.ReasonStateUnavailable {
		t.Error(reason, detail)
	}
}

func TestSaveReviewChanged(t *testing.T) {
	t.Parallel()
	r := upSaveRig(t)
	request := r.saveRequest()
	plan := r.savePlan(request)
	r.engine.mu.Lock()
	r.engine.find("app_db").status = "exited"
	r.engine.mu.Unlock()
	events := r.watch(nil)
	res, err := r.applySave(context.Background(), request, plan)
	if err == nil || res.Reason != host.ReasonReviewChanged {
		t.Fatal(err, res)
	}
	wantEvents(t, events())
}

// Saves before an update and scheduled ones are kept by themselves, and only a
// save that succeeded removes.
func TestScheduledSnapshotsExpireByThemselves(t *testing.T) {
	t.Parallel()
	r := saveRig(t)
	r.vars["KEEP"] = "1"
	r.up()
	r.vars["VERSION"] = "2"
	r.up()
	for range 2 {
		if res, err := r.save(); err != nil {
			t.Fatal(err, detailOf(err), res)
		}
	}
	want := []string{"scheduled saved", "scheduled expired", "update saved"}
	if got := r.states("db"); !slices.Equal(got, want) {
		t.Fatal(got)
	}
	// An update's save leaves the scheduled ones as they are.
	r.vars["VERSION"] = "3"
	r.up()
	want = []string{"update saved", "scheduled saved", "scheduled expired", "update expired"}
	if got := r.states("db"); !slices.Equal(got, want) {
		t.Fatal(got)
	}
	request := r.saveRequest("db")
	request.RemoveSnapshots = true
	plan := r.savePlan(request)
	// Those expired, and the one that this save expires.
	if len(plan.Removals) != 2 || plan.Removals[1].Service != "db" || len(plan.Removals[1].Snapshots) != 3 ||
		len(plan.Removals[0].Snapshots) != 0 || !strings.Contains(plan.Removals[0].Why, "does not save it") {
		t.Fatalf("removals: %+v", plan.Removals)
	}
	res, err := r.applySave(context.Background(), request, plan)
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, detailOf(err), res)
	}
	want = []string{"scheduled saved", "update saved", "scheduled removed", "scheduled removed", "update removed"}
	if got := r.states("db"); !slices.Equal(got, want) {
		t.Fatal(got)
	}
}

func TestRestoreOfAScheduledSnapshot(t *testing.T) {
	t.Parallel()
	r := upSaveRig(t)
	if res, err := r.save(); err != nil {
		t.Fatal(err, detailOf(err), res)
	}
	i := slices.IndexFunc(r.snapshots(), func(s host.SnapshotRecord) bool { return s.Service == "db" })
	saved := r.snapshots()[i]
	r.restore, r.images = map[string]string{"db": saved.ID}, map[string]string{"api": imageID("api:1"), "db": saved.ImageID, "web": imageID("web")}
	res := r.up()
	if got := resource(t, res, host.Snapshot, "db"); got.State != host.ResourceDone {
		t.Errorf("db: %+v", res.Resources)
	}
	if got := r.states("db"); !slices.Equal(got, []string{"safety saved", "scheduled saved"}) {
		t.Error(got)
	}
}
