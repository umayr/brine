package server

import (
	"context"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// Whatever is done for a stack by itself waits for a job, without ever stopping
// it. A step of a run over a group is refused.
func TestAutomaticKindsWaitAndNeverStopARun(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		action string
		step   bool
		status webhooks.RequestStatus
		reason string
	}{
		"deploy":         {action: "deploy", status: webhooks.StatusWaiting, reason: webhooks.ReasonJobWaiting},
		"start":          {action: "start", status: webhooks.StatusWaiting, reason: webhooks.ReasonJobWaiting},
		"stop":           {action: "stop", status: webhooks.StatusWaiting, reason: webhooks.ReasonJobWaiting},
		"restart":        {action: "restart", status: webhooks.StatusWaiting, reason: webhooks.ReasonJobWaiting},
		"a run's deploy": {action: "deploy", step: true, status: webhooks.StatusRejected, reason: "job_running"},
		"a run's stop":   {action: "stop", step: true, status: webhooks.StatusRejected, reason: "job_running"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, d, host, tr := hostAutomationRig(t)
			if c.action != "deploy" {
				first := tr
				if got := run(d, first, "first"); got.Outcome != webhooks.OutcomeSuccess {
					t.Fatalf("first deploy: %+v", got)
				}
			}
			host.backupRuns()
			host.runs = []*agentapi.PlannedRun{{Run: heldRunID, Job: "backup", OnDeploy: agentapi.JobOnDeploy_JOB_ON_DEPLOY_ASK,
				State: agentapi.JobRunState_JOB_RUN_STATE_RUNNING}}
			before := host.appliesNow()
			tr.Action, tr.Step = c.action, c.step
			got := run(d, tr, "held")
			if got.Status != c.status || got.Reason != c.reason || host.appliesNow() != before {
				t.Fatalf("%+v, applies %d, want %d", got, host.appliesNow(), before)
			}
			if len(host.stopRuns) != 0 {
				t.Errorf("an automatic request agreed to stop %v", host.stopRuns)
			}
		})
	}
}

// The same holds of a "not now", which is learnt only from the host's decline.
// Nothing goes ahead by itself.
func TestAutomaticKindsWaitOverANotNow(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		step   bool
		status webhooks.RequestStatus
	}{
		"deploy":         {status: webhooks.StatusWaiting},
		"a run's deploy": {step: true, status: webhooks.StatusRejected},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, d, host, tr := hostAutomationRig(t)
			host.outcome, host.reason = "declined", "not_now"
			before := host.appliesNow()
			tr.Step = c.step
			got := run(d, tr, "held")
			if got.Status != c.status || got.Reason != webhooks.ReasonNotNow || host.appliesNow() != before+1 {
				t.Fatalf("%+v, applies %d", got, host.appliesNow()-before)
			}
		})
	}
}

// A request that waits is still waiting after Brine starts again, and is made
// once the run ends.
func TestAHeldRequestOutlastsARestart(t *testing.T) {
	t.Parallel()
	s, host, tr, last, stop := heldTrigger(t, false)
	held := last()
	stop()
	again := remake(t, s, func(*Deps) {})
	runTriggers(t, again)
	stack, err := again.Stacks.Find("h1", "example")
	testutil.OK(t, err)
	if w, err := again.deploys.Waiting(stack); err != nil || w.Deploy == nil || w.Deploy.Request != held.ID || host.appliesNow() != 0 {
		t.Fatalf("%+v, %v", w, err)
	}
	host.mu.Lock()
	host.runs, host.jobs = nil, nil
	host.mu.Unlock()
	waitForJobs(t, again)
	ended := func() webhooks.IncomingRequest {
		all, err := again.webhooks.Requests(context.Background(), tr.ID)
		testutil.OK(t, err)
		if len(all) != 1 || all[0].ID != held.ID {
			t.Fatalf("%+v", all)
		}
		return all[0]
	}
	testutil.Eventually(t, "the deploy has ended", func() bool { return ended().Status == webhooks.StatusCompleted })
	if got := ended(); got.Outcome != webhooks.OutcomeSuccess || host.appliesNow() != 1 {
		t.Fatalf("%+v, applies %d", got, host.appliesNow())
	}
}
