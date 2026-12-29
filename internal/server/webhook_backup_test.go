package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// A scheduled backup is one job run on the stack's target with the run's ID, and
// is never reported as more than the host said.
func TestStackBackupRunsItsJobOnTheHost(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	ctx := context.Background()
	tr.Action, tr.Job = webhooks.ActionBackup, "backup"
	stack, err := s.Stacks.Get("example")
	if err != nil || d.BackupTargetID(stack) != tr.TargetID {
		t.Fatal(err)
	}
	testutil.OK(t, d.Validate(ctx, tr))
	execute := func(id string) webhooks.TriggerResult {
		return d.Execute(ctx, tr, webhooks.IncomingRequest{ID: "req-" + id, IdempotencyKey: id, BackupID: id})
	}

	// A host without deploy access is sent nothing.
	host.readOnly = true
	if got := execute("read-only"); got.Status != "rejected" || host.applies != 0 {
		t.Fatalf("%+v applies=%d", got, host.applies)
	}
	host.readOnly = false
	got := execute("20300101T100000Z-abc")
	req := host.last
	if got.Status != "completed" || got.Outcome != "success" || host.applies != 1 || req.GetAction() != agentapi.DeployAction_DEPLOY_ACTION_JOB ||
		req.GetJobName() != "backup" || req.GetRetryJob() || req.GetRecipe().GetVariables()["BRINE_BACKUP_ID"] != "20300101T100000Z-abc" {
		t.Fatalf("%+v applies=%d last=%v", got, host.applies, req)
	}

	// The data of a stack that is being moved is left alone.
	s.deploys.Requests.Moving = func(store.StackID) error { return hostdeploy.ErrStackMoving }
	if got := execute("moving"); got.Status != "rejected" || got.Reason != "stack_moving" || host.applies != 1 {
		t.Fatalf("%+v applies=%d", got, host.applies)
	}
	s.deploys.Requests.Moving = hosttest.NotMoving

	// No answer is unknown, and that unresolved request is not sent again.
	host.outcome = ""
	if got := settled(t, d, tr, "req-lost", execute("lost")); got.Status != "unknown" || got.Outcome != "unknown" || host.applies != 2 {
		t.Fatalf("%+v applies=%d", got, host.applies)
	}
	if got := execute("after"); got.Status != "rejected" || got.Reason != "unresolved_request" || host.applies != 2 {
		t.Fatalf("%+v applies=%d", got, host.applies)
	}

	// The trigger settings can neither make nor change one.
	body, _ := json.Marshal(tr)
	r := httptest.NewRequest(http.MethodPost, "/api/webhooks/triggers", strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, r)
	if w.Code == http.StatusCreated {
		t.Fatal(w.Body.String())
	}

	// A stack that moved is never backed up through the old schedule.
	testutil.OK(t, s.Stacks.SetHost("example", "h2"))
	if got := execute("moved"); got.Status != "rejected" || got.Reason != HostStackAutomationReason || host.applies != 2 {
		t.Fatalf("%+v applies=%d", got, host.applies)
	}
}

// A job's schedule runs it on the stack's target, one upload at a time, and
// never on another target than the one it was saved for.
func TestScheduledJobRunsOnTheHost(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	ctx := context.Background()
	tr.Action, tr.Job = webhooks.ActionJob, "backup"
	testutil.OK(t, d.Validate(ctx, tr))
	execute := func(id string) webhooks.TriggerResult {
		return d.Execute(ctx, tr, webhooks.IncomingRequest{ID: "req-" + id, IdempotencyKey: id})
	}
	// The second run would wait forever for an upload that was not let go.
	for i, id := range []string{"first", "second"} {
		got := execute(id)
		if got.Status != "completed" || got.Outcome != "success" || host.applies != i+1 || host.last.GetAction() != agentapi.DeployAction_DEPLOY_ACTION_JOB ||
			host.last.GetJobName() != "backup" || host.last.GetRetryJob() {
			t.Fatalf("%+v applies=%d last=%v", got, host.applies, host.last)
		}
	}
	stack, err := s.Stacks.Get("example")
	testutil.OK(t, err)
	records, err := s.deploys.Requests.Store.List(stack.ID)
	testutil.OK(t, err)
	if len(records) == 0 || !records[0].Scheduled {
		t.Fatalf("%+v", records)
	}

	testutil.OK(t, s.Stacks.SetHost("example", "h2"))
	if got := execute("moved"); got.Status != "rejected" || got.Reason != HostStackAutomationReason || host.applies != 2 {
		t.Fatalf("%+v applies=%d", got, host.applies)
	}
}
