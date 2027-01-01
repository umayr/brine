package server

// A routine that asks, goes on after a restart or is started by a webhook.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// signedIn is a context that acts as a session of a person of the provider,
// and who that person is.
func signedIn(t *testing.T, f *heldFixture, name string) (context.Context, routines.Person) {
	t.Helper()
	p := f.held(t, name, auth.Line{All: true, Level: auth.LevelDeploy})
	var ctx context.Context
	f.asPerson(p, "/settings/tokens", nil, func(r *http.Request) { ctx = context.WithoutCancel(r.Context()) })
	who, _, ok := auth.Who(ctx)
	if !ok || who == "" || who == auth.LocalOwner {
		t.Fatalf("no person signed in: %q", who)
	}
	return ctx, routines.Person{By: who, Name: name}
}

func TestWhoMayAnswerARoutineAndGiveItAWebhook(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	deployer := f.session(t, "sso:deployer", auth.RoleDeployer)
	viewer := f.session(t, "sso:viewer", auth.RoleViewer)
	token := f.token(t, "ci", auth.RoleOwner)
	r, err := f.s.routines.Save(routines.Routine{Name: "nightly", Steps: []routines.Step{{Action: routines.Restart,
		On: []routines.Target{{Stack: "web", Name: "web", Identity: "id", TargetID: "local"}}}}})
	testutil.OK(t, err)
	answer, hook := "/api/routines/"+r.ID+"/runs/run_x/answer", "/api/routines/"+r.ID+"/webhook"
	content := `{"answer":"skip","item":0,"question":1}`
	send := func(r *http.Request) (int, string) {
		r.Body, r.ContentLength = io.NopCloser(strings.NewReader(content)), int64(len(content))
		r.Header.Set("Content-Type", "application/json")
		w := f.send(r)
		return w.Code, w.Body.String()
	}
	for name, req := range map[string]*http.Request{
		"signed out": fixtureRequest(http.MethodPost, answer, ""),
		"viewer":     f.as(viewer, true, http.MethodPost, answer),
		"no CSRF":    f.as(deployer, false, http.MethodPost, answer),
	} {
		if code, out := send(req); code != http.StatusUnauthorized && code != http.StatusForbidden {
			t.Errorf("%s answered: %d %s", name, code, out)
		}
	}
	if code, out := send(f.as(deployer, true, http.MethodPost, answer)); code != http.StatusNotFound {
		t.Errorf("an answer to no run: %d %s", code, out)
	}
	for _, method := range []string{http.MethodPost, http.MethodDelete} {
		for name, req := range map[string]*http.Request{
			"signed out": fixtureRequest(method, hook, ""),
			"viewer":     f.as(viewer, true, method, hook),
			"deployer":   f.as(deployer, true, method, hook),
			"no CSRF":    f.as(f.owner, false, method, hook),
			"a token":    withToken(token, method, hook),
		} {
			if code, out := send(req); code != http.StatusUnauthorized && code != http.StatusForbidden {
				t.Errorf("%s, %s of a webhook: %d %s", name, method, code, out)
			}
		}
	}
	if got, err := f.s.webhooks.RoutineHook(t.Context(), r.ID); err != nil || got != nil {
		t.Errorf("a webhook was made: %+v %v", got, err)
	}
	// A stack that takes nothing by itself takes nothing by a webhook.
	if code, out := send(f.as(f.owner, true, http.MethodPost, hook)); code != http.StatusBadRequest {
		t.Errorf("a webhook over a stack that takes no schedule: %d %s", code, out)
	}
	// A routine with one is not changed or removed by a token.
	_, _, err = f.s.webhooks.AddRoutineHook(t.Context(), r.ID, r.Name)
	testutil.OK(t, err)
	content = `{"name":"nightly","version":1,"steps":[{"action":"stop","on":["local/web"]}]}`
	for method, req := range map[string]*http.Request{
		"PUT":    withToken(token, http.MethodPut, "/api/routines/"+r.ID),
		"DELETE": withToken(token, http.MethodDelete, "/api/routines/"+r.ID+"?version=1"),
	} {
		if code, out := send(req); code != http.StatusForbidden {
			t.Errorf("a token's %s of a routine with a webhook: %d %s", method, code, out)
		}
	}
	// Only an owner is told the address, and it is not among the stacks'.
	for who, p := range map[string]principal{"owner": f.owner, "deployer": deployer} {
		w := f.send(f.as(p, false, http.MethodGet, "/api/routines/"+r.ID))
		if told := strings.Contains(w.Body.String(), "/hooks/trg_"); w.Code != 200 || told != (who == "owner") {
			t.Errorf("%s: %d %s", who, w.Code, w.Body)
		}
	}
	if all, err := f.s.webhooks.Triggers(t.Context()); err != nil || len(all) != 0 {
		t.Errorf("listed with the stacks' triggers: %+v %v", all, err)
	}
	if code, out := send(f.as(f.owner, true, http.MethodDelete, "/api/routines/"+r.ID+"?version=1")); code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", code, out)
	}
	if got, err := f.s.webhooks.RoutineHook(t.Context(), r.ID); err != nil || got != nil {
		t.Errorf("the webhook outlived its routine: %+v %v", got, err)
	}
}

// Whoever answers is not the second person of what another planned: theirs is
// planned again as their own, which they cannot approve.
func TestAnAnswerApprovesNothing(t *testing.T) {
	t.Parallel()
	f := newHeldFixture(t)
	s, _, host, tr := hostAutomationRig(t)
	host.images = &agentapi.PlanImages{}
	testutil.OK(t, s.Stacks.SetApproval("example", true, "admin"))
	first := step(tr, routines.Restart)
	first.OnFailure = routines.Ask
	id := saveSteps(t, s, first, step(tr, routines.Deploy))
	ada, who := signedIn(t, f, "ada")
	bob, other := signedIn(t, f, "bob")
	_, err := s.routines.Plan(ada, id, who)
	testutil.OK(t, err)
	planned := newestRun(t, s, id)
	// The first item is refused without anything sent, so that the deploy's plan
	// is still of what is there.
	may := false
	testutil.OK(t, s.routines.Start(ada, id, planned.ID, who, func() bool { was := may; may = true; return was }))
	run := newestRun(t, s, id)
	if run.State != routines.Asking {
		t.Fatalf("%s %v", run.State, itemStates(run))
	}
	testutil.OK(t, s.routines.Answer(bob, id, run.ID, run.Question, routines.Skip, other, func() bool { return true }))
	got := newestRun(t, s, id)
	if got.Items[1].State != routines.Waiting || host.applies != 0 {
		t.Fatalf("another's answer sent the deploy: %v applies=%d", itemStates(got), host.applies)
	}
	for _, rec := range records(t, s) {
		if rec.ApprovedBy != "" {
			t.Errorf("approved by %q", rec.ApprovedBy)
		}
	}
}

func TestRoutineTriedAgain(t *testing.T) {
	t.Parallel()
	s, _, host, tr := hostAutomationRig(t)
	host.images, host.outcome = &agentapi.PlanImages{}, "failed"
	first := step(tr, routines.Deploy)
	first.OnFailure = routines.Ask
	id := saveSteps(t, s, first)
	run := sendRoutine(t, s, id, planRoutine(t, s, id))
	if run.State != routines.Asking || run.Items[0].State != routines.Failed {
		t.Fatalf("%s %v", run.State, itemStates(run))
	}
	answer := func(run routines.Run) routines.Run {
		testutil.OK(t, s.routines.Answer(t.Context(), id, run.ID, run.Question, routines.Again, planner, func() bool { return true }))
		return newestRun(t, s, id)
	}
	// What it would do has changed: it is refused and asks again.
	host.pull = "nginx:2"
	run = answer(run)
	if run.State != routines.Asking || run.Items[0].Reason != "plan_changed" || host.applies != 1 {
		t.Fatalf("changed: %s %v applies=%d", run.State, itemStates(run), host.applies)
	}
	// It is as reviewed again.
	host.pull, host.outcome = "", "succeeded"
	run = answer(run)
	if run.State != routines.Done || host.applies != 2 {
		t.Fatalf("%s %v applies=%d", run.State, itemStates(run), host.applies)
	}
}

// interrupted writes the planned run as Brine would have left it in the middle
// of its first item, and opens it again.
func interrupted(t *testing.T, s *Server, grant map[string]any) {
	t.Helper()
	path := filepath.Join(s.Config.DataDir, "routines.json")
	data, err := os.ReadFile(path)
	testutil.OK(t, err)
	var all []map[string]any
	testutil.OK(t, json.Unmarshal(data, &all))
	run := all[0]["runs"].([]any)[0].(map[string]any)
	run["state"] = "running"
	run["person"].(map[string]any)["Grant"] = grant
	run["items"].([]any)[0].(map[string]any)["state"] = "running"
	data, err = json.Marshal(all)
	testutil.OK(t, err)
	testutil.OK(t, os.WriteFile(path, data, 0o600))
	s.routines = routines.Open(path, routineDoes{s})
	t.Cleanup(func() { s.routines.Stop(); s.routines.Wait() })
}

func TestRoutineGoesOnAfterARestart(t *testing.T) {
	t.Parallel()
	owner := map[string]any{"method": "cookie", "user": "admin"}
	for name, c := range map[string]struct {
		grant  map[string]any
		change func(*testing.T, *Server, []*hostdeploy.Record)
		run    routines.State
		item   string
		sends  int
	}{
		"as whoever started it": {grant: owner, run: routines.Done, item: "succeeded ", sends: 2},
		"a token that is gone": {grant: map[string]any{"method": "bearer", "user": "admin", "token": "tok_gone", "person": "sso:gone"},
			run: routines.Interrupted, item: "not_run "},
		"no one's standing kept": {grant: map[string]any{}, run: routines.Interrupted, item: "not_run "},
		"the plan is gone": {grant: owner, run: routines.Failed, item: "succeeded ", sends: 1,
			change: func(t *testing.T, s *Server, recs []*hostdeploy.Record) {
				testutil.OK(t, hostdeploy.NewStore(filepath.Join(s.Config.DataDir, "host-deploys")).Delete(recs[1]))
			}},
		"the plan expired": {grant: owner, run: routines.Failed, item: "refused plan_expired",
			change: func(t *testing.T, s *Server, recs []*hostdeploy.Record) {
				for _, rec := range recs {
					rec.CreatedAt = time.Now().Add(-30 * 24 * time.Hour)
					testutil.OK(t, hostdeploy.NewStore(filepath.Join(s.Config.DataDir, "host-deploys")).Save(rec))
				}
			}},
	} {
		s, _, host, tr := hostAutomationRig(t)
		host.images = &agentapi.PlanImages{}
		s.Auth = withStack(t).authn
		id := saveSteps(t, s, step(tr, routines.Restart), step(tr, routines.Stop))
		planned := planRoutine(t, s, id)
		if c.change != nil {
			byID := map[string]*hostdeploy.Record{}
			for _, rec := range records(t, s) {
				byID[rec.RequestID] = rec
			}
			c.change(t, s, []*hostdeploy.Record{byID[planned.Items[0].RequestID], byID[planned.Items[1].RequestID]})
		}
		interrupted(t, s, c.grant)
		s.routines.Resume(t.Context())
		got := newestRun(t, s, id)
		if got.State != c.run || itemStates(got)[0] != c.item || host.applies != c.sends {
			t.Errorf("%s: %s %v applies=%d", name, got.State, itemStates(got), host.applies)
		}
	}
}

func TestRoutineStartedByAWebhook(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	host.images = &agentapi.PlanImages{}
	running(t, d, host, tr)
	go s.webhooks.RunTriggers(t.Context(), d)
	id := saveSteps(t, s, step(tr, routines.Restart))
	hook, secret, err := s.webhooks.AddRoutineHook(t.Context(), id, "nightly")
	testutil.OK(t, err)
	if _, _, err := s.webhooks.AddRoutineHook(t.Context(), id, "nightly"); err == nil {
		t.Error("a second address")
	}
	deliver := func(key, delivery string) (int, string) {
		body := `{"id":"` + delivery + `"}`
		at := strconv.FormatInt(time.Now().Unix(), 10)
		r := httptest.NewRequest("POST", "/hooks/"+hook.ID, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Brine-Timestamp", at)
		r.Header.Set("Brine-Signature", webhooks.Sign([]byte(key), at, []byte(body)))
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	runs := func() int {
		s.routines.Wait()
		v, err := s.routines.Get(t.Context(), id)
		testutil.OK(t, err)
		return len(v.Runs)
	}
	if code, out := deliver("wrong", "one"); code != http.StatusUnauthorized || runs() != 0 {
		t.Fatalf("a wrong signature: %d %s", code, out)
	}
	code, first := deliver(secret, "one")
	if code != http.StatusAccepted || !strings.Contains(first, `"run":"run_`) {
		t.Fatalf("%d %s", code, first)
	}
	got := newestRun(t, s, id)
	if got.State != routines.Done || got.Cause != routines.ByWebhook || host.applies != 1 {
		t.Fatalf("%+v applies=%d", got, host.applies)
	}
	// The same delivery starts nothing again.
	if code, out := deliver(secret, "one"); code != http.StatusAccepted || out != first || runs() != 1 {
		t.Errorf("again: %d %s", code, out)
	}
	if listed, err := s.webhooks.Requests(t.Context(), ""); err != nil || len(listed) != 1 || listed[0].Binding.Action != "restart" {
		t.Errorf("requests: %+v %v", listed, err)
	}

	// While a run is under way, one that asks too, it is refused, and the same
	// delivery may be sent again later.
	r, err := s.routines.List()
	testutil.OK(t, err)
	asks := r[0].Routine
	asks.Steps[0].OnFailure = routines.Ask
	_, err = s.routines.Save(asks)
	testutil.OK(t, err)
	host.outcome = "failed"
	if code, out := deliver(secret, "two"); code != http.StatusAccepted {
		t.Fatalf("%d %s", code, out)
	}
	asking := newestRun(t, s, id)
	if asking.State != routines.Asking {
		t.Fatalf("%s %v", asking.State, itemStates(asking))
	}
	if code, out := deliver(secret, "three"); code != http.StatusConflict || runs() != 2 {
		t.Errorf("while it asks: %d %s", code, out)
	}
	testutil.OK(t, s.routines.Halt(id, asking.ID))
	host.outcome = "succeeded"
	if code, out := deliver(secret, "three"); code != http.StatusAccepted || runs() != 3 {
		t.Errorf("after: %d %s", code, out)
	}

	testutil.OK(t, s.webhooks.DeleteRoutineHook(t.Context(), id))
	if code, out := deliver(secret, "five"); code != http.StatusUnauthorized || runs() != 3 {
		t.Errorf("a removed address: %d %s", code, out)
	}
}

// writeRuns gives the first saved routine these runs, as a restart reads them.
func writeRuns(t *testing.T, f *classFixture, runs []routines.Run) {
	t.Helper()
	path := filepath.Join(f.s.Config.DataDir, "routines.json")
	data, err := os.ReadFile(path)
	testutil.OK(t, err)
	var all []map[string]any
	testutil.OK(t, json.Unmarshal(data, &all))
	all[0]["runs"] = runs
	data, err = json.Marshal(all)
	testutil.OK(t, err)
	testutil.OK(t, os.WriteFile(path, data, 0o600))
	f.s = remake(t, f.s, func(*Deps) {})
}

func TestARoutineThatAsksNeedsAttention(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	stack, err := f.s.Stacks.Get("web")
	testutil.OK(t, err)
	r, err := f.s.routines.Save(routines.Routine{Name: "nightly", Steps: []routines.Step{{Action: routines.Restart,
		On: []routines.Target{{Stack: "web", Name: "web", Identity: string(stack.ID), TargetID: "local"}}}}})
	testutil.OK(t, err)
	writeRuns(t, f, []routines.Run{{ID: "run_1", Cause: routines.ByPerson, State: routines.Asking, Question: routines.Question{Number: 1},
		Items: []routines.Item{{ID: stack.ID, Stack: "web", State: routines.Failed, Ended: time.Now()}}}})
	told := func() string { return f.send(f.as(f.owner, true, http.MethodGet, "/api/attention")).Body.String() }
	if got := told(); !strings.Contains(got, `"routine_waiting"`) || !strings.Contains(got, "nightly stopped here") {
		t.Fatalf("while it waits: %s", got)
	}
	testutil.OK(t, f.s.routines.Answer(t.Context(), r.ID, "run_1", routines.Question{Number: 1}, routines.End, planner, func() bool { return true }))
	if got := told(); strings.Contains(got, `"routine_waiting"`) {
		t.Fatalf("answered: %s", got)
	}
}

// The page of a routine is of its run that asks, whatever came after it.
func TestTheRunThatAsksIsShownBeforeASkippedTime(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	stack, err := f.s.Stacks.Get("web")
	testutil.OK(t, err)
	r, err := f.s.routines.Save(routines.Routine{Name: "nightly", Steps: []routines.Step{{Action: routines.Restart,
		On: []routines.Target{{Stack: "web", Name: "web", Identity: string(stack.ID), TargetID: "local"}}}}})
	testutil.OK(t, err)
	items := []routines.Item{{ID: stack.ID, Stack: "web", State: routines.Failed, Ended: time.Now()}}
	writeRuns(t, f, []routines.Run{
		{ID: "run_2", Version: 1, Cause: routines.BySchedule, State: routines.Skipped, Reason: "schedule_busy", At: time.Now()},
		{ID: "run_1", Version: 1, Cause: routines.ByPerson, State: routines.Asking, Question: routines.Question{Number: 1}, At: time.Now(), Items: items},
	})
	page := f.send(f.as(f.owner, true, http.MethodGet, "/web/routines/"+r.ID)).Body.String()
	for _, want := range []string{`id="routine-again"`, `name="run" value="run_1"`, "data-routine-poll"} {
		if !strings.Contains(page, want) {
			t.Errorf("no %s in %s", want, page)
		}
	}
}

// Stop takes a step that is only queued off the queue: it is not run later.
func TestStopCancelsAQueuedStep(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	host.images = &agentapi.PlanImages{}
	running(t, d, host, tr)
	id := saveSteps(t, s, step(tr, routines.Restart), step(tr, routines.Stop))
	// Nothing takes from the queue yet.
	_, err := s.routines.Webhook(id)
	testutil.OK(t, err)
	var run routines.Run
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		v, err := s.routines.List()
		testutil.OK(t, err)
		run = v[0].Runs[0]
		if queued, err := s.webhooks.Requests(t.Context(), ""); err == nil && len(queued) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("nothing was queued")
		}
	}
	testutil.OK(t, s.routines.Halt(id, run.ID))
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go s.webhooks.RunTriggers(ctx, d)
	s.routines.Wait()
	got := newestRun(t, s, id)
	if got.State != routines.Stopped || got.Items[0].State != routines.NotRun || got.Items[1].State != routines.NotRun || host.applies != 0 {
		t.Fatalf("%s %v applies=%d", got.State, itemStates(got), host.applies)
	}
}

// A stop that lands as a step is being queued cancels it too.
func TestAStopWhileAStepIsQueuedCancelsIt(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	host.images = &agentapi.PlanImages{}
	running(t, d, host, tr)
	m, asked := step(tr, routines.Restart).On[0], 0
	got := routineDoes{s}.Schedule(t.Context(), routines.Routine{ID: "rtn_test", Name: "nightly"}, m,
		routines.Item{Action: routines.Restart, ID: m.Stack}, routines.Before{},
		func(routines.Item) bool { asked++; return asked == 1 })
	if got.State != routines.NotRun || got.RequestID != "" {
		t.Fatalf("%+v", got)
	}
}

// Try again and a second person's approval fit together: one plan waits at
// most, and one that was approved and deployed is the item's, not planned again.
func TestTryAgainAndASecondPersonsApproval(t *testing.T) {
	t.Parallel()
	f := newHeldFixture(t)
	bob, other := signedIn(t, f, "bob")
	for _, c := range []struct {
		name, outcome string
		unattended    bool
		run           routines.State
		item          routines.State
	}{
		{"started by hand", "succeeded", false, routines.Done, routines.Succeeded},
		{"started by a webhook", "succeeded", true, routines.Done, routines.Succeeded},
		{"the approved deploy failed", "failed", true, routines.Asking, routines.Failed},
	} {
		s, d, host, tr := hostAutomationRig(t)
		host.images, host.outcome = &agentapi.PlanImages{}, c.outcome
		testutil.OK(t, s.Stacks.SetApproval("example", true, "admin"))
		go s.webhooks.RunTriggers(t.Context(), d)
		deploy := step(tr, routines.Deploy)
		deploy.OnFailure = routines.Ask
		id := saveSteps(t, s, deploy)
		if c.unattended {
			_, err := s.routines.Webhook(id)
			testutil.OK(t, err)
		} else {
			testutil.OK(t, s.routines.Start(t.Context(), id, planRoutine(t, s, id).ID, planner, func() bool { return true }))
		}
		run := newestRun(t, s, id)
		waiting := func() (ids []string) {
			for _, rec := range records(t, s) {
				if rec.State == hostdeploy.StateReviewed && rec.NeedsSecondPerson() {
					ids = append(ids, rec.RequestID)
				}
			}
			return ids
		}
		again := func() routines.Run {
			testutil.OK(t, s.routines.Answer(t.Context(), id, run.ID, run.Question, routines.Again, planner, func() bool { return true }))
			return newestRun(t, s, id)
		}
		for range 2 {
			if run.State != routines.Asking || run.Items[0].State != routines.Waiting || !slices.Equal(waiting(), []string{run.Items[0].RequestID}) {
				t.Fatalf("%s: %s %v, waiting %v", c.name, run.State, run.Items, waiting())
			}
			run = again()
		}
		plan := run.Items[0].RequestID
		_, err := s.deploys.ApplyStep(bob, "example", other.By, hostdeploy.ActionUp, plan)
		testutil.OK(t, err)
		asked := run.Question.Number
		run = again()
		if run.State != c.run || run.Items[0].State != c.item || run.Items[0].RequestID != plan || host.applies != 1 || len(waiting()) != 0 {
			t.Errorf("%s: %s %+v applies=%d waiting %v", c.name, run.State, run.Items[0], host.applies, waiting())
		}
		if c.run == routines.Asking && run.Question.Number != asked+1 {
			t.Errorf("%s: asks %d after %d", c.name, run.Question.Number, asked)
		}
	}
}

// A run goes on after a restart for whoever may deploy every stack, also where a
// line gives them more on one.
func TestWhoseRunGoesOnAfterARestart(t *testing.T) {
	t.Parallel()
	f := newHeldFixture(t)
	for _, c := range []struct {
		name  string
		lines []auth.Line
		may   bool
	}{
		{"eve", []auth.Line{{All: true, Level: auth.LevelDeploy}, stackLine(f.mine, auth.LevelEdit)}, true},
		{"fay", []auth.Line{{All: true, Level: auth.LevelView}, stackLine(f.mine, auth.LevelDeploy)}, false},
		{"gus", []auth.Line{stackLine(f.mine, auth.LevelDeploy)}, false},
	} {
		var grant auth.Grant
		f.asPerson(f.held(t, c.name, c.lines...), "/settings/tokens", nil, func(r *http.Request) { grant, _ = f.authn.Grant(r.Context()) })
		ctx, ok := f.authn.ResumeAll(t.Context(), grant)
		if role, _ := auth.ContextRole(ctx); ok != c.may || ok && role != auth.RoleDeployer {
			t.Errorf("%s: %v as %v", c.name, ok, role)
		}
	}
}
