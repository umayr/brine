package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/webhooks"
)

// lifecycleRow is one operation in the journal: when it started, and its
// terminal event once it has one.
type lifecycleRow struct {
	started  int64
	terminal *webhooks.Event
}

func lifecycleRows(t *testing.T, s *Server) []lifecycleRow {
	t.Helper()
	db, e := sql.Open("sqlite", filepath.Join(s.cfg.WebhooksDir(), "webhooks.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	rows, e := db.Query("SELECT started,terminal FROM lifecycle_records ORDER BY id")
	if e != nil {
		t.Fatal(e)
	}
	defer rows.Close()
	out := []lifecycleRow{}
	for rows.Next() {
		var started int64
		var b []byte
		if rows.Scan(&started, &b) != nil {
			t.Fatal("incomplete operation journal")
		}
		r := lifecycleRow{started: started}
		if len(b) > 0 {
			var event webhooks.Event
			if json.Unmarshal(b, &event) != nil {
				t.Fatal("incomplete operation journal")
			}
			r.terminal = &event
		}
		out = append(out, r)
	}
	return out
}

// assertOneOperation checks that exactly one operation was journaled for the
// stack: started, and finished with outcome on target, for source kind source.
func assertOneOperation(t *testing.T, s *Server, action, source, target, outcome string) {
	t.Helper()
	rows := lifecycleRows(t, s)
	if len(rows) != 1 {
		t.Fatalf("operations journaled: %+v", rows)
	}
	r := rows[0]
	if r.started == 0 || r.terminal == nil {
		t.Fatalf("operation not started and finished: %+v", r)
	}
	e := r.terminal
	if e.Type != "operation.completed" || e.Outcome != outcome || e.Stack.Name != "example" || e.Source.Kind != source || e.Target.Kind != target || e.Action != action {
		t.Fatalf("terminal event: %+v", e)
	}
}

// A deploy the API sends through a paired host's agent is an operation, and
// journals its start and its outcome as a triggered one does.
func TestAPIDeployOnPairedHostIsJournaled(t *testing.T) {
	s, _, _, _ := hostAutomationRig(t)
	out, err := s.web.AutomateHostDeploy(context.Background(), "example", "api: test", "up", "", true, nil)
	if err != nil || !out.Sent {
		t.Fatalf("deploy: sent=%v err=%v", out.Sent, err)
	}
	assertOneOperation(t, s, "deploy", "workspace", "host", "success")
}

// A deploy the API sends through Brine's own agent is an operation too.
func TestAPIDeployOnThisMachineIsJournaled(t *testing.T) {
	s, _, _, _, enable := localAgentRig(t)
	enable()
	out, err := s.web.AutomateHostDeploy(context.Background(), "example", "api: test", "up", "", true, nil)
	if err != nil || !out.Sent {
		t.Fatalf("deploy: sent=%v err=%v", out.Sent, err)
	}
	assertOneOperation(t, s, "deploy", "workspace", "local", "success")
}

// restartWebhooks closes the webhook store and opens it again from its
// directory, as a restart does; the dispatcher and the pages use the new one.
func restartWebhooks(t *testing.T, s *Server) {
	t.Helper()
	if e := s.webhooks.Close(); e != nil {
		t.Fatal(e)
	}
	svc, e := openWebhooks(s.cfg)
	if e != nil {
		t.Fatal(e)
	}
	s.webhooks = svc
	s.web.EnableWebhooks(svc, s.webhookDispatcher)
	t.Cleanup(func() { svc.Close() })
}

// A trigger that is delivered again, before or after a restart, is not a second
// deploy, and it is journaled once.
func TestDuplicateTriggerDoesNotDeployTwiceAfterRestart(t *testing.T) {
	s, d, host, tr, enable := localAgentRig(t)
	enable()
	if got := run(d, tr, "release-7"); got.Status != "completed" || host.appliesNow() != 1 {
		t.Fatalf("first delivery: %+v applies=%d", got, host.appliesNow())
	}
	if got := run(d, tr, "release-7"); host.appliesNow() != 1 || got.Outcome == "success" {
		t.Fatalf("duplicate delivery: %+v applies=%d", got, host.appliesNow())
	}
	restartWebhooks(t, s)
	if got := run(d, tr, "release-7"); host.appliesNow() != 1 || got.Outcome == "success" {
		t.Fatalf("duplicate after restart: %+v applies=%d", got, host.appliesNow())
	}
	assertOneOperation(t, s, "deploy", "workspace", "local", "success")
}

// The journal is a record, not part of the deploy: when it cannot be written,
// the deploy is still sent and its outcome is what Dill reported.
func TestJournalFailureDoesNotChangeTheDeploy(t *testing.T) {
	s, _, host, _ := hostAutomationRig(t)
	if e := s.webhooks.Close(); e != nil {
		t.Fatal(e)
	}
	out, err := s.web.AutomateHostDeploy(context.Background(), "example", "api: test", "up", "", true, nil)
	if err != nil || !out.Sent || out.Record == nil || out.Record.Outcome != hostdeploy.OutcomeSucceeded || host.appliesNow() != 1 {
		t.Fatalf("deploy: %+v sent=%v err=%v applies=%d", out.Record, out.Sent, err, host.appliesNow())
	}
}

// When Dill gives no final answer, the operation is journaled as unknown, never
// as success or failure.
func TestUnansweredDeployIsJournaledUnknown(t *testing.T) {
	s, _, host, _ := hostAutomationRig(t)
	host.outcome = ""
	out, err := s.web.AutomateHostDeploy(context.Background(), "example", "api: test", "up", "", true, nil)
	if err != nil || !out.Sent || host.appliesNow() != 1 {
		t.Fatalf("deploy: sent=%v err=%v applies=%d", out.Sent, err, host.appliesNow())
	}
	rows := lifecycleRows(t, s)
	if len(rows) != 1 || rows[0].started == 0 || rows[0].terminal == nil {
		t.Fatalf("operations: %+v", rows)
	}
	e := rows[0].terminal
	if e.Type != "operation.outcome_unknown" || e.Outcome != "unknown" || e.Effects != "unknown" || e.Reason != "execution_unconfirmed" {
		t.Fatalf("terminal event: %+v", e)
	}
}

// A triggered deploy already has its operation, so it is journaled once.
func TestTriggeredDeployIsJournaledOnce(t *testing.T) {
	s, d, _, tr, enable := localAgentRig(t)
	enable()
	if got := run(d, tr, "once"); got.Status != "completed" {
		t.Fatalf("deploy: %+v", got)
	}
	assertOneOperation(t, s, "deploy", "workspace", "local", "success")
}

// An action the journal does not name is still journaled under its own name,
// and an action the journal cannot record does not stop the deploy.
func TestUnknownActionNamesDoNotBreakAnOperation(t *testing.T) {
	s, _, _, _, enable := localAgentRig(t)
	enable()
	ctx := context.Background()
	j := webhookDeployJournal{s}
	done := j.Begin(ctx, &hostdeploy.Record{Stack: "example", Host: hostdeploy.LocalHost, Source: "workspace", Action: "update"})
	if done == nil {
		t.Fatal("an unknown action was not journaled")
	}
	done(&hostdeploy.Record{State: hostdeploy.StateRecorded, Outcome: hostdeploy.OutcomeSucceeded})
	if j.Begin(ctx, &hostdeploy.Record{Stack: "example", Host: hostdeploy.LocalHost, Source: "workspace", Action: hostdeploy.Action(strings.Repeat("u", 65))}) != nil {
		t.Fatal("an action longer than the journal allows was journaled")
	}
	rows := lifecycleRows(t, s)
	if len(rows) != 1 || rows[0].terminal == nil || rows[0].terminal.Action != "update" || rows[0].terminal.Outcome != "success" {
		t.Fatalf("operations: %+v", rows)
	}
}

// An update and a job run are each one operation under their own names.
func TestUpdateAndJobAreJournaledOnce(t *testing.T) {
	for _, action := range []hostdeploy.Action{hostdeploy.ActionUpdate, hostdeploy.ActionJob} {
		t.Run(string(action), func(t *testing.T) {
			s, _, host, _ := hostAutomationRig(t)
			host.actions = []string{"up", "job"}
			var out hostdeploy.AutomateResult
			var err error
			if action == hostdeploy.ActionJob {
				out, err = s.web.AutomateHostJob(context.Background(), "example", "api: test", "seed", false)
			} else {
				out, err = s.web.AutomateHostDeploy(context.Background(), "example", "api: test", action, "", true, nil)
			}
			if err != nil || !out.Sent || host.appliesNow() != 1 {
				t.Fatalf("%s: sent=%v err=%v applies=%d", action, out.Sent, err, host.appliesNow())
			}
			assertOneOperation(t, s, string(action), "workspace", "host", "success")
		})
	}
}

func TestSettledIsWhatTheRecordSays(t *testing.T) {
	s, d, host, tr := hostAutomationRig(t)
	settled := func() bool {
		rec := records(t, s)[0]
		return d.Settled(webhooks.IncomingRequest{Deploy: &webhooks.DeployRef{Stack: rec.Stack, ID: rec.RequestID}})
	}
	run(d, tr, "one")
	if !settled() {
		t.Fatal("a deploy that succeeded")
	}
	host.outcome = "unknown"
	run(d, tr, "two")
	if settled() {
		t.Fatal("an unknown outcome nobody looked at")
	}
	if d.Settled(webhooks.IncomingRequest{Deploy: &webhooks.DeployRef{Stack: "example", ID: "missing"}}) {
		t.Fatal("a record that is gone")
	}
}
