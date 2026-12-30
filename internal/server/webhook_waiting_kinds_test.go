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

// A scheduled save of data waits in its own place, and is made once the run
// ends.
func TestAHeldSaveOfDataIsMadeOnceTheRunEnds(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	if got := run(d, tr, "first"); got.Outcome != webhooks.OutcomeSuccess {
		t.Fatalf("first deploy: %+v", got)
	}
	deployed := records(t, s)[0]
	host.mu.Lock()
	host.snapshots = []*agentapi.Snapshot{{SnapshotId: deployed.SnapshotID, Stack: "example", Digest: deployed.ArchiveDigest}}
	// Data is saved only of what runs.
	host.existing = []*agentapi.Container{exampleContainer("web", "running", "Up 1 minute")}
	host.saves = []*agentapi.PlannedSnapshot{{Service: "web", Action: "save"}}
	host.backupRuns()
	host.runs = []*agentapi.PlannedRun{{Run: heldRunID, Job: "backup", OnDeploy: agentapi.JobOnDeploy_JOB_ON_DEPLOY_WAIT}}
	host.mu.Unlock()
	runTriggers(t, s)
	tr.Name, tr.Action, tr.Schedule = "data", webhooks.ActionBackup, &webhooks.DailySchedule{At: "03:00", Zone: "UTC"}
	tr, _, err := s.webhooks.SaveTrigger(t.Context(), tr)
	testutil.OK(t, err)
	asked, err := s.webhooks.BackUpNow(t.Context(), tr.ID)
	testutil.OK(t, err)
	last := func() webhooks.IncomingRequest {
		all, err := s.webhooks.Requests(context.Background(), tr.ID)
		testutil.OK(t, err)
		if len(all) != 1 || all[0].ID != asked.ID {
			t.Fatalf("%+v", all)
		}
		return all[0]
	}
	testutil.Eventually(t, "the save was taken", func() bool {
		return last().Status != webhooks.StatusAccepted && last().Status != webhooks.StatusRunning
	})
	if last().Status != webhooks.StatusWaiting {
		t.Fatalf("%+v", last())
	}
	stack, err := s.Stacks.Find("h1", "example")
	testutil.OK(t, err)
	if w, err := s.deploys.Waiting(stack); err != nil || w.Save == nil || w.Save.Request != asked.ID || w.Deploy != nil || host.appliesNow() != 1 {
		t.Fatalf("%+v, %v", w, err)
	}
	host.mu.Lock()
	host.runs, host.jobs = nil, nil
	host.mu.Unlock()
	waitForJobs(t, s)
	testutil.Eventually(t, "the save has ended", func() bool { return last().Status == webhooks.StatusCompleted })
	if got := last(); got.Outcome != webhooks.OutcomeSuccess || host.appliesNow() != 2 || len(host.stopRuns) != 0 {
		t.Fatalf("%+v, applies %d, stopped %v", got, host.appliesNow(), host.stopRuns)
	}
}
