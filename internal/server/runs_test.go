package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/runs"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

var runner = runs.Person{By: "password", Name: "admin", Via: "cookie"}

// hostRun saves a run of the rig's stack on its host.
func hostRun(t *testing.T, s *Server, tr webhooks.Trigger, action string) runs.Run {
	t.Helper()
	run, err := s.runs.Save(runs.Run{Name: action, Action: action, Stacks: []runs.Member{{Stack: "example", Identity: tr.StackID, TargetID: tr.TargetID}}})
	if err != nil {
		t.Fatal(err)
	}
	return run
}

// running deploys the rig's stack once and has its host list it as running, so
// that an update by a run has a stack to update.
func running(t *testing.T, d *webhookDispatcher, host *syntheticHost, tr webhooks.Trigger) {
	t.Helper()
	tr.Action = "deploy"
	if got := run(d, tr, "first"); got.Outcome != "success" {
		t.Fatalf("first deploy: %+v", got)
	}
	host.existing, host.applies = []*agentapi.Container{exampleContainer("web", "running", "Up 1 hour")}, 0
}

// execution is the newest execution of a run once nothing is working on it.
func execution(t *testing.T, s *Server, id string) runs.Execution {
	t.Helper()
	s.runs.Wait()
	v, err := s.runs.Get(context.Background(), id)
	if err != nil || len(v.Executions) == 0 {
		t.Fatalf("%v %+v", err, v)
	}
	return v.Executions[0]
}

func planRun(t *testing.T, s *Server, id string) runs.Execution {
	t.Helper()
	if _, err := s.runs.Plan(context.Background(), id, runner); err != nil {
		t.Fatal(err)
	}
	return execution(t, s, id)
}

func startRun(t *testing.T, s *Server, id, plan string) runs.Step {
	t.Helper()
	testutil.OK(t, s.runs.Start(context.Background(), id, plan, runner, func() bool { return true }))
	return execution(t, s, id).Steps[0]
}

// A step started by hand is the stack's own reviewed request: planned without
// changing anything, then sent once and recorded in the stack's History.
func TestRunStepIsTheStacksOwnRequest(t *testing.T) {
	t.Parallel()
	for _, action := range []string{runs.Deploy, runs.Update, runs.Restart, runs.Stop, runs.Start} {
		s, d, host, tr := hostAutomationRig(t)
		host.images = &agentapi.PlanImages{}
		before := 0
		if action == runs.Update {
			running(t, d, host, tr)
			before = 1
		}
		run := hostRun(t, s, tr, action)
		e := planRun(t, s, run.ID)
		if e.State != runs.Planned || e.Steps[0].State != runs.Planned || e.Steps[0].Host != "edge" || host.applies != 0 {
			t.Fatalf("%s plan: %+v applies=%d", action, e, host.applies)
		}
		step := startRun(t, s, run.ID, e.ID)
		if step.State != runs.Succeeded || host.applies != 1 {
			t.Fatalf("%s: %+v applies=%d", action, step, host.applies)
		}
		recs := records(t, s)
		if len(recs) != before+1 || !slices.ContainsFunc(recs, func(r *hostdeploy.Record) bool { return r.RequestID == step.RequestID && r.Final() }) {
			t.Fatalf("%s records: %+v", action, recs)
		}
	}
}

// Nothing but a reported success counts as one.
func TestRunStepOutcomes(t *testing.T) {
	t.Parallel()
	for outcome, want := range map[string]runs.State{"failed": runs.Failed, "unknown": runs.Unknown} {
		s, _, host, tr := hostAutomationRig(t)
		host.outcome = outcome
		run := hostRun(t, s, tr, runs.Restart)
		e := planRun(t, s, run.ID)
		if step := startRun(t, s, run.ID, e.ID); step.State != want {
			t.Errorf("outcome %q: %+v", outcome, step)
		}
	}
}

func TestRunStepThatMayNotBeSent(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		action string
		change func(s *Server)
		state  runs.State
		reason string
	}{
		"files changed": {runs.Restart, func(s *Server) {
			if err := s.Stacks.WriteFile("example", "compose.pkl", "engine = \"docker\"\n// edited\n"); err != nil {
				panic(err)
			}
		}, runs.Refused, "files_changed"},
		"second person": {runs.Update, func(s *Server) {
			if err := s.Stacks.SetApproval("example", true, "admin"); err != nil {
				panic(err)
			}
		}, runs.Waiting, "waiting_for_approval"},
	} {
		s, d, host, tr := hostAutomationRig(t)
		host.images = &agentapi.PlanImages{}
		if c.action == runs.Update {
			running(t, d, host, tr)
		}
		run := hostRun(t, s, tr, c.action)
		e := planRun(t, s, run.ID)
		c.change(s)
		step := startRun(t, s, run.ID, e.ID)
		if step.State != c.state || step.Reason != c.reason || host.applies != 0 {
			t.Errorf("%s: %+v applies=%d", name, step, host.applies)
		}
	}
}

// A host without deploy access says so at the plan, and nothing is sent.
func TestRunOnAReadOnlyHost(t *testing.T) {
	t.Parallel()
	s, _, host, tr := hostAutomationRig(t)
	host.readOnly = true
	run := hostRun(t, s, tr, runs.Restart)
	e := planRun(t, s, run.ID)
	if e.State != runs.Blocked || e.Steps[0].State != runs.Refused || e.Steps[0].Words == "" || host.applies != 0 {
		t.Fatalf("%+v applies=%d", e, host.applies)
	}
}

// A backup step is "Backup" by hand, and a scheduled one is queued with the
// stack's own backup schedule. A scheduled restart goes through the same queue.
func TestRunStepsThroughTheQueue(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	ctx := t.Context()
	go s.webhooks.RunTriggers(ctx, d)

	stack, err := s.Stacks.Get("example")
	if err != nil {
		t.Fatal(err)
	}
	run := hostRun(t, s, tr, runs.Backup)
	if e := planRun(t, s, run.ID); e.State != runs.Blocked || e.Steps[0].Reason != "no_backup" {
		t.Fatalf("no schedule: %+v", e)
	}
	if _, _, err := s.webhooks.SaveTrigger(ctx, webhooks.Trigger{Name: "Backup of example", StackID: tr.StackID, TargetID: d.BackupTargetID(stack), Action: webhooks.ActionBackup, Job: "backup", Enabled: true, Schedule: &webhooks.DailySchedule{At: "03:00", Zone: "UTC"}}); err != nil {
		t.Fatal(err)
	}
	e := planRun(t, s, run.ID)
	if e.State != runs.Planned || e.Steps[0].Job != "backup" || host.applies != 0 {
		t.Fatalf("plan: %+v", e)
	}
	step := startRun(t, s, run.ID, e.ID)
	if step.State != runs.Succeeded || !strings.HasPrefix(step.RequestID, "req_") || host.applies != 1 || host.last.GetJobName() != "backup" {
		t.Fatalf("by hand: %+v applies=%d", step, host.applies)
	}

	steps := runSteps{s}
	for i, action := range []string{runs.Backup, runs.Restart} {
		if i == 0 {
			testutil.OK(t, s.runs.Delete(run.ID, run.Version))
		}
		run := hostRun(t, s, tr, action)
		var sent string
		got := steps.Schedule(ctx, run, run.Stacks[0], func(id string) { sent = id })
		if got.State != runs.Succeeded || sent == "" || host.applies != 2+i {
			t.Fatalf("scheduled %s: %+v applies=%d", action, got, host.applies)
		}
	}

	// A job the recipe no longer has is refused, at the plan and by the schedule.
	recipe := hosttest.FakeRecipe(t, s.Agent.Dill())
	recipe.Jobs(t, "backup")
	member := runs.Member{Stack: "example", Identity: tr.StackID, TargetID: tr.TargetID}
	if got := steps.Plan(ctx, runner, runs.Backup, member); got.State != runs.Planned {
		t.Fatalf("a job the recipe has: %+v", got)
	}
	recipe.Jobs(t, "export")
	nightly := runs.Run{ID: "run_gone", Name: "nightly", Action: runs.Backup, Stacks: []runs.Member{member}}
	for when, got := range map[string]runs.Step{
		"plan":     steps.Plan(ctx, runner, runs.Backup, member),
		"start":    steps.Apply(ctx, runner, runs.Backup, member, runs.Step{State: runs.Planned, Job: "backup"}, func(string) {}),
		"schedule": steps.Schedule(ctx, nightly, member, func(string) {}),
	} {
		if got.State != runs.Refused || got.Words != `The stack has no job "backup".` || host.applies != 3 {
			t.Errorf("a gone job at %s: %+v applies=%d", when, got, host.applies)
		}
	}

	// A stack that moved since the run was saved is left alone.
	moved := runs.Run{ID: "run_moved", Name: "moved", Action: runs.Restart, Stacks: []runs.Member{{Stack: "example", Identity: tr.StackID, TargetID: "local"}}}
	if got := steps.Schedule(ctx, moved, moved.Stacks[0], func(string) {}); got.State != runs.Refused || host.applies != 3 {
		t.Fatalf("moved: %+v applies=%d", got, host.applies)
	}
}

// A stack without a backup schedule of Brine's is backed up by a run as "Backup"
// does it: its chosen job, followed until that has ended, else a save of its data.
func TestRunBacksUpByTheRecipe(t *testing.T) {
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
	member := runs.Member{Stack: "example", Identity: webhookStackID(stack), TargetID: hostTargetID("h1")}
	steps := runSteps{s}
	plan := func() runs.Step { return steps.Plan(t.Context(), runner, runs.Backup, member) }
	job := &agentapi.JobStatus{Name: "backup", Manual: true, Schedule: at}
	h.Jobs = &agentapi.Jobs{Known: true, Items: []*agentapi.JobStatus{job}}
	// A resume of what is not known to have a schedule reads them.
	testutil.OK(t, s.deploys.ResumeJob(t.Context(), "example", "backup"))
	// A scheduled job that nobody chose is no backup.
	if got := plan(); got.State != runs.Refused || got.Reason != "no_backup" {
		t.Fatalf("not chosen: %+v", got)
	}

	testutil.OK(t, st.SetBackupJob("example", "backup"))
	for state, want := range map[agentapi.JobRunState]runs.State{
		agentapi.JobRunState_JOB_RUN_STATE_SUCCEEDED: runs.Succeeded, agentapi.JobRunState_JOB_RUN_STATE_FAILED: runs.Failed,
		agentapi.JobRunState_JOB_RUN_STATE_STOPPED: runs.Failed, agentapi.JobRunState_JOB_RUN_STATE_UNKNOWN: runs.Unknown,
	} {
		for _, scheduled := range []bool{false, true} {
			applies, sent := h.Applies, runs.Step{}
			// Started is not ended: read meanwhile, as after a restart, it runs.
			told := func(id string) {
				sent = steps.Outcome(t.Context(), runs.Step{Stack: "example", ID: "example", State: runs.Running, RequestID: id})
				h.Runs[0].State, h.Runs[0].Reason = state, map[bool]string{true: "exited"}[want == runs.Failed]
			}
			var got runs.Step
			if scheduled {
				got = steps.Schedule(t.Context(), runs.Run{Action: runs.Backup}, member, told)
			} else {
				planned := plan()
				if planned.State != runs.Planned || planned.Job != "backup" || h.Applies != applies {
					t.Fatalf("plan: %+v", planned)
				}
				got = steps.Apply(t.Context(), runner, runs.Backup, member, planned, told)
			}
			if got.State != want || sent.State != runs.Running || h.Applies != applies+1 || h.Applied.GetRequest().GetAction() != agentapi.DeployAction_DEPLOY_ACTION_JOB_START {
				t.Fatalf("%v, scheduled %v: %+v, meanwhile %+v", state, scheduled, got, sent)
			}
			if later := steps.Outcome(t.Context(), runs.Step{Stack: "example", ID: "example", State: runs.Running, RequestID: got.RequestID}); later.State != want {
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
	if got := steps.Apply(t.Context(), runner, runs.Backup, member, planned, func(string) {}); got.State != runs.Refused || got.Reason != webhooks.ReasonTriggerChanged || h.Applies != applies {
		t.Fatalf("another backup than was planned: %+v", got)
	}
	if planned = plan(); planned.State != runs.Planned || !slices.Equal(planned.Changes, []string{"save the stack's data"}) {
		t.Fatalf("plan of a save: %+v", planned)
	}
	// A stack that someone stopped is left so.
	if got := steps.Apply(t.Context(), runner, runs.Backup, member, planned, func(string) {}); got.State != runs.Skipped || h.Applies != applies {
		t.Fatalf("nothing runs: %+v", got)
	}
	h.Existing = []*agentapi.Container{exampleContainer("web", "running", "Up 1 hour")}
	h.Steps = []*agentapi.PlannedSnapshot{{Service: "web", Action: "save"}}
	for _, outcome := range []string{"succeeded", "failed"} {
		h.Outcome = hostdeploy.Outcome(outcome)
		if got := steps.Apply(t.Context(), runner, runs.Backup, member, planned, func(string) {}); string(got.State) != outcome || h.Applied.GetRequest().GetAction() != agentapi.DeployAction_DEPLOY_ACTION_SAVE {
			t.Fatalf("save that %s: %+v", outcome, got)
		}
	}
}

// Who may save, plan and start a run.
func TestRunRequestsAreChecked(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	owner := f.owner
	deployer := f.session(t, "sso:deployer", auth.RoleDeployer)
	viewer := f.session(t, "sso:viewer", auth.RoleViewer)
	send := func(r *http.Request) (int, string) {
		w := f.send(r)
		return w.Code, w.Body.String()
	}
	api := func(p principal, csrf bool, method, path, body string) *http.Request {
		r := f.as(p, csrf, method, path)
		r.Body, r.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
		r.Header.Set("Content-Type", "application/json")
		return r
	}
	good := `{"name":"nightly","action":"restart","stacks":["local/web"]}`
	for name, r := range map[string]*http.Request{
		"signed out": fixtureRequest(http.MethodPost, "/api/runs", good),
		"viewer":     api(viewer, true, http.MethodPost, "/api/runs", good),
		"deployer":   api(deployer, true, http.MethodPost, "/api/runs", good),
		"no CSRF":    api(owner, false, http.MethodPost, "/api/runs", good),
	} {
		if code, _ := send(r); code < 300 {
			t.Errorf("%s saved a run: %d", name, code)
		}
	}
	for at, want := range map[string]string{"local/gone": `There is no stack \"local/gone\"."`, "gone": `Write the stack \"gone\" as host/name."`} {
		if code, body := send(api(owner, true, http.MethodPost, "/api/runs", `{"name":"x","action":"restart","stacks":["`+at+`"]}`)); code != http.StatusBadRequest || !strings.Contains(body, want) {
			t.Errorf("%s: %d %s", at, code, body)
		}
	}
	token := f.token(t, "ci", auth.RoleOwner)
	scheduled := withToken(token, http.MethodPost, "/api/runs")
	body := `{"name":"x","action":"restart","stacks":["local/web"],"at":"02:00","zone":"UTC"}`
	scheduled.Body, scheduled.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
	scheduled.Header.Set("Content-Type", "application/json")
	if code, out := send(scheduled); code != http.StatusForbidden {
		t.Errorf("a token set a schedule: %d %s", code, out)
	}

	if code, out := send(f.post(owner, "/web/runs", url.Values{"name": {"nightly"}, "action": {"restart"}, "stack": {"local/web"}})); code != http.StatusSeeOther {
		t.Fatalf("save: %d %s", code, out)
	}
	all, err := f.s.runs.List()
	if err != nil || len(all) != 1 {
		t.Fatal(err, all)
	}
	id := all[0].ID
	for _, path := range []string{"/runs", "/runs/" + id, "/web/runs/" + id, "/api/runs", "/api/runs/" + id} {
		if code, out := send(f.as(viewer, false, http.MethodGet, path)); code != http.StatusOK || strings.Contains(out, sourceSentinel) || strings.Contains(out, valueSentinel) {
			t.Errorf("viewer %s: %d", path, code)
		}
		if code, _ := send(fixtureRequest(http.MethodGet, path, "")); code < 300 {
			t.Errorf("signed out %s: %d", path, code)
		}
	}
	for _, action := range []string{"plan", "start", "delete"} {
		path := "/web/runs/" + id + "/" + action
		for name, r := range map[string]*http.Request{"viewer": f.post(viewer, path, nil), "no CSRF": f.as(owner, false, http.MethodPost, path)} {
			if code, _ := send(r); code < 400 {
				t.Errorf("%s %s: %d", name, action, code)
			}
		}
	}
	// A plan is started only by who made it.
	if code, out := send(f.post(deployer, "/web/runs/"+id+"/plan", nil)); code != http.StatusSeeOther {
		t.Fatalf("plan: %d %s", code, out)
	}
	e := execution(t, f.s, id)
	if code, out := send(f.post(owner, "/web/runs/"+id+"/start", url.Values{"execution": {e.ID}})); code != http.StatusConflict {
		t.Errorf("another person's plan: %d %s", code, out)
	}
}

// While an agent's source is held a run does nothing with the stack: not at its
// plan, not at the start of one made before, and not by its schedule.
func TestRunsRefuseAHeldStack(t *testing.T) {
	t.Parallel()
	for _, action := range []string{runs.Update, runs.Restart, runs.Backup} {
		t.Run(action, func(t *testing.T) {
			s, d, host, tr := hostAutomationRig(t)
			host.images = &agentapi.PlanImages{}
			if action == runs.Update {
				running(t, d, host, tr)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			go s.webhooks.RunTriggers(ctx, d)
			stack, err := s.Stacks.Get("example")
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := s.webhooks.SaveTrigger(ctx, webhooks.Trigger{Name: "Backup of example", StackID: tr.StackID, TargetID: d.BackupTargetID(stack), Action: webhooks.ActionBackup, Job: "backup", Enabled: true, Schedule: &webhooks.DailySchedule{At: "03:00", Zone: "UTC"}}); err != nil {
				t.Fatal(err)
			}
			run := hostRun(t, s, tr, action)
			before := planRun(t, s, run.ID)
			if before.State != runs.Planned {
				t.Fatalf("a person's own source: %+v", before)
			}

			agents := s.Stacks
			digest, err := agents.SourceDigest("example")
			if err != nil {
				t.Fatal(err)
			}
			testutil.OK(t, errors.Join(agents.MarkAgentSource("example", digest), s.Stacks.WriteFile("example", "compose.pkl", "engine = \"docker\" // agent\n")))
			asked := host.sent()
			refused := func(when string, step runs.Step, reason string) {
				t.Helper()
				if step.State != runs.Refused || step.Reason != reason {
					t.Errorf("%s: %+v", when, step)
				}
			}
			why := agentHeld
			if action != runs.Backup {
				why = "files_changed"
			}
			refused("start", startRun(t, s, run.ID, before.ID), why)
			after := planRun(t, s, run.ID)
			if after.State != runs.Blocked {
				t.Errorf("plan: %+v", after)
			}
			refused("plan", after.Steps[0], agentHeld)
			refused("schedule", runSteps{s}.Schedule(ctx, run, run.Stacks[0], func(string) {}), agentHeld)
			if n := host.sent(); n != asked {
				t.Errorf("the host was asked %d times", n-asked)
			}
		})
	}
}

// A run does nothing with a stack that is being moved to another host.
func TestRunsRefuseAMovingStack(t *testing.T) {
	t.Parallel()
	for _, action := range []string{runs.Update, runs.Restart} {
		t.Run(action, func(t *testing.T) {
			s, d, host, tr := hostAutomationRig(t)
			host.images = &agentapi.PlanImages{}
			if action == runs.Update {
				running(t, d, host, tr)
			}
			run := hostRun(t, s, tr, action)
			before := planRun(t, s, run.ID)
			if before.State != runs.Planned {
				t.Fatalf("%+v", before)
			}
			s.deploys.Requests.Moving = func(store.StackID) error { return hostdeploy.ErrStackMoving }
			asked := host.sent()
			if step := startRun(t, s, run.ID, before.ID); step.State != runs.Refused || step.Reason != "stack_moving" {
				t.Errorf("start: %+v", step)
			}
			if after := planRun(t, s, run.ID); after.State != runs.Blocked || after.Steps[0].Reason != "stack_moving" {
				t.Errorf("plan: %+v", after)
			}
			if n := host.sent(); n != asked {
				t.Errorf("the host was asked %d times", n-asked)
			}
		})
	}
}

// Nor does a run send a plan of what an agent wrote, whoever made the plan: a
// person presses Apply on the stack's page.
func TestARunSendsNoPlanOfAHeldStack(t *testing.T) {
	t.Parallel()
	s, _, host, tr := hostAutomationRig(t)
	run := hostRun(t, s, tr, runs.Restart)
	e := planRun(t, s, run.ID)
	// The same files, marked: what a draft accepted during the plan leaves.
	testutil.OK(t, s.Stacks.MarkAgentSource("example", ""))
	if step := startRun(t, s, run.ID, e.ID); step.State != runs.Refused || step.Reason != agentHeld || host.applies != 0 {
		t.Errorf("%+v applies=%d", step, host.applies)
	}
}

// An update by a run leaves a stopped stack stopped, at its plan and again
// right before its turn, on a paired host and on Brine's own machine.
func TestRunUpdateLeavesAStoppedStack(t *testing.T) {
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
		state      runs.State
		reason     string
		crashed    bool
	}{
		"all stopped":   {containers: []*agentapi.Container{stopped}, state: runs.Skipped, reason: "stopped"},
		"no containers": {state: runs.Skipped, reason: "no_containers"},
		"some stopped":  {containers: []*agentapi.Container{up, exampleContainer("db", "exited", "Exited (0) 1 hour ago")}, state: runs.Succeeded},
		"crashed":       {containers: []*agentapi.Container{stopped, crashed}, state: runs.Succeeded, crashed: true},
		"stop killed":   {containers: []*agentapi.Container{ended}, state: runs.Skipped, reason: "stopped"},
		"was killed":    {containers: []*agentapi.Container{killed}, state: runs.Succeeded, crashed: true},
		"not read":      {unlisted: true, state: runs.Refused, reason: "state_unknown"},
	} {
		for _, local := range []bool{false, true} {
			s, d, host, tr := hostAutomationRig(t)
			if local {
				s, _, _, host = dispatcherServer(t)
				d = s.webhookDispatcher.(*webhookDispatcher)
				stack, err := s.Stacks.Get("example")
				if err != nil {
					t.Fatal(err)
				}
				tr = webhooks.Trigger{Name: "nightly", StackID: webhookStackID(stack), TargetID: d.BackupTargetID(stack), Enabled: true}
			}
			host.images = &agentapi.PlanImages{}
			running(t, d, host, tr)
			host.existing, host.unlisted = c.containers, c.unlisted
			run := hostRun(t, s, tr, runs.Update)
			e := planRun(t, s, run.ID)
			planned, applies := c.state, 0
			if c.state == runs.Succeeded {
				planned, applies = runs.Planned, 1
			}
			if step := e.Steps[0]; step.State != planned || step.Reason != c.reason || step.Crashed != c.crashed {
				t.Errorf("%s local=%t plan: %+v", name, local, step)
				continue
			}
			scheduled := runSteps{s}
			if applies == 0 {
				if got := scheduled.Schedule(t.Context(), run, run.Stacks[0], func(string) {}); got.State != c.state || got.RequestID != "" {
					t.Errorf("%s local=%t scheduled: %+v", name, local, got)
				}
			}
			if c.state != runs.Refused {
				step := startRun(t, s, run.ID, e.ID)
				if step.State != c.state || step.Crashed != c.crashed || execution(t, s, run.ID).State != runs.Done {
					t.Errorf("%s local=%t: %+v", name, local, step)
				}
			}
			if host.applies != applies {
				t.Errorf("%s local=%t: applies=%d", name, local, host.applies)
			}
		}
	}
}

// What changes between the review and a step's turn counts.
func TestRunUpdateJudgesAgainBeforeItsTurn(t *testing.T) {
	t.Parallel()
	up := []*agentapi.Container{exampleContainer("web", "running", "Up 1 hour")}
	stopped := []*agentapi.Container{exampleContainer("web", "exited", "Exited (0) 1 minute ago")}
	s, d, host, tr := hostAutomationRig(t)
	host.images = &agentapi.PlanImages{}
	running(t, d, host, tr)
	run := hostRun(t, s, tr, runs.Update)
	deployed := len(records(t, s))

	e := planRun(t, s, run.ID)
	host.existing = stopped
	if step := startRun(t, s, run.ID, e.ID); step.State != runs.Skipped || step.RequestID != "" || host.applies != 0 || len(records(t, s)) != deployed {
		t.Errorf("stopped since: %+v applies=%d", step, host.applies)
	}

	e = planRun(t, s, run.ID)
	host.existing = up
	if step := startRun(t, s, run.ID, e.ID); step.State != runs.Skipped || !strings.Contains(step.Words, "started since") || host.applies != 0 {
		t.Errorf("started since: %+v applies=%d", step, host.applies)
	}

	e = planRun(t, s, run.ID)
	host.unlisted = true
	if step := startRun(t, s, run.ID, e.ID); step.State != runs.Refused || step.Reason != "state_unknown" || host.applies != 0 {
		t.Errorf("not read: %+v applies=%d", step, host.applies)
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
