package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/webhooks"
)

// A rule's run sends nothing that the last check did not find, nothing to a
// stack that moved, and cannot be made in the trigger settings.
func TestUpdateRuleRunsOnlyWhatTheCheckFound(t *testing.T) {
	s, d, host, tr := hostAutomationRig(t)
	ctx := context.Background()
	tr.Action, tr.Steps, tr.Days, tr.Until = webhooks.ActionAutoUpdate, []string{webhooks.StepPatch}, webhooks.UpdateDays, "02:00"
	tr.Schedule = &webhooks.DailySchedule{At: "01:00", Zone: "UTC"}
	if err := d.Validate(ctx, tr); err != nil {
		t.Fatal(err)
	}
	if due := d.DueUpdates(ctx, tr); len(due) != 0 {
		t.Fatal(due)
	}
	execute := func(id string) webhooks.TriggerResult {
		return d.Execute(ctx, tr, webhooks.IncomingRequest{ID: "req-" + id, IdempotencyKey: id, Change: &webhooks.UpdateChange{Step: webhooks.StepPatch, Service: "web", From: "web:1.0.0", To: "web:1.0.1"}})
	}
	if got := execute("unfound"); got.Status != "completed" || got.Deploy != nil || host.applies != 0 {
		t.Fatalf("%+v applies=%d", got, host.applies)
	}

	body, _ := json.Marshal(tr)
	r := httptest.NewRequest(http.MethodPost, "/api/webhooks/triggers", strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, r)
	if w.Code == http.StatusCreated {
		t.Fatal(w.Body.String())
	}

	if err := s.store.(interface{ SetHost(string, string) error }).SetHost("example", "h2"); err != nil {
		t.Fatal(err)
	}
	if got := execute("moved"); got.Status != "rejected" || got.Reason != HostStackAutomationReason || host.applies != 0 {
		t.Fatalf("%+v applies=%d", got, host.applies)
	}
	if due := d.DueUpdates(ctx, tr); len(due) != 0 {
		t.Fatal(due)
	}
}
