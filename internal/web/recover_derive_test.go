package web

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

func recordOf(t *testing.T, req *agentapi.DeployRequest, changes ...*agentapi.PlannedChange) *hostdeploy.Record {
	t.Helper()
	request, err := protojson.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := protojson.Marshal(&agentapi.DeployPlan{Changes: changes})
	if err != nil {
		t.Fatal(err)
	}
	return &hostdeploy.Record{Request: json.RawMessage(request), Plan: json.RawMessage(plan)}
}

func containerChange(service, verb string) *agentapi.PlannedChange {
	return &agentapi.PlannedChange{Verb: verb, Resource: &agentapi.DeployResource{Kind: "container", Name: "web-" + service, Service: service}}
}

// A recover says what runs only after Brine's own interrupted update with
// rollback: previous takes that update out of account, current counts it only
// when every container it was to replace had been.
func TestRecoverSettlesTheDeployedRevision(t *testing.T) {
	at := func(n int) time.Time { return time.Date(2026, 1, 1, n, 0, 0, 0, time.UTC) }
	good := deployAttempt{Action: "deploy", State: attemptOK, StartedAt: at(1), FinishedAt: at(1), Record: &hostdeploy.Record{RequestID: "one"}}
	update := func(changes ...*agentapi.PlannedChange) deployAttempt {
		record := recordOf(t, &agentapi.DeployRequest{Rollback: true}, changes...)
		record.RequestID = "two"
		return deployAttempt{Action: "deploy", State: attemptUnknown, StartedAt: at(2), Record: record}
	}
	recoverTo := func(choice agentapi.RecoverChoice, changes ...*agentapi.PlannedChange) deployAttempt {
		return deployAttempt{Action: "recover", State: attemptOK, StartedAt: at(3), FinishedAt: at(3),
			Record: recordOf(t, &agentapi.DeployRequest{Recover: choice}, changes...)}
	}
	previous, current := agentapi.RecoverChoice_RECOVER_CHOICE_PREVIOUS, agentapi.RecoverChoice_RECOVER_CHOICE_CURRENT
	both := update(containerChange("a", "recreate"), containerChange("b", "recreate"))
	for _, tc := range []struct {
		name     string
		attempts []deployAttempt
		last     string // the request that decided it, "" for unknown
	}{
		{"previous", []deployAttempt{good, both, recoverTo(previous, containerChange("a", "restore"))}, "one"},
		{"current, all replaced", []deployAttempt{good, both, recoverTo(current, containerChange("a", "keep"), containerChange("b", "keep"))}, "two"},
		{"current, one not replaced", []deployAttempt{good, both, recoverTo(current, containerChange("a", "keep"))}, ""},
		{"update created a service", []deployAttempt{good, update(containerChange("a", "create")), recoverTo(previous)}, ""},
		{"nothing before it", []deployAttempt{recoverTo(previous)}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempts := settleRecovers(tc.attempts)
			slices.SortStableFunc(attempts, func(a, b deployAttempt) int { return b.StartedAt.Compare(a.StartedAt) })
			got := deriveDeployed(attempts, at(4), time.Hour)
			if tc.last == "" && got.State != deployedUnknown {
				t.Fatalf("got %+v, want unknown", got)
			}
			if tc.last != "" && (got.State != deployedAt || lastID(got) != tc.last) {
				t.Fatalf("got %+v, want %s", got, tc.last)
			}
		})
	}
}

func TestInterruptedUpdateAttention(t *testing.T) {
	now := time.Now()
	in := attentionInput{Now: now, PendingAfter: time.Minute, Stacks: []*store.Stack{{Name: "web"}},
		Containers: []engine.ContainerInfo{{Name: "web-app.dill-previous", Stack: "web"}}}
	items := interruptedAttention(in, nil)
	if len(items) != 1 || items[0].Action != "Recover" {
		t.Fatalf("%+v", items)
	}
	sent := now.Add(-time.Second)
	running := map[string]stackDeploy{"web": {Record: &hostdeploy.Record{Outcome: hostdeploy.OutcomeRunning, SentAt: &sent}}}
	if items := interruptedAttention(in, running); len(items) != 0 {
		t.Fatalf("a running update is not interrupted: %+v", items)
	}
}
