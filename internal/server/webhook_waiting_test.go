package server

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

const heldRunID = "11111111111111111111111111111111"

func (h *syntheticHost) backupRuns() {
	h.jobs = &agentapi.Jobs{Known: true, Items: []*agentapi.JobStatus{{Name: "backup", OnDeploy: agentapi.JobOnDeploy_JOB_ON_DEPLOY_WAIT,
		Current: &agentapi.JobRun{Id: heldRunID, Job: "backup"}}}}
}

// heldTrigger sends a signed delivery whose deploy a run of "backup" holds up,
// by the plan or by Dill's decline, and waits for its request to say so.
func heldTrigger(t *testing.T, declined bool) (s *Server, host *syntheticHost, tr webhooks.Trigger, last func() webhooks.IncomingRequest, stop func()) {
	t.Helper()
	s, _, host, tr = hostAutomationRig(t)
	host.backupRuns()
	if declined {
		host.outcome, host.reason = "declined", "job_running"
	} else {
		host.runs = []*agentapi.PlannedRun{{Run: heldRunID, Job: "backup", OnDeploy: agentapi.JobOnDeploy_JOB_ON_DEPLOY_WAIT}}
	}
	stop = runTriggers(t, s)
	tr, key, err := s.webhooks.SaveTrigger(t.Context(), tr)
	testutil.OK(t, err)
	body, ts := `{"id":"release-one"}`, strconv.FormatInt(time.Now().Unix(), 10)
	if w := request(s, "POST", "/hooks/"+tr.ID, body, map[string]string{"Content-Type": asJSON, "Brine-Timestamp": ts, "Brine-Signature": webhooks.Sign([]byte(key), ts, []byte(body))}); w.Code != http.StatusAccepted {
		t.Fatal(w.Code, w.Body)
	}
	last = func() webhooks.IncomingRequest {
		all, err := s.webhooks.Requests(context.Background(), tr.ID)
		testutil.OK(t, err)
		if len(all) != 1 {
			t.Fatal(len(all), "requests")
		}
		return all[0]
	}
	testutil.Eventually(t, "the request waits", func() bool { return last().Status == webhooks.StatusWaiting })
	if got := last(); got.Job != "backup" || got.Reason != webhooks.ReasonJobWaiting {
		t.Fatalf("%+v", got)
	}
	if rows := lifecycleRows(t, s); len(rows) != 1 || rows[0].terminal != nil {
		t.Fatalf("a waiting request's operation ended: %+v", rows)
	}
	return s, host, tr, last, stop
}

// runTriggers acts on what was asked until the test ends or stop.
func runTriggers(t *testing.T, s *Server) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = s.webhooks.RunTriggers(ctx, s.webhookDispatcher) }()
	stop = func() { cancel(); <-done }
	t.Cleanup(stop)
	return stop
}

// waitForJobs runs the loop until the test ends.
func waitForJobs(t *testing.T, s *Server) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.deploys.RunWaits(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
}

func TestAHeldTriggerDeploysOnceTheRunEnds(t *testing.T) {
	t.Parallel()
	for name, declined := range map[string]bool{"held by the plan": false, "declined by the host": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, host, _, last, _ := heldTrigger(t, declined)
			host.mu.Lock()
			host.outcome, host.reason, host.runs, host.jobs = "succeeded", "", nil, nil
			host.mu.Unlock()
			waitForJobs(t, s)
			testutil.Eventually(t, "the deploy has ended", func() bool { return last().Status == webhooks.StatusCompleted })
			if got := last(); got.Outcome != webhooks.OutcomeSuccess {
				t.Fatalf("%+v", got)
			}
			if rows := lifecycleRows(t, s); len(rows) != 1 || rows[0].terminal == nil || rows[0].terminal.Outcome != webhooks.OutcomeSuccess {
				t.Fatalf("operations: %+v", rows)
			}
		})
	}
}

func TestDeletingATriggerDropsWhatItHadWaiting(t *testing.T) {
	t.Parallel()
	s, host, tr, last, _ := heldTrigger(t, false)
	testutil.OK(t, s.webhooks.DeleteTrigger(t.Context(), tr.ID, tr.Version))
	if got := last(); got.Status != webhooks.StatusCancelled {
		t.Fatalf("%+v", got)
	}
	if rows := lifecycleRows(t, s); len(rows) != 1 || rows[0].terminal == nil || rows[0].terminal.Type != webhooks.OperationRejected {
		t.Fatalf("operations: %+v", rows)
	}
	stack, err := s.Stacks.Find("h1", "example")
	testutil.OK(t, err)
	if w, err := s.deploys.Waiting(stack); err != nil || w.Any() || host.appliesNow() != 0 {
		t.Fatalf("%+v, %v", w, err)
	}
}
