package server

import (
	"context"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/webhooks"
)

// localAgentRig is a stack on this machine with a trigger, before Brine's own
// agent is started; enable starts it.
func localAgentRig(t *testing.T) (s *Server, d *webhookDispatcher, host *syntheticHost, tr webhooks.Trigger, enable func()) {
	t.Helper()
	s, st, _, _ := dispatcherServer(t)
	s.deployDirectory().local = nil
	d = s.webhookDispatcher.(*webhookDispatcher)
	stack, _ := st.Get("example")
	tr = webhooks.Trigger{Name: "nightly", StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: "deploy", Enabled: true}
	host = &syntheticHost{outcome: "succeeded", actions: []string{"up", "stop", "down", "recover"}}
	return s, d, host, tr, func() { s.EnableLocalAgent(host) }
}

// The target ID does not depend on Brine's own agent, so a trigger keeps firing
// across a restart; without the agent it is refused and nothing runs.
func TestLocalTriggerKeepsItsTargetWithoutTheAgent(t *testing.T) {
	s, d, host, tr, enable := localAgentRig(t)
	ctx := context.Background()
	before := d.localTargetID()
	if before == "" || tr.TargetID != before {
		t.Fatalf("target %q", before)
	}
	if got := run(d, tr, "off"); got.Status != "rejected" || got.Reason != "local_deploys_off" || host.applies != 0 {
		t.Fatalf("off: %+v applies=%d", got, host.applies)
	}
	enable()
	if d.localTargetID() != before {
		t.Fatalf("the target changed: %q -> %q", before, d.localTargetID())
	}
	if err := d.Validate(ctx, tr); err != nil {
		t.Fatal(err)
	}
	got := run(d, tr, "on")
	if got.Status != "completed" || got.Outcome != "success" || host.applies != 1 {
		t.Fatalf("on: %+v applies=%d", got, host.applies)
	}
	recs := records(t, s)
	if len(recs) != 1 || recs[0].Host != hostdeploy.LocalHost || !strings.HasPrefix(recs[0].Actor, "webhook: ") {
		t.Fatalf("records: %+v", recs)
	}
	s.deployDirectory().local = nil
	if d.localTargetID() != before {
		t.Fatal("the target changed when the agent went away")
	}
	if got = run(d, tr, "off-again"); got.Status != "rejected" || host.applies != 1 {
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
	s, d, host, tr, enable := localAgentRig(t)
	enable()
	tr.Action = "plan"
	if got := run(d, tr, "plan"); got.Status != "completed" || host.plans != 1 || host.applies != 0 {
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

// Start and restart run through the agent when it lists them; a git sync of a
// stack with no Git source is not admitted.
func TestLocalTriggerStartRestartThroughTheAgent(t *testing.T) {
	_, d, host, tr, enable := localAgentRig(t)
	enable()
	for _, action := range []string{"start", "restart"} {
		tr.Action = action
		if got := run(d, tr, "unlisted-"+action); got.Status != "rejected" || got.Reason != "action_unavailable" || host.applies != 0 {
			t.Fatalf("%s while the agent does not list it: %+v applies=%d", action, got, host.applies)
		}
	}
	host.actions = []string{"up", "start", "stop", "restart", "down", "teardown", "recover"}
	for i, action := range []string{"start", "restart"} {
		tr.Action = action
		if got := run(d, tr, action); got.Status != "completed" || host.applies != i+1 || host.last.GetAction().String() != "DEPLOY_ACTION_"+strings.ToUpper(action) {
			t.Fatalf("%s: %+v applies=%d last=%v", action, got, host.applies, host.last.GetAction())
		}
	}
	tr.Action = "git-sync"
	if err := d.Validate(context.Background(), tr); err == nil {
		t.Fatal("a git sync of a stack with no Git source was admitted")
	}
}

func TestLocalTriggerOptionsKeepTheirIDsAndActions(t *testing.T) {
	_, d, _, tr, enable := localAgentRig(t)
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
	// Update is the one action only the agent can run.
	offTarget, offActions := options()
	enable()
	onTarget, onActions := options()
	if offTarget != tr.TargetID || onTarget != offTarget || onActions != strings.Replace(offActions, "deploy", "deploy,update", 1) || !strings.Contains(onActions, "start") || !strings.Contains(onActions, "restart") {
		t.Fatalf("off %s %s, on %s %s", offTarget, offActions, onTarget, onActions)
	}
}

// The paired refusals apply to a stack on this machine.
func TestLocalTriggerThroughTheAgentKeepsThePairedRefusals(t *testing.T) {
	s, d, host, tr, enable := localAgentRig(t)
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
	_, d, host, tr, enable := localAgentRig(t)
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

// When Brine stops during a local deploy a trigger started, the request waits
// for the deploy, which Brine lets finish, and reports its outcome, so the
// request and the deploy agree in Activity.
func TestLocalTriggerWaitsForItsDeployWhenBrineStops(t *testing.T) {
	s, d, host, tr, enable := localAgentRig(t)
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
	s, _, host, tr, enable := localAgentRig(t)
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
