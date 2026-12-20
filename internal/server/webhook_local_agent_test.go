package server

import (
	"bytes"
	"context"
	"log"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/webhooks"
)

// localAgentRig is a stack on this machine with a trigger made while its
// automation still ran on the dill program. enable moves it to Brine's own agent.
func localAgentRig(t *testing.T) (s *Server, d *webhookDispatcher, host *syntheticHost, tr webhooks.Trigger, calls string, enable func()) {
	t.Helper()
	s, st, _, calls := dispatcherServer(t)
	d = s.webhookDispatcher.(*webhookDispatcher)
	stack, _ := st.Get("example")
	tr = webhooks.Trigger{Name: "nightly", StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: "deploy", Enabled: true}
	host = &syntheticHost{outcome: "succeeded", actions: []string{"up", "stop", "down"}}
	return s, d, host, tr, calls, func() { s.EnableLocalAgent(host) }
}

func runnerCalls(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

// The target ID is the same with the switch off and on, in both directions, so
// a trigger made either way keeps firing and goes where the switch says.
func TestLocalTriggerKeepsItsTargetAcrossTheSwitch(t *testing.T) {
	s, d, host, tr, calls, enable := localAgentRig(t)
	ctx := context.Background()
	before := d.localTargetID()
	if before == "" || tr.TargetID != before {
		t.Fatalf("target %q", before)
	}
	// Off: the dill program runs it.
	if got := run(d, tr, "off"); got.Status != "completed" || host.applies != 0 || !strings.Contains(runnerCalls(t, calls), " up") {
		t.Fatalf("off: %+v applies=%d calls=%q", got, host.applies, runnerCalls(t, calls))
	}
	// On: the same trigger, the same ID, now through Brine's own agent.
	enable()
	if d.localTargetID() != before {
		t.Fatalf("the target changed: %q -> %q", before, d.localTargetID())
	}
	if err := d.Validate(ctx, tr); err != nil {
		t.Fatal(err)
	}
	ran := strings.Count(runnerCalls(t, calls), "\n")
	got := run(d, tr, "on")
	if got.Status != "completed" || got.Outcome != "success" || host.applies != 1 || strings.Count(runnerCalls(t, calls), "\n") != ran {
		t.Fatalf("on: %+v applies=%d calls=%q", got, host.applies, runnerCalls(t, calls))
	}
	recs := records(t, s)
	if len(recs) != 1 || recs[0].Host != hostdeploy.LocalHost || !strings.HasPrefix(recs[0].Actor, "webhook: ") {
		t.Fatalf("records: %+v", recs)
	}
	// Off again, as after a restart without the switch: it fires the old way.
	s.deployDirectory().local = nil
	if d.localTargetID() != before {
		t.Fatal("the target changed when the switch went off")
	}
	got = run(d, tr, "off-again")
	if got.Status != "completed" || host.applies != 1 {
		t.Fatalf("off again: %+v applies=%d", got, host.applies)
	}
	// A schedule saved with the target keeps it.
	tr.Schedule = &webhooks.DailySchedule{At: "03:00", Zone: "UTC"}
	saved, _, err := s.webhooks.SaveTrigger(ctx, tr)
	if err != nil || saved.TargetID != before {
		t.Fatalf("schedule: %+v %v", saved, err)
	}
}

func TestLocalTriggerPlanAndStopThroughTheAgent(t *testing.T) {
	s, d, host, tr, calls, enable := localAgentRig(t)
	enable()
	tr.Action = "plan"
	if got := run(d, tr, "plan"); got.Status != "completed" || host.plans != 1 || host.applies != 0 || strings.Contains(runnerCalls(t, calls), "plan") {
		t.Fatalf("plan: %+v plans=%d applies=%d", got, host.plans, host.applies)
	}
	if recs := records(t, s); len(recs) != 0 {
		t.Fatalf("a plan saved a review: %+v", recs)
	}
	tr.Action = "stop"
	got := run(d, tr, "stop")
	if got.Status != "completed" || host.applies != 1 || host.last.GetAction() != agentapi.DeployAction_DEPLOY_ACTION_STOP {
		t.Fatalf("stop: %+v applies=%d last=%v", got, host.applies, host.last)
	}
}

// Start, restart and a Git sync stay on the dill program.
// Start and restart run through the agent when it lists them, and never on
// the dill program; git sync stays where it was.
func TestLocalTriggerStartRestartThroughTheAgent(t *testing.T) {
	_, d, host, tr, calls, enable := localAgentRig(t)
	enable()
	for _, action := range []string{"start", "restart"} {
		tr.Action = action
		if got := run(d, tr, "unlisted-"+action); got.Status != "rejected" || got.Reason != "action_unavailable" || host.applies != 0 {
			t.Fatalf("%s while the agent does not list it: %+v applies=%d", action, got, host.applies)
		}
	}
	host.actions = []string{"up", "start", "stop", "restart", "down", "teardown"}
	for i, action := range []string{"start", "restart"} {
		tr.Action = action
		if got := run(d, tr, action); got.Status != "completed" || host.applies != i+1 || host.last.GetAction().String() != "DEPLOY_ACTION_"+strings.ToUpper(action) {
			t.Fatalf("%s: %+v applies=%d last=%v", action, got, host.applies, host.last.GetAction())
		}
	}
	if got := runnerCalls(t, calls); strings.Contains(got, " start") || strings.Contains(got, " restart") {
		t.Fatalf("ran on the dill program: %q", got)
	}
	tr.Action = "git-sync"
	if err := d.Validate(context.Background(), tr); err == nil {
		t.Fatal("a git sync of a stack with no Git source was admitted") // the same as with the switch off
	}
}

func TestLocalTriggerOptionsKeepTheirIDsAndActions(t *testing.T) {
	_, d, _, tr, _, enable := localAgentRig(t)
	options := func() (string, string) {
		opts, err := d.WebhookOptions(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range opts {
			if o.StackID == tr.StackID {
				return o.TargetID, strings.Join(o.Actions, ",")
			}
		}
		t.Fatalf("no option for the stack: %+v", opts)
		return "", ""
	}
	offTarget, offActions := options()
	enable()
	onTarget, onActions := options()
	if offTarget != tr.TargetID || onTarget != offTarget || onActions != offActions || !strings.Contains(onActions, "start") || !strings.Contains(onActions, "restart") {
		t.Fatalf("off %s %s, on %s %s", offTarget, offActions, onTarget, onActions)
	}
}

// The paired refusals apply to a stack on this machine.
func TestLocalTriggerThroughTheAgentKeepsThePairedRefusals(t *testing.T) {
	s, d, host, tr, _, enable := localAgentRig(t)
	enable()
	// An unknown outcome blocks the next run until someone acknowledges it.
	host.outcome = "unknown"
	if got := run(d, tr, "one"); got.Status != "unknown" || host.applies != 1 {
		t.Fatalf("first: %+v", got)
	}
	host.outcome = "succeeded"
	if got := run(d, tr, "two"); got.Status != "rejected" || got.Reason != "unresolved_request" || host.applies != 1 {
		t.Fatalf("second: %+v applies=%d", got, host.applies)
	}
	// A stack that has moved to a host is not acted on by a trigger for this machine.
	if err := s.store.SetHost("example", "h1"); err != nil {
		t.Fatal(err)
	}
	got := run(d, tr, "three")
	if got.Status != "rejected" || got.Reason != HostStackAutomationReason || host.applies != 1 {
		t.Fatalf("moved stack: %+v applies=%d", got, host.applies)
	}
	if err := d.Validate(context.Background(), tr); err == nil {
		t.Fatal("a moved stack was admitted")
	}
}

// A local stack is Brine's own, so its existing containers are not a take-over,
// but containers with the broker's or secret labels are still refused.
func TestLocalTriggerThroughTheAgentNeverTakesOver(t *testing.T) {
	_, d, host, tr, _, enable := localAgentRig(t)
	enable()
	host.verb = "recreate"
	host.existing = []*agentapi.Container{{Stack: "example", Labels: map[string]string{"dill.broker.id": "x"}}}
	if got := run(d, tr, "one"); got.Status != "rejected" || got.Reason != "broker_stack" || host.applies != 0 {
		t.Fatalf("broker label: %+v applies=%d", got, host.applies)
	}
	host.existing = []*agentapi.Container{{Stack: "example", Labels: map[string]string{"dill.secret-enabled": "true"}}}
	if got := run(d, tr, "two"); got.Status != "rejected" || got.Reason != "broker_stack" || host.applies != 0 {
		t.Fatalf("secret label: %+v applies=%d", got, host.applies)
	}
	host.existing = []*agentapi.Container{{Stack: "example"}}
	if got := run(d, tr, "three"); got.Reason == "take_over_needs_review" || got.Status != "completed" || host.applies != 1 {
		t.Fatalf("an existing local stack: %+v applies=%d", got, host.applies)
	}
}

// A trigger for a stack on this machine is refused, when it is saved and when
// it runs, where the dill program's legacy secret gate or the record's source
// protection refuses; a stop uses no project, so it is not.
func TestLocalTriggerThroughTheAgentKeepsTheLegacyGates(t *testing.T) {
	s, st, runner, _ := dispatcherServer(t)
	d := s.webhookDispatcher.(*webhookDispatcher)
	host := &syntheticHost{outcome: "succeeded", actions: []string{"up", "start", "stop", "restart"}}
	s.EnableLocalAgent(host)
	stack, _ := st.Get("example")
	ctx := context.Background()
	for name, protect := range map[string]func(){
		"legacy gate": func() {
			runner.BeforeLegacyAction = func(context.Context, string) error { return dill.ErrSecretUnavailable }
		},
		"source protection": func() { runner.CheckSourceProtection = func(string) error { return dill.ErrSecretUnavailable } },
		"no legacy gate":    func() { runner.BeforeLegacyAction = nil },
	} {
		gate, source := runner.BeforeLegacyAction, runner.CheckSourceProtection
		protect()
		for _, action := range []string{"plan", "deploy", "start", "restart"} {
			tr := webhooks.Trigger{StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: action}
			if d.Validate(ctx, tr) == nil {
				t.Fatalf("%s: %s admitted", name, action)
			}
			if got := run(d, tr, name+"-"+action); got.Status != "rejected" || got.Reason != "admission_denied" {
				t.Fatalf("%s: %s ran: %+v", name, action, got)
			}
		}
		stop := webhooks.Trigger{StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: "stop"}
		if err := d.Validate(ctx, stop); err != nil {
			t.Fatalf("%s: stop refused: %v", name, err)
		}
		runner.BeforeLegacyAction, runner.CheckSourceProtection = gate, source
	}
	if host.plans != 0 || host.applies != 0 {
		t.Fatalf("the agent was asked: plans %d, applies %d", host.plans, host.applies)
	}
}

// When Brine stops during a local deploy a trigger started, the request waits
// for the deploy, which Brine lets finish, and reports its outcome, so the
// request and the deploy agree in Activity.
func TestLocalTriggerWaitsForItsDeployWhenBrineStops(t *testing.T) {
	s, d, host, tr, _, enable := localAgentRig(t)
	enable()
	host.gate = make(chan struct{})
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan webhooks.TriggerResult, 1)
	go func() { done <- d.Execute(ctx, tr, webhooks.IncomingRequest{ID: "req_stopping"}) }()
	for deadline := time.Now().Add(5 * time.Second); host.appliesNow() == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the deploy was not sent")
		}
		time.Sleep(5 * time.Millisecond)
	}
	stop() // Brine is stopping: the trigger worker's context ends.
	select {
	case got := <-done:
		t.Fatalf("the request ended before its deploy: %+v", got)
	case <-time.After(100 * time.Millisecond):
	}
	close(host.gate) // the deploy finishes
	got := <-done
	if got.Status != "completed" || got.Outcome != "success" {
		t.Fatalf("request: %+v", got)
	}
	if events := journalEvents(t, s); len(events) != 1 || events[0].Outcome != "success" {
		t.Fatalf("journal: %+v", events)
	}
	if recs := records(t, s); len(recs) != 1 || recs[0].Outcome != hostdeploy.OutcomeSucceeded {
		t.Fatalf("records: %+v", recs)
	}
}

// A stopping Brine waits, after the drain, for the trigger worker to record how
// the deploy of the request it is running ended, before the webhook store is
// closed; and the wait is bounded.
func TestStoppingWaitsForTheTriggerWorkerToRecordItsDeploy(t *testing.T) {
	s, _, host, tr, _, enable := localAgentRig(t)
	enable()
	host.gate = make(chan struct{})
	saved, key, err := s.webhooks.SaveTrigger(context.Background(), tr)
	if err != nil {
		t.Fatal(err)
	}
	workerCtx, stopWorkers := context.WithCancel(context.Background())
	defer stopWorkers()
	s.startTriggerWorker(workerCtx, s.webhooks)
	body := `{"id":"stopping"}`
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	r := httptest.NewRequest("POST", "/hooks/"+saved.ID, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Brine-Timestamp", ts)
	r.Header.Set("Brine-Signature", webhooks.Sign([]byte(key), ts, []byte(body)))
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, r)
	if w.Code/100 != 2 {
		t.Fatalf("ingress: %d %s", w.Code, w.Body.String())
	}
	for deadline := time.Now().Add(10 * time.Second); host.appliesNow() == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the deploy was not sent")
		}
		time.Sleep(5 * time.Millisecond)
	}
	stopWorkers() // Brine is stopping
	waited := make(chan struct{})
	go func() { defer close(waited); awaitStopping(s.stopping, 10*time.Second) }()
	select {
	case <-waited:
		t.Fatal("stopping did not wait for the trigger worker")
	case <-time.After(100 * time.Millisecond):
	}
	close(host.gate) // the deploy finishes
	select {
	case <-waited:
	case <-time.After(10 * time.Second):
		t.Fatal("stopping did not end once the worker had")
	}
	if events := journalEvents(t, s); len(events) != 1 || events[0].Outcome != "success" {
		t.Fatalf("journal: %+v", events)
	}
}

func TestAwaitStoppingIsBounded(t *testing.T) {
	never := make(chan struct{})
	started := time.Now()
	awaitStopping([]stoppingWorker{{"a stuck worker", never}}, 50*time.Millisecond)
	if took := time.Since(started); took > 2*time.Second {
		t.Fatalf("waited %s", took)
	}
}

// Offering the trigger form's choices is not a request: a stack the legacy
// secret gate refuses is left out without a "webhooks:" refusal in the log. A
// request is still logged as one.
func TestWebhookChoicesDoNotLogTheGatesRefusal(t *testing.T) {
	s, st, runner, _ := dispatcherServer(t)
	d := s.webhookDispatcher.(*webhookDispatcher)
	s.EnableLocalAgent(&syntheticHost{outcome: "succeeded", actions: []string{"up", "stop"}})
	runner.BeforeLegacyAction = func(context.Context, string) error { return dill.ErrSecretUnavailable }
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	opts, _ := d.WebhookOptions(context.Background())
	for _, o := range opts {
		if o.StackName == "example" {
			t.Fatalf("a refused stack was offered: %+v", o)
		}
	}
	if strings.Contains(logged.String(), "refused by the legacy secret gate") {
		t.Fatalf("offering choices logged a refusal: %s", logged.String())
	}
	stack, _ := st.Get("example")
	if d.Validate(context.Background(), webhooks.Trigger{StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: "deploy"}) == nil {
		t.Fatal("admitted")
	}
	if !strings.Contains(logged.String(), `webhooks: deploy on stack "example" refused by the legacy secret gate`) {
		t.Fatalf("a request's refusal was not logged: %s", logged.String())
	}
}
