package server

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

var planner = routines.Person{By: "password", Name: "admin", Via: "cookie"}

// step is one action on the rig's stack.
func step(tr webhooks.Trigger, action string) routines.Step {
	m := routines.Target{Stack: "example", Name: "example", Identity: tr.StackID, TargetID: tr.TargetID}
	if action == routines.Job {
		m.Job = "copy"
	}
	return routines.Step{Action: action, On: []routines.Target{m}}
}

func saveSteps(t *testing.T, s *Server, steps ...routines.Step) string {
	t.Helper()
	r, err := s.routines.Save(routines.Routine{Name: "nightly", Steps: steps})
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}

// newestRun is the newest run of a routine once nothing is working on it.
func newestRun(t *testing.T, s *Server, id string) routines.Run {
	t.Helper()
	s.routines.Wait()
	v, err := s.routines.Get(t.Context(), id)
	if err != nil || len(v.Runs) == 0 {
		t.Fatalf("%v %+v", err, v)
	}
	return v.Runs[0]
}

func planRoutine(t *testing.T, s *Server, id string) routines.Run {
	t.Helper()
	if _, err := s.routines.Plan(t.Context(), id, planner); err != nil {
		t.Fatal(err)
	}
	return newestRun(t, s, id)
}

func sendRoutine(t *testing.T, s *Server, id string, planned routines.Run) routines.Run {
	t.Helper()
	testutil.OK(t, s.routines.Start(t.Context(), id, planned.ID, planner, func() bool { return true }))
	return newestRun(t, s, id)
}

func itemStates(run routines.Run) (out []string) {
	for _, it := range run.Items {
		out = append(out, string(it.State)+" "+it.Reason)
	}
	return out
}

// An item started by hand is the stack's own reviewed request: planned without
// changing anything, then sent once, recorded in History and the audit log.
func TestRoutineItemIsTheStacksOwnRequest(t *testing.T) {
	t.Parallel()
	for action, audited := range map[string]string{routines.Deploy: "stack.deploy", routines.Update: "stack.deploy",
		routines.Restart: "stack.restart", routines.Stop: "stack.stop", routines.Start: "stack.start"} {
		s, d, host, tr := hostAutomationRig(t)
		host.images = &agentapi.PlanImages{}
		before := 0
		if action == routines.Update {
			running(t, d, host, tr)
			before = 1
		}
		id := saveSteps(t, s, step(tr, action))
		planned := planRoutine(t, s, id)
		if planned.State != routines.Planned || planned.Items[0].State != routines.Planned || planned.Items[0].Host != "edge" || host.applies != 0 {
			t.Fatalf("%s plan: %+v applies=%d", action, planned, host.applies)
		}
		got := sendRoutine(t, s, id, planned)
		if got.State != routines.Done || got.Items[0].State != routines.Succeeded || host.applies != 1 {
			t.Fatalf("%s: %+v applies=%d", action, got, host.applies)
		}
		recs := records(t, s)
		if len(recs) != before+1 || !slices.ContainsFunc(recs, func(r *hostdeploy.Record) bool { return r.RequestID == got.Items[0].RequestID && r.Final() }) {
			t.Fatalf("%s records: %+v", action, recs)
		}
		if log, err := os.ReadFile(s.audit.Path()); err != nil || !strings.Contains(string(log), `"action":"`+audited+`"`) {
			t.Errorf("%s is not in the audit log: %v", action, err)
		}
	}
}

// A stack that a routine stops can be deployed, started and updated by a later
// step of it: each is planned again after the stop, and sent.
func TestRoutineStepsAfterAStop(t *testing.T) {
	t.Parallel()
	for _, action := range []string{routines.Deploy, routines.Start, routines.Update} {
		s, d, host, tr := hostAutomationRig(t)
		host.images = &agentapi.PlanImages{}
		running(t, d, host, tr)
		id := saveSteps(t, s, step(tr, routines.Stop), step(tr, action))
		planned := planRoutine(t, s, id)
		if planned.State != routines.Planned {
			t.Fatalf("%s plan: %+v", action, planned)
		}
		// As the host lists it once the stop has run.
		host.existing = []*agentapi.Container{exampleContainer("web", "exited", "Exited (0) 1 second ago")}
		got := sendRoutine(t, s, id, planned)
		if got.State != routines.Done || host.applies != 2 || got.Items[1].RequestID == planned.Items[1].RequestID {
			t.Errorf("%s after stop: %v applies=%d", action, itemStates(got), host.applies)
		}
	}
}

// An update that has nothing newer is sent all the same after the routine's own
// stop, so that the stack comes up, as it does on a schedule. Without the stop
// nothing is sent.
func TestRoutineUpdateAfterAStopBringsTheStackUp(t *testing.T) {
	t.Parallel()
	for _, stopped := range []bool{false, true} {
		s, d, host, tr := hostAutomationRig(t)
		host.images = &agentapi.PlanImages{}
		running(t, d, host, tr)
		// Nothing newer: the running stack is as its files say.
		host.verb, host.stopVerb = "none", "stop"
		steps, applies := []routines.Step{step(tr, routines.Update)}, 0
		if stopped {
			steps, applies = append([]routines.Step{step(tr, routines.Stop)}, steps...), 2
		}
		id := saveSteps(t, s, steps...)
		planned := planRoutine(t, s, id)
		want := routines.UpToDate
		if stopped {
			want = routines.Planned
		}
		if got := planned.Items[len(steps)-1]; planned.State != routines.Planned || got.State != want {
			t.Fatalf("stopped %v, plan: %v", stopped, itemStates(planned))
		}
		// As the host has it once the stop has run.
		if stopped {
			host.existing, host.verb = []*agentapi.Container{exampleContainer("web", "exited", "Exited (0) 1 second ago")}, "start"
		}
		got := sendRoutine(t, s, id, planned)
		if got.State != routines.Done || host.applies != applies {
			t.Errorf("stopped %v: %v applies=%d", stopped, itemStates(got), host.applies)
		}
	}
}

// What an earlier step left is planned again just before it is sent, and what
// that plan would do has to be what was reviewed.
func TestRoutinePlanThatIsNoLongerTheReviewedOne(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*syntheticHost){
		"another resource": func(h *syntheticHost) { h.pull = "nginx:2" },
		"another change":   func(h *syntheticHost) { h.verb = "recreate" },
		"saved data": func(h *syntheticHost) {
			h.saves = []*agentapi.PlannedSnapshot{{Service: "web", Action: "save"}}
		},
	} {
		s, d, host, tr := hostAutomationRig(t)
		host.images = &agentapi.PlanImages{}
		running(t, d, host, tr)
		id := saveSteps(t, s, step(tr, routines.Stop), step(tr, routines.Deploy))
		planned := planRoutine(t, s, id)
		change(host)
		got := sendRoutine(t, s, id, planned)
		if got.State != routines.Failed || got.Items[1].State != routines.Refused || got.Items[1].Reason != "plan_changed" || host.applies != 1 {
			t.Errorf("%s: %v applies=%d", name, itemStates(got), host.applies)
		}
		// Neither review is left to be sent from the stack's page.
		for _, rec := range records(t, s) {
			if rec.State == hostdeploy.StateReviewed {
				t.Errorf("%s leaves a review: %+v", name, rec)
			}
		}
	}
}

// Nothing but a reported success counts as one, and what follows is the step's
// choice, but for an outcome that is not known.
func TestRoutineItemOutcomes(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		outcome string
		states  []string
		applies int
		then    string
	}{
		"failed, going on": {"failed", []string{"failed", "failed"}, 2, routines.GoOn},
		"failed, stopping": {"failed", []string{"failed", "not_run"}, 1, routines.StopHere},
		// Nothing more is sent to the stack whose outcome is not known.
		"unknown, going on": {"unknown", []string{"unknown", "refused"}, 1, routines.GoOn},
	} {
		s, _, host, tr := hostAutomationRig(t)
		host.outcome = c.outcome
		first := step(tr, routines.Restart)
		first.OnFailure = c.then
		id := saveSteps(t, s, first, step(tr, routines.Stop))
		got := sendRoutine(t, s, id, planRoutine(t, s, id))
		states := []string{string(got.Items[0].State), string(got.Items[1].State)}
		if got.State != routines.Failed || !slices.Equal(states, c.states) || host.applies != c.applies {
			t.Errorf("%s: %s %v applies=%d", name, got.State, states, host.applies)
		}
	}
}

func TestRoutineItemThatMayNotBeSent(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		action string
		change func(*Server)
		state  routines.State
		reason string
	}{
		"files changed": {routines.Restart, func(s *Server) {
			testutil.OK(t, s.Stacks.WriteFile("example", "compose.pkl", "engine = \"docker\"\n// edited\n"))
		}, routines.Refused, "files_changed"},
		"second person": {routines.Update, func(s *Server) {
			testutil.OK(t, s.Stacks.SetApproval("example", true, "admin"))
		}, routines.Waiting, "waiting_for_approval"},
	} {
		s, d, host, tr := hostAutomationRig(t)
		host.images = &agentapi.PlanImages{}
		if c.action == routines.Update {
			running(t, d, host, tr)
		}
		first := step(tr, c.action)
		first.OnFailure = routines.GoOn
		id := saveSteps(t, s, first, step(tr, routines.Stop))
		planned := planRoutine(t, s, id)
		c.change(s)
		got := sendRoutine(t, s, id, planned)
		if got.Items[0].State != c.state || got.Items[0].Reason != c.reason || host.applies != 0 {
			t.Errorf("%s: %v applies=%d", name, itemStates(got), host.applies)
		}
		// Nothing more is sent to a stack that waits for a second person.
		if c.state == routines.Waiting && got.Items[1].Reason != "unresolved" {
			t.Errorf("%s went on: %v", name, itemStates(got))
		}
	}
}

// A plan that a person stops leaves no review of the stack behind.
func TestRoutinePlanThatIsStoppedLeavesNoReview(t *testing.T) {
	t.Parallel()
	s, _, host, tr := hostAutomationRig(t)
	id := saveSteps(t, s, step(tr, routines.Restart), step(tr, routines.Stop))
	planned := planRoutine(t, s, id)
	reviews := func() (n int) {
		for _, rec := range records(t, s) {
			if rec.State == hostdeploy.StateReviewed {
				n++
			}
		}
		return n
	}
	if n := reviews(); n != 2 {
		t.Fatalf("%d reviews of %+v", n, planned)
	}
	for _, it := range planned.Items {
		routineDoes{s}.Discard(it)
	}
	if n := reviews(); n != 0 || host.applies != 0 {
		t.Errorf("%d reviews left, applies=%d", n, host.applies)
	}
}

// A job that the stack's deployed recipe does not have is refused, unless a
// deploy ahead of it may bring it: then it is refused when it comes to it.
func TestRoutineJobThatIsMissing(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	// A deploy's record says which jobs it has, here none.
	host.images = &agentapi.PlanImages{}
	running(t, d, host, tr)
	id := saveSteps(t, s, step(tr, routines.Job))
	planned := planRoutine(t, s, id)
	if planned.State != routines.Blocked || planned.Items[0].Reason != "no_job" || host.applies != 0 {
		t.Fatalf("plan: %+v applies=%d", planned, host.applies)
	}
	if err := s.routines.Start(t.Context(), id, planned.ID, planner, func() bool { return true }); err == nil {
		t.Fatal("a run that could not be planned was started")
	}
}

// A scheduled step goes through the stack's queue. An update passes over a
// stopped stack unless the routine stopped it.
func TestRoutineStepsThroughTheQueue(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	host.images = &agentapi.PlanImages{}
	running(t, d, host, tr)
	go s.webhooks.RunTriggers(t.Context(), d)
	does := routineDoes{s}
	routine := routines.Routine{ID: "rtn_test", Name: "nightly"}
	m := step(tr, routines.Stop).On[0]
	send := func(action string, before routines.Before) routines.Item {
		var sent string
		got := does.Schedule(t.Context(), routine, m, routines.Item{Action: action, ID: m.Stack}, before, func(it routines.Item) bool { sent = it.RequestID; return true })
		if got.State == routines.Succeeded && !strings.HasPrefix(sent, "req_") {
			t.Errorf("%s was not queued: %q", action, sent)
		}
		return got
	}
	if got := send(routines.Stop, routines.Before{}); got.State != routines.Succeeded || len(got.Changes) == 0 || host.applies != 1 {
		t.Fatalf("stop: %+v applies=%d", got, host.applies)
	}
	host.existing = []*agentapi.Container{exampleContainer("web", "exited", "Exited (0) 1 second ago")}
	if got := send(routines.Update, routines.Before{}); got.State != routines.Skipped || host.applies != 1 {
		t.Fatalf("update of a stack someone stopped: %+v applies=%d", got, host.applies)
	}
	if got := send(routines.Update, routines.Before{Stopped: true}); got.State != routines.Succeeded || host.applies != 2 {
		t.Fatalf("update of a stack the routine stopped: %+v applies=%d", got, host.applies)
	}
	// A stack that moved since the routine was saved is left alone.
	m.TargetID = "local"
	if got := send(routines.Restart, routines.Before{}); got.State != routines.Refused || host.applies != 2 {
		t.Fatalf("moved: %+v applies=%d", got, host.applies)
	}
}

// Who may save, plan, start, continue and stop a routine.
func TestRoutineRequestsAreChecked(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	owner := f.owner
	deployer := f.session(t, "sso:deployer", auth.RoleDeployer)
	viewer := f.session(t, "sso:viewer", auth.RoleViewer)
	send := func(r *http.Request) (int, string) {
		w := f.send(r)
		return w.Code, w.Body.String()
	}
	body := func(r *http.Request, body string) *http.Request {
		r.Body, r.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
		r.Header.Set("Content-Type", "application/json")
		return r
	}
	api := func(p principal, csrf bool, method, path, content string) *http.Request {
		return body(f.as(p, csrf, method, path), content)
	}
	good := `{"name":"nightly","steps":[{"action":"restart","on":["local/web"]}]}`
	for name, r := range map[string]*http.Request{
		"signed out": fixtureRequest(http.MethodPost, "/api/routines", good),
		"viewer":     api(viewer, true, http.MethodPost, "/api/routines", good),
		"deployer":   api(deployer, true, http.MethodPost, "/api/routines", good),
		"no CSRF":    api(owner, false, http.MethodPost, "/api/routines", good),
	} {
		if code, _ := send(r); code < 300 {
			t.Errorf("%s saved a routine: %d", name, code)
		}
	}
	for at, want := range map[string]string{"local/gone": `There is no stack \"local/gone\"."`, "gone": `Write the stack \"gone\" as host/name."`} {
		if code, out := send(api(owner, true, http.MethodPost, "/api/routines", strings.Replace(good, "local/web", at, 1))); code != http.StatusBadRequest || !strings.Contains(out, want) {
			t.Errorf("%s: %d %s", at, code, out)
		}
	}
	scheduled := strings.TrimSuffix(good, "}") + `,"schedule":{"at":"02:00","zone":"UTC"}}`
	token := f.token(t, "ci", auth.RoleOwner)
	if code, out := send(body(withToken(token, http.MethodPost, "/api/routines"), scheduled)); code != http.StatusForbidden {
		t.Errorf("a token set a schedule: %d %s", code, out)
	}

	code, out := send(api(owner, true, http.MethodPost, "/api/routines", good))
	var saved struct{ ID string }
	if err := json.Unmarshal([]byte(out), &saved); code != http.StatusOK || err != nil || saved.ID == "" {
		t.Fatalf("save: %d %s %v", code, out, err)
	}
	one := "/api/routines/" + saved.ID
	// Give it a schedule, which this stack's fixture would not admit over the API.
	all, err := f.s.routines.List()
	testutil.OK(t, err)
	with := all[0].Routine
	with.Schedule = &webhooks.DailySchedule{At: "02:00", Zone: "UTC"}
	_, err = f.s.routines.Save(with)
	testutil.OK(t, err)
	// A token does not take a schedule away either, by a change or a delete.
	change := strings.TrimSuffix(good, "}") + `,"version":2}`
	for method, r := range map[string]*http.Request{
		"PUT":    body(withToken(token, http.MethodPut, one), change),
		"DELETE": withToken(token, http.MethodDelete, one+"?version=2"),
	} {
		if code, out := send(r); code != http.StatusForbidden {
			t.Errorf("a token's %s of a scheduled routine: %d %s", method, code, out)
		}
	}
	for _, path := range []string{"/api/routines", one} {
		if code, out := send(f.as(viewer, false, http.MethodGet, path)); code != http.StatusOK || !strings.Contains(out, `"on":["local/web"]`) ||
			strings.Contains(out, sourceSentinel) || strings.Contains(out, valueSentinel) {
			t.Errorf("viewer %s: %d %s", path, code, out)
		}
		if code, _ := send(fixtureRequest(http.MethodGet, path, "")); code < 300 {
			t.Errorf("signed out %s: %d", path, code)
		}
	}
	for _, path := range []string{one + "/plan", one + "/start", one + "/runs/run_x/continue", one + "/runs/run_x/stop"} {
		for name, r := range map[string]*http.Request{
			"signed out": fixtureRequest(http.MethodPost, path, `{"run":"run_x"}`),
			"viewer":     api(viewer, true, http.MethodPost, path, `{"run":"run_x"}`),
			"no CSRF":    api(owner, false, http.MethodPost, path, `{"run":"run_x"}`),
		} {
			if code, _ := send(r); code < 400 {
				t.Errorf("%s %s: %d", name, path, code)
			}
		}
	}
	for name, r := range map[string]*http.Request{
		"viewer":  api(viewer, true, http.MethodDelete, one+"?version=2", ""),
		"no CSRF": api(owner, false, http.MethodDelete, one+"?version=2", ""),
	} {
		if code, _ := send(r); code < 400 {
			t.Errorf("%s deleted a routine: %d", name, code)
		}
	}
	// A plan is started only by who made it.
	if code, out := send(api(deployer, true, http.MethodPost, one+"/plan", "")); code != http.StatusAccepted {
		t.Fatalf("plan: %d %s", code, out)
	}
	planned := newestRun(t, f.s, saved.ID)
	if code, out := send(api(owner, true, http.MethodPost, one+"/start", `{"run":"`+planned.ID+`"}`)); code != http.StatusConflict {
		t.Errorf("another person's plan: %d %s", code, out)
	}
	if code, out := send(api(owner, true, http.MethodPost, one+"/runs/"+planned.ID+"/stop", "")); code != http.StatusConflict {
		t.Errorf("stop of a run that is not running: %d %s", code, out)
	}
	if code, out := send(api(owner, true, http.MethodPost, one+"/runs/run_x/continue", "")); code != http.StatusNotFound {
		t.Errorf("continue of no run: %d %s", code, out)
	}
	if code, out := send(api(owner, true, http.MethodDelete, one+"?version=1", "")); code != http.StatusConflict {
		t.Errorf("delete of another version: %d %s", code, out)
	}
	if code, out := send(api(owner, true, http.MethodDelete, one+"?version=2", "")); code != http.StatusNoContent {
		t.Errorf("delete: %d %s", code, out)
	}
}

// routineActs are the addresses, of the API and of the pages, that plan, start,
// continue and stop a routine.
func routineActs(id, run string) (out []string) {
	api, web := "/api/routines/"+id, "/web/routines/"+id
	return []string{api + "/plan", api + "/start", api + "/runs/" + run + "/continue", api + "/runs/" + run + "/stop",
		web + "/plan", web + "/start", web + "/continue", web + "/stop"}
}

// A token with chosen stacks sees a routine only if all of its stacks are its
// own, and plans, starts, continues and stops none, not even one of those.
func TestRoutinesAndATokenForChosenStacks(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	target := func(name string) routines.Target {
		return routines.Target{Stack: store.StackID(name), Name: name, Identity: webhooks.StackID(store.StackID(name), rig.bound(name)[0].Made), TargetID: "local"}
	}
	ids := map[string]string{}
	for name, on := range map[string][]routines.Target{"mine": {target("app")}, "theirs": {target("other")}, "both": {target("app"), target("other")}} {
		r, err := rig.s.routines.Save(routines.Routine{Name: name, Steps: []routines.Step{{Action: routines.Restart, On: on}}})
		testutil.OK(t, err)
		ids[name] = r.ID
	}
	token := rig.limited("ci", auth.RightDeploy, "app")

	if w := rig.do(token, "GET", "/api/routines", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "mine") || strings.Contains(w.Body.String(), "theirs") || strings.Contains(w.Body.String(), "both") {
		t.Errorf("list: %d %s", w.Code, w.Body)
	}
	if w := rig.do(token, "GET", "/api/routines/"+ids["mine"], nil); w.Code != 200 {
		t.Errorf("its routine: %d %s", w.Code, w.Body)
	}
	absent := rig.do(token, "GET", "/api/routines/absent", nil)
	for _, name := range []string{"theirs", "both"} {
		if w := rig.do(token, "GET", "/api/routines/"+ids[name], nil); w.Code != http.StatusNotFound || w.Body.String() != absent.Body.String() {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	for _, id := range ids {
		for _, path := range routineActs(id, "run_x") {
			w := rig.do(token, "POST", path, nil)
			if w.Code != http.StatusForbidden || rig.admits(withToken(token, "POST", path)) {
				t.Errorf("%s: %d %s", path, w.Code, w.Body)
			}
		}
	}
	rig.s.routines.Wait()
	all, err := rig.s.routines.List()
	testutil.OK(t, err)
	for _, v := range all {
		if len(v.Runs) != 0 {
			t.Errorf("%s has a run: %+v", v.Name, v.Runs)
		}
	}
}

// The same of a person who is held to chosen stacks.
func TestRoutinesAndAPersonHeldToChosenStacks(t *testing.T) {
	f := newHeldFixture(t)
	dora := f.held(t, "dora", stackLine(f.mine, auth.LevelDeploy))
	id := ""
	for _, st := range []*store.Stack{f.mine, f.other} {
		r, err := f.s.routines.Save(routines.Routine{Name: st.Name, Steps: []routines.Step{{Action: routines.Restart,
			On: []routines.Target{{Stack: st.ID, Name: st.Name, Identity: member(st).Identity, TargetID: "local"}}}}})
		testutil.OK(t, err)
		if st == f.mine {
			id = r.ID
		}
	}
	for _, path := range []string{"/api/routines", "/api/routines/" + id} {
		if w := f.get(path, &dora); strings.Contains(w.Body.String(), f.other.Name) {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	for _, path := range routineActs(id, "run_x") {
		r := f.as(dora, true, http.MethodPost, path)
		if w := f.send(r.Clone(r.Context())); w.Code != http.StatusForbidden || f.admits(r) {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	f.s.routines.Wait()
	all, err := f.s.routines.List()
	testutil.OK(t, err)
	for _, v := range all {
		if len(v.Runs) != 0 {
			t.Errorf("%s has a run: %+v", v.Name, v.Runs)
		}
	}
}
