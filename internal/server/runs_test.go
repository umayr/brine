package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/runs"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

var runner = runs.Person{By: "password", Name: "admin", Via: "cookie"}

// hostRun saves a run of the rig's stack on its host.
func hostRun(t *testing.T, s *Server, tr webhooks.Trigger, action string) runs.Run {
	t.Helper()
	run, err := s.runs.Save(runs.Run{Name: action, Action: action, Stacks: []runs.Member{{Stack: "example", StackID: tr.StackID, TargetID: tr.TargetID}}})
	if err != nil {
		t.Fatal(err)
	}
	return run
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
	if err := s.runs.Start(context.Background(), id, plan, runner, func() bool { return true }); err != nil {
		t.Fatal(err)
	}
	return execution(t, s, id).Steps[0]
}

// A step started by hand is the stack's own reviewed request: planned without
// changing anything, then sent once and recorded in the stack's History.
func TestRunStepIsTheStacksOwnRequest(t *testing.T) {
	for _, action := range []string{runs.Deploy, runs.Update, runs.Restart, runs.Stop, runs.Start} {
		s, _, host, tr := hostAutomationRig(t)
		host.actions = []string{"up", "pull", "restart", "stop", "start", "recover"}
		host.images = &agentapi.PlanImages{}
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
		if len(recs) != 1 || recs[0].RequestID != step.RequestID || !recs[0].Final() {
			t.Fatalf("%s records: %+v", action, recs)
		}
	}
}

// Nothing but a reported success counts as one.
func TestRunStepOutcomes(t *testing.T) {
	for outcome, want := range map[string]string{"failed": runs.Failed, "unknown": runs.Unknown} {
		s, _, host, tr := hostAutomationRig(t)
		host.outcome = outcome
		host.actions = []string{"up", "restart"}
		run := hostRun(t, s, tr, runs.Restart)
		e := planRun(t, s, run.ID)
		if step := startRun(t, s, run.ID, e.ID); step.State != want {
			t.Errorf("outcome %q: %+v", outcome, step)
		}
	}
}

func TestRunStepThatMayNotBeSent(t *testing.T) {
	for name, c := range map[string]struct {
		action        string
		change        func(s *Server)
		state, reason string
	}{
		"files changed": {runs.Restart, func(s *Server) {
			if err := s.store.WriteFile("example", "compose.pkl", "config { engine = \"docker\" }\n// edited\n"); err != nil {
				panic(err)
			}
		}, runs.Refused, "files_changed"},
		"second person": {runs.Update, func(s *Server) {
			if err := s.store.SetApproval("example", true, "admin"); err != nil {
				panic(err)
			}
		}, runs.Waiting, "waiting_for_approval"},
	} {
		s, _, host, tr := hostAutomationRig(t)
		host.actions = []string{"up", "restart"}
		host.images = &agentapi.PlanImages{}
		run := hostRun(t, s, tr, c.action)
		e := planRun(t, s, run.ID)
		c.change(s)
		step := startRun(t, s, run.ID, e.ID)
		if step.State != c.state || step.Reason != c.reason || host.applies != 0 {
			t.Errorf("%s: %+v applies=%d", name, step, host.applies)
		}
	}
}

// A host that cannot do the action says so at the plan, and nothing is sent.
func TestRunOnAHostWithoutTheAction(t *testing.T) {
	s, _, host, tr := hostAutomationRig(t)
	run := hostRun(t, s, tr, runs.Restart)
	e := planRun(t, s, run.ID)
	if e.State != runs.Blocked || e.Steps[0].State != runs.Refused || e.Steps[0].Words == "" || host.applies != 0 {
		t.Fatalf("%+v applies=%d", e, host.applies)
	}
}

// A backup step is "Back up now" by hand, and a scheduled one is queued with the
// stack's own backup schedule. A scheduled restart goes through the same queue.
func TestRunStepsThroughTheQueue(t *testing.T) {
	s, d, host, tr := hostAutomationRig(t)
	host.actions = []string{"up", "job", "restart"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.webhooks.RunTriggers(ctx, d)

	stack, err := s.store.Get("example")
	if err != nil {
		t.Fatal(err)
	}
	run := hostRun(t, s, tr, runs.Backup)
	if e := planRun(t, s, run.ID); e.State != runs.Blocked || e.Steps[0].Reason != "no_backup_schedule" {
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
			if err := s.runs.Delete(run.ID, run.Version); err != nil {
				t.Fatal(err)
			}
		}
		run := hostRun(t, s, tr, action)
		var sent string
		got := steps.Schedule(ctx, run, run.Stacks[0], func(id string) { sent = id })
		if got.State != runs.Succeeded || sent == "" || host.applies != 2+i {
			t.Fatalf("scheduled %s: %+v applies=%d", action, got, host.applies)
		}
	}

	// A stack that moved since the run was saved is left alone.
	moved := runs.Run{ID: "run_moved", Name: "moved", Action: runs.Restart, Stacks: []runs.Member{{Stack: "example", StackID: tr.StackID, TargetID: "local"}}}
	if got := steps.Schedule(ctx, moved, moved.Stacks[0], func(string) {}); got.State != runs.Refused || host.applies != 3 {
		t.Fatalf("moved: %+v applies=%d", got, host.applies)
	}
}

// Who may save, plan and start a run.
func TestRunRequestsAreChecked(t *testing.T) {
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
	good := `{"name":"nightly","action":"restart","stacks":["web"]}`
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
	if code, body := send(api(owner, true, http.MethodPost, "/api/runs", `{"name":"x","action":"restart","stacks":["gone"]}`)); code != http.StatusBadRequest {
		t.Errorf("a stack that is not there: %d %s", code, body)
	}
	token := f.token(t, "ci", auth.RoleOwner)
	scheduled := withToken(token, http.MethodPost, "/api/runs")
	body := `{"name":"x","action":"restart","stacks":["web"],"at":"02:00","zone":"UTC"}`
	scheduled.Body, scheduled.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
	scheduled.Header.Set("Content-Type", "application/json")
	if code, out := send(scheduled); code != http.StatusForbidden {
		t.Errorf("a token set a schedule: %d %s", code, out)
	}

	if code, out := send(f.post(owner, "/web/runs", url.Values{"name": {"nightly"}, "action": {"restart"}, "stacks": {"web"}})); code != http.StatusSeeOther {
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
	for _, action := range []string{runs.Update, runs.Restart, runs.Backup} {
		t.Run(action, func(t *testing.T) {
			s, d, host, tr := hostAutomationRig(t)
			host.actions, host.images = []string{"up", "pull", "restart", "job", "recover"}, &agentapi.PlanImages{}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			go s.webhooks.RunTriggers(ctx, d)
			stack, err := s.store.Get("example")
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

			agents := s.store.(store.AgentSources)
			digest, err := agents.SourceDigest("example")
			if err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(agents.MarkAgentSource("example", digest), s.store.WriteFile("example", "compose.pkl", "config { engine = \"docker\" } // agent\n")); err != nil {
				t.Fatal(err)
			}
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
	for _, action := range []string{runs.Update, runs.Restart} {
		t.Run(action, func(t *testing.T) {
			s, _, host, tr := hostAutomationRig(t)
			host.actions, host.images = []string{"up", "pull", "restart", "recover"}, &agentapi.PlanImages{}
			run := hostRun(t, s, tr, action)
			before := planRun(t, s, run.ID)
			if before.State != runs.Planned {
				t.Fatalf("%+v", before)
			}
			s.hostDeploys().Moving = func(string) error { return hostdeploy.ErrStackMoving }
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
	s, _, host, tr := hostAutomationRig(t)
	host.actions = []string{"up", "restart"}
	run := hostRun(t, s, tr, runs.Restart)
	e := planRun(t, s, run.ID)
	// The same files, marked: what a draft accepted during the plan leaves.
	if err := s.store.(store.AgentSources).MarkAgentSource("example", ""); err != nil {
		t.Fatal(err)
	}
	if step := startRun(t, s, run.ID, e.ID); step.State != runs.Refused || step.Reason != agentHeld || host.applies != 0 {
		t.Errorf("%+v applies=%d", step, host.applies)
	}
}
