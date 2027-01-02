package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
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
		host.hooks = []*agentapi.PlannedHook{{Phase: "beforeStop", Job: "save-world", Services: []string{"web"}}}
		id := saveSteps(t, s, step(tr, routines.Stop), step(tr, action))
		planned := planRoutine(t, s, id)
		if planned.State != routines.Planned {
			t.Fatalf("%s plan: %+v", action, planned)
		}
		// As the host lists it once the stop has run: nothing is left to stop.
		host.existing = []*agentapi.Container{exampleContainer("web", "exited", "Exited (0) 1 second ago")}
		host.hooks = nil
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

// A scheduled step that is refused before it has a request is told as a skipped
// run, except where the routine asks, which tells it itself.
func TestARefusedScheduledStepIsTold(t *testing.T) {
	t.Parallel()
	s, _, host, tr := hostAutomationRig(t)
	endpoint, _, err := s.webhooks.SaveEndpoint(t.Context(), webhooks.Endpoint{Name: "skips", URL: "https://hooks.example.test/skips", Enabled: true, Events: []string{"schedule.skipped"}})
	testutil.OK(t, err)
	m := step(tr, routines.Backup).On[0]
	// The stack has nothing that backs it up.
	for told, onFailure := range []string{routines.Ask, routines.GoOn, routines.StopHere} {
		got := routineDoes{s}.Schedule(t.Context(), routines.Routine{ID: "rtn_test", Name: "nightly"}, m,
			routines.Item{Action: routines.Backup, ID: m.Stack, OnFailure: onFailure}, routines.Before{}, func(routines.Item) bool { return true })
		if got.State != routines.Refused || got.Reason != "no_backup" || host.applies != 0 {
			t.Fatalf("%s: %+v", onFailure, got)
		}
		if sent, err := s.webhooks.Deliveries(t.Context(), endpoint.ID); err != nil || len(sent) != told {
			t.Fatalf("%s: told %d times, %v", onFailure, len(sent), err)
		}
	}
}

// running deploys the rig's stack once and has its host list it as running, so
// that an update has a stack to update.
func running(t *testing.T, d *webhookDispatcher, host *syntheticHost, tr webhooks.Trigger) {
	t.Helper()
	tr.Action = "deploy"
	if got := run(d, tr, "first"); got.Outcome != "success" {
		t.Fatalf("first deploy: %+v", got)
	}
	host.existing, host.applies = []*agentapi.Container{exampleContainer("web", "running", "Up 1 hour")}, 0
}

// scheduled is the item of a one-step routine, run by its schedule.
func scheduled(t *testing.T, s *Server, tr webhooks.Trigger, action string) routines.Item {
	m := step(tr, action).On[0]
	return routineDoes{s}.Schedule(t.Context(), routines.Routine{ID: "rtn_test", Name: "nightly"}, m,
		routines.Item{Action: action, ID: m.Stack}, routines.Before{}, func(routines.Item) bool { return true })
}

// A host without deploy access says so at the plan, and nothing is sent.
func TestRoutineOnAReadOnlyHost(t *testing.T) {
	t.Parallel()
	s, _, host, tr := hostAutomationRig(t)
	host.readOnly = true
	got := planRoutine(t, s, saveSteps(t, s, step(tr, routines.Restart)))
	if got.State != routines.Blocked || got.Items[0].State != routines.Refused || got.Items[0].Words == "" || host.applies != 0 {
		t.Fatalf("%+v applies=%d", got, host.applies)
	}
}

// A stack with no snapshot block has no backup while nobody chose its job.
func TestRoutineRefusesAStackWithNoBackup(t *testing.T) {
	t.Parallel()
	s, st, _, _ := dispatcherServer(t)
	lab, err := hosttest.NewLab(t.TempDir())
	testutil.OK(t, err)
	t.Cleanup(lab.Close)
	job := &agentapi.JobStatus{Name: "backup", Manual: true, Schedule: &agentapi.JobSchedule{At: "03:00", Zone: "UTC"}}
	h := &hosttest.DeployHost{Images: []*agentapi.PlannedImage{{Services: []string{"web"}, Jobs: []string{"backup"}}}, Jobs: &agentapi.Jobs{Known: true, Items: []*agentapi.JobStatus{job}}}
	s = remake(t, s, pairedWith(&hosttest.DeployDir{Host: h, Listed: []hosts.Host{{ID: "h1", Name: "edge", Connected: true}}}, lab.Manager()))
	testutil.OK(t, st.SetHost("example", "h1"))
	if out, err := s.deploys.Run(t.Context(), "example", "admin", hostdeploy.ActionUp, "", nil); err != nil || !out.Record.Final() {
		t.Fatalf("%v %+v", err, out.Record)
	}
	stack, err := st.Get("example")
	testutil.OK(t, err)
	member := routines.Target{Stack: "example", Name: "example", Identity: webhookStackID(stack), TargetID: hostTargetID("h1")}
	applies := h.Applies
	got := routineDoes{s}.Plan(t.Context(), planner, member, routines.Item{Action: routines.Backup, ID: "example"}, routines.Before{})
	if got.State != routines.Refused || got.Reason != "no_backup" || h.Applies != applies {
		t.Fatalf("%+v", got)
	}
}

// A routine backs a stack up as "Backup" does it: its chosen job, followed until
// that has ended, else a save of its data.
func TestRoutineBacksUpByTheRecipe(t *testing.T) {
	t.Parallel()
	s, st, _, _ := dispatcherServer(t)
	lab, err := hosttest.NewLab(t.TempDir())
	testutil.OK(t, err)
	t.Cleanup(lab.Close)
	at := &agentapi.JobSchedule{At: "03:00", Zone: "UTC"}
	h := &hosttest.DeployHost{Images: []*agentapi.PlannedImage{{Services: []string{"web"}, Jobs: []string{"backup"}, Snapshots: []string{"web"}}}}
	s = remake(t, s, pairedWith(&hosttest.DeployDir{Host: h, Listed: []hosts.Host{{ID: "h1", Name: "edge", Connected: true}}}, lab.Manager()))
	testutil.OK(t, st.SetHost("example", "h1"))
	if out, err := s.deploys.Run(t.Context(), "example", "admin", hostdeploy.ActionUp, "", nil); err != nil || !out.Record.Final() {
		t.Fatalf("%v %+v", err, out.Record)
	}
	deployed := records(t, s)[0]
	h.Snapshots = []*agentapi.Snapshot{{SnapshotId: deployed.SnapshotID, Stack: "example", Digest: deployed.ArchiveDigest}}
	stack, err := st.Get("example")
	testutil.OK(t, err)
	member := routines.Target{Stack: "example", Name: "example", Identity: webhookStackID(stack), TargetID: hostTargetID("h1")}
	does := routineDoes{s}
	item := routines.Item{Action: routines.Backup, ID: "example"}
	plan := func() routines.Item { return does.Plan(t.Context(), planner, member, item, routines.Before{}) }
	apply := func(planned routines.Item, sent func(string)) routines.Item {
		return does.Apply(t.Context(), planner, member, planned, routines.Before{}, func(it routines.Item) bool { sent(it.RequestID); return true })
	}
	job := &agentapi.JobStatus{Name: "backup", Manual: true, Schedule: at}
	h.Jobs = &agentapi.Jobs{Known: true, Items: []*agentapi.JobStatus{job}}
	// A resume of what is not known to have a schedule reads them.
	testutil.OK(t, s.deploys.ResumeJob(t.Context(), "example", "backup"))
	// A job that nobody chose is not run: the data is saved, as the snapshot
	// block has it without a schedule.
	if got := plan(); got.State != routines.Planned || got.Job != "" || !slices.Equal(got.Changes, []string{"save the stack's data"}) {
		t.Fatalf("not chosen: %+v", got)
	}

	testutil.OK(t, st.SetBackupJob("example", "backup"))
	for state, want := range map[agentapi.JobRunState]routines.State{
		agentapi.JobRunState_JOB_RUN_STATE_SUCCEEDED: routines.Succeeded, agentapi.JobRunState_JOB_RUN_STATE_FAILED: routines.Failed,
		agentapi.JobRunState_JOB_RUN_STATE_STOPPED: routines.Failed, agentapi.JobRunState_JOB_RUN_STATE_UNKNOWN: routines.Unknown,
	} {
		for _, bySchedule := range []bool{false, true} {
			applies, sent := h.Applies, routines.Item{}
			// Started is not ended: read meanwhile, as after a restart, it runs.
			// The ID is written down before the host is asked to start it.
			told := func(id string) {
				h.OnStarted = func() {
					h.OnStarted = nil
					sent = does.Outcome(t.Context(), routines.Item{ID: "example", State: routines.Running, RequestID: id})
					h.Runs[0].State, h.Runs[0].Reason = state, map[bool]string{true: "exited"}[want == routines.Failed]
				}
			}
			var got routines.Item
			if bySchedule {
				got = does.Schedule(t.Context(), routines.Routine{ID: "rtn_test"}, member, item, routines.Before{}, func(it routines.Item) bool { told(it.RequestID); return true })
			} else {
				planned := plan()
				if planned.State != routines.Planned || planned.Job != "backup" || h.Applies != applies {
					t.Fatalf("plan: %+v", planned)
				}
				got = apply(planned, told)
			}
			if got.State != want || sent.State != routines.Running || h.Applies != applies+1 || h.Applied.GetRequest().GetAction() != agentapi.DeployAction_DEPLOY_ACTION_JOB_START {
				t.Fatalf("%v, scheduled %v: %+v, meanwhile %+v", state, bySchedule, got, sent)
			}
			if later := does.Outcome(t.Context(), routines.Item{ID: "example", State: routines.Running, RequestID: got.RequestID}); later.State != want {
				t.Fatalf("%v read later: %+v", state, later)
			}
		}
	}

	planned := plan()
	testutil.OK(t, st.SetBackupJob("example", ""))
	s.deploys.WaitForJobRuns()
	h.Jobs = &agentapi.Jobs{Known: true, Items: []*agentapi.JobStatus{job}, Saves: []*agentapi.DeployedSave{{Service: "web", Schedule: at}}}
	testutil.OK(t, s.deploys.ResumeSave(t.Context(), "example", "web"))
	applies := h.Applies
	if got := apply(planned, func(string) {}); got.State != routines.Refused || got.Reason != webhooks.ReasonTriggerChanged || h.Applies != applies {
		t.Fatalf("another backup than was planned: %+v", got)
	}
	if planned = plan(); planned.State != routines.Planned || !slices.Equal(planned.Changes, []string{"save the stack's data"}) {
		t.Fatalf("plan of a save: %+v", planned)
	}
	// A stack that someone stopped is left so.
	if got := apply(planned, func(string) {}); got.State != routines.Skipped || h.Applies != applies {
		t.Fatalf("nothing runs: %+v", got)
	}
	h.Existing = []*agentapi.Container{exampleContainer("web", "running", "Up 1 hour")}
	h.Steps = []*agentapi.PlannedSnapshot{{Service: "web", Action: "save"}}
	for _, outcome := range []string{"succeeded", "failed"} {
		h.Outcome = hostdeploy.Outcome(outcome)
		if got := apply(planned, func(string) {}); string(got.State) != outcome || h.Applied.GetRequest().GetAction() != agentapi.DeployAction_DEPLOY_ACTION_SAVE {
			t.Fatalf("save that %s: %+v", outcome, got)
		}
	}

	// The reviewed plan of a later step that deploys the stack is still there
	// after a backup of either kind.
	h.Outcome = hostdeploy.OutcomeSucceeded
	backsUpThenDeploys := func(kind string) {
		t.Helper()
		backup := plan()
		deploy := does.Plan(t.Context(), planner, member, routines.Item{Action: routines.Deploy, ID: "example"}, routines.Before{})
		if backup.State != routines.Planned || deploy.State != routines.Planned {
			t.Fatalf("%s: %+v, then %+v", kind, backup, deploy)
		}
		if got := apply(backup, func(string) {}); got.State == routines.Refused {
			t.Fatalf("%s: %+v", kind, got)
		}
		got := does.Apply(t.Context(), planner, member, deploy, routines.Before{Touched: true}, func(routines.Item) bool { return true })
		if got.State != routines.Succeeded {
			t.Fatalf("deploy after %s: %+v", kind, got)
		}
	}
	backsUpThenDeploys("a save")
	h.OnStarted = func() {
		h.OnStarted = nil
		h.Runs[0].State = agentapi.JobRunState_JOB_RUN_STATE_SUCCEEDED
	}
	h.Jobs = &agentapi.Jobs{Known: true, Items: []*agentapi.JobStatus{job}}
	testutil.OK(t, s.deploys.ResumeJob(t.Context(), "example", "backup"))
	testutil.OK(t, st.SetBackupJob("example", "backup"))
	backsUpThenDeploys("a job")
}

// While an agent's source is held a routine does nothing with the stack: not at
// its plan, not at the start of one made before, and not by its schedule.
func TestRoutinesRefuseAHeldStack(t *testing.T) {
	t.Parallel()
	for _, action := range []string{routines.Update, routines.Restart} {
		t.Run(action, func(t *testing.T) {
			s, d, host, tr := hostAutomationRig(t)
			host.images = &agentapi.PlanImages{}
			if action == routines.Update {
				running(t, d, host, tr)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			go s.webhooks.RunTriggers(ctx, d)
			id := saveSteps(t, s, step(tr, action))
			before := planRoutine(t, s, id)
			if before.State != routines.Planned {
				t.Fatalf("a person's own source: %+v", before)
			}

			digest, err := s.Stacks.SourceDigest("example")
			testutil.OK(t, err)
			testutil.OK(t, errors.Join(s.Stacks.MarkAgentSource("example", digest), s.Stacks.WriteFile("example", "compose.pkl", "engine = \"docker\" // agent\n")))
			asked := host.sent()
			refused := func(when string, item routines.Item, reason string) {
				t.Helper()
				if item.State != routines.Refused || item.Reason != reason {
					t.Errorf("%s: %+v", when, item)
				}
			}
			refused("start", sendRoutine(t, s, id, before).Items[0], "files_changed")
			after := planRoutine(t, s, id)
			if after.State != routines.Blocked {
				t.Errorf("plan: %+v", after)
			}
			refused("plan", after.Items[0], agentHeld)
			refused("schedule", scheduled(t, s, tr, action), agentHeld)
			if n := host.sent(); n != asked {
				t.Errorf("the host was asked %d times", n-asked)
			}
		})
	}
}

// A routine does nothing with a stack that is being moved to another host.
func TestRoutinesRefuseAMovingStack(t *testing.T) {
	t.Parallel()
	for _, action := range []string{routines.Update, routines.Restart} {
		t.Run(action, func(t *testing.T) {
			s, d, host, tr := hostAutomationRig(t)
			host.images = &agentapi.PlanImages{}
			if action == routines.Update {
				running(t, d, host, tr)
			}
			id := saveSteps(t, s, step(tr, action))
			before := planRoutine(t, s, id)
			if before.State != routines.Planned {
				t.Fatalf("%+v", before)
			}
			s.deploys.Requests.Moving = func(store.StackID) error { return hostdeploy.ErrStackMoving }
			asked := host.sent()
			if got := sendRoutine(t, s, id, before).Items[0]; got.State != routines.Refused || got.Reason != "stack_moving" {
				t.Errorf("start: %+v", got)
			}
			if after := planRoutine(t, s, id); after.State != routines.Blocked || after.Items[0].Reason != "stack_moving" {
				t.Errorf("plan: %+v", after)
			}
			if n := host.sent(); n != asked {
				t.Errorf("the host was asked %d times", n-asked)
			}
		})
	}
}

// Nor does a routine send a plan of what an agent wrote, whoever made the plan: a
// person presses Apply on the stack's page.
func TestARoutineSendsNoPlanOfAHeldStack(t *testing.T) {
	t.Parallel()
	s, _, host, tr := hostAutomationRig(t)
	id := saveSteps(t, s, step(tr, routines.Restart))
	planned := planRoutine(t, s, id)
	// The same files, marked: what a draft accepted during the plan leaves.
	testutil.OK(t, s.Stacks.MarkAgentSource("example", ""))
	if got := sendRoutine(t, s, id, planned).Items[0]; got.State != routines.Refused || got.Reason != agentHeld || host.applies != 0 {
		t.Errorf("%+v applies=%d", got, host.applies)
	}
}

// An update by a routine leaves a stopped stack stopped, at its plan and again
// right before its turn, on a paired host and on Brine's own machine.
func TestRoutineUpdateLeavesAStoppedStack(t *testing.T) {
	t.Parallel()
	up := exampleContainer("web", "running", "Up 1 hour")
	stopped := exampleContainer("web", "exited", "Exited (0) 1 hour ago")
	crashed := exampleContainer("db", "exited", "Exited (1) 1 hour ago")
	killed := exampleContainer("web", "exited", "Exited (137) 1 hour ago")
	ended := exampleContainer("web", "exited", "Exited (137) 1 hour ago")
	ended.Killed = engine.KilledByStop
	for name, c := range map[string]struct {
		containers []*agentapi.Container
		unlisted   bool
		state      routines.State
		reason     string
		crashed    bool
	}{
		"all stopped":   {containers: []*agentapi.Container{stopped}, state: routines.Skipped, reason: "stopped"},
		"no containers": {state: routines.Skipped, reason: "no_containers"},
		"some stopped":  {containers: []*agentapi.Container{up, exampleContainer("db", "exited", "Exited (0) 1 hour ago")}, state: routines.Succeeded},
		"crashed":       {containers: []*agentapi.Container{stopped, crashed}, state: routines.Succeeded, crashed: true},
		"stop killed":   {containers: []*agentapi.Container{ended}, state: routines.Skipped, reason: "stopped"},
		"was killed":    {containers: []*agentapi.Container{killed}, state: routines.Succeeded, crashed: true},
		"not read":      {unlisted: true, state: routines.Refused, reason: "state_unknown"},
	} {
		for _, local := range []bool{false, true} {
			s, d, host, tr := hostAutomationRig(t)
			if local {
				s, _, _, host = dispatcherServer(t)
				d = s.webhookDispatcher.(*webhookDispatcher)
				stack, err := s.Stacks.Get("example")
				testutil.OK(t, err)
				tr = webhooks.Trigger{Name: "nightly", StackID: webhookStackID(stack), TargetID: d.BackupTargetID(stack), Enabled: true}
			}
			host.images = &agentapi.PlanImages{}
			running(t, d, host, tr)
			host.existing, host.unlisted = c.containers, c.unlisted
			id := saveSteps(t, s, step(tr, routines.Update))
			planned := planRoutine(t, s, id)
			state, applies := c.state, 0
			if c.state == routines.Succeeded {
				state, applies = routines.Planned, 1
			}
			if got := planned.Items[0]; got.State != state || got.Reason != c.reason || got.Crashed != c.crashed {
				t.Errorf("%s local=%t plan: %+v", name, local, got)
				continue
			}
			if applies == 0 {
				if got := scheduled(t, s, tr, routines.Update); got.State != c.state || got.RequestID != "" {
					t.Errorf("%s local=%t scheduled: %+v", name, local, got)
				}
			}
			if c.state != routines.Refused {
				got := sendRoutine(t, s, id, planned)
				if got.Items[0].State != c.state || got.Items[0].Crashed != c.crashed || got.State != routines.Done {
					t.Errorf("%s local=%t: %+v", name, local, got)
				}
			}
			if host.applies != applies {
				t.Errorf("%s local=%t: applies=%d", name, local, host.applies)
			}
		}
	}
}

// What changes between the review and an item's turn counts.
func TestRoutineUpdateJudgesAgainBeforeItsTurn(t *testing.T) {
	t.Parallel()
	up := []*agentapi.Container{exampleContainer("web", "running", "Up 1 hour")}
	stopped := []*agentapi.Container{exampleContainer("web", "exited", "Exited (0) 1 minute ago")}
	s, d, host, tr := hostAutomationRig(t)
	host.images = &agentapi.PlanImages{}
	running(t, d, host, tr)
	id := saveSteps(t, s, step(tr, routines.Update))
	deployed := len(records(t, s))

	planned := planRoutine(t, s, id)
	host.existing = stopped
	if got := sendRoutine(t, s, id, planned).Items[0]; got.State != routines.Skipped || got.RequestID != "" || host.applies != 0 || len(records(t, s)) != deployed {
		t.Errorf("stopped since: %+v applies=%d", got, host.applies)
	}

	planned = planRoutine(t, s, id)
	host.existing = up
	if got := sendRoutine(t, s, id, planned).Items[0]; got.State != routines.Skipped || !strings.Contains(got.Words, "started since") || host.applies != 0 {
		t.Errorf("started since: %+v applies=%d", got, host.applies)
	}

	planned = planRoutine(t, s, id)
	host.unlisted = true
	if got := sendRoutine(t, s, id, planned).Items[0]; got.State != routines.Refused || got.Reason != "state_unknown" || host.applies != 0 {
		t.Errorf("not read: %+v applies=%d", got, host.applies)
	}
}

// So does an update by a schedule or a webhook, with no alert.
func TestTriggeredUpdateLeavesAStoppedStack(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		containers []*agentapi.Container
		unlisted   bool
		reason     string
	}{
		"stopped":       {containers: []*agentapi.Container{exampleContainer("web", "exited", "Exited (143) 1 hour ago")}, reason: webhooks.ReasonStackStopped},
		"no containers": {reason: webhooks.ReasonStackStopped},
		"not read":      {unlisted: true, reason: "host_unavailable"},
		"crashed":       {containers: []*agentapi.Container{exampleContainer("web", "exited", "Exited (1) 1 hour ago")}},
	} {
		for _, schedule := range []*webhooks.DailySchedule{nil, {At: "03:00", Zone: "UTC"}} {
			_, d, host, tr := hostAutomationRig(t)
			host.images = &agentapi.PlanImages{}
			running(t, d, host, tr)
			host.existing, host.unlisted = c.containers, c.unlisted
			tr.Action, tr.Schedule = webhooks.ActionUpdate, schedule
			got := run(d, tr, "second")
			if got.Reason != c.reason || (c.reason == "") != (host.applies == 1) {
				t.Errorf("%s, schedule %t: %+v, applies %d", name, schedule != nil, got, host.applies)
			}
		}
	}
}

// A save of nothing that runs is a skipped item, not a refused one.
func TestASaveOfNothingRunningIsASkippedItem(t *testing.T) {
	t.Parallel()
	got := requestItem(routines.Item{}, webhooks.IncomingRequest{Status: webhooks.StatusRejected, Reason: webhooks.ReasonNothingRunning})
	if got.State != routines.Skipped {
		t.Fatalf("%+v", got)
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
	page := "/web/routines/" + saved.ID
	for _, path := range []string{one + "/plan", one + "/start", one + "/runs/run_x/continue", one + "/runs/run_x/stop", one + "/runs/run_x/answer", page + "/answer"} {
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
	// A routine's address is only the owner's to make and remove.
	for _, path := range []string{page + "/webhook", page + "/webhook/delete"} {
		for name, r := range map[string]*http.Request{
			"signed out": fixtureRequest(http.MethodPost, path, ""),
			"viewer":     api(viewer, true, http.MethodPost, path, ""),
			"deployer":   api(deployer, true, http.MethodPost, path, ""),
			"no CSRF":    api(owner, false, http.MethodPost, path, ""),
		} {
			if code, _ := send(r); code != http.StatusUnauthorized && code != http.StatusForbidden {
				t.Errorf("%s %s: %d", name, path, code)
			}
		}
		// The row of the page says why, and nothing is changed.
		if code, out := send(withToken(token, http.MethodPost, path)); !strings.Contains(out, "signed in with a browser session") {
			t.Errorf("a token %s: %d %s", path, code, out)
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
// continue, stop and answer a routine, and make its webhook.
func routineActs(id, run string) (out []string) {
	api, web := "/api/routines/"+id, "/web/routines/"+id
	return []string{api + "/plan", api + "/start", api + "/runs/" + run + "/continue", api + "/runs/" + run + "/stop", api + "/runs/" + run + "/answer",
		web + "/plan", web + "/start", web + "/continue", web + "/stop", web + "/answer", web + "/webhook", web + "/webhook/delete"}
}

// A token with chosen stacks sees a routine only if all of its stacks are its
// own, and plans, starts, continues, stops and answers none, not even one of
// those.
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
