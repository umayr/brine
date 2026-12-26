package server

import (
	"context"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// Automation never runs a host stack on this machine. It refuses, with a
// reason that stays in the request's record.
func TestWebhookOnHostStackRefusesAndRunsNothingLocally(t *testing.T) {
	t.Parallel()
	s, st, _, logPath := dispatcherServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.webhooks.RunTriggers(ctx, s.webhookDispatcher)
	d := s.webhookDispatcher.(*webhookDispatcher)
	stack, _ := st.Get("example")
	actions := []string{"deploy", "plan", "start", "stop", "restart"}
	triggers := map[string]struct {
		id  string
		key string
	}{}
	for _, action := range actions {
		tr, key, err := s.webhooks.SaveTrigger(ctx, webhooks.Trigger{Name: action, StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: action, Enabled: true})
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		triggers[action] = struct{ id, key string }{tr.ID, key}
	}
	testutil.OK(t, st.SetHost("example", "h1"))
	// A trigger for a host stack does not pass admission, so none can be made.
	if err := d.Validate(ctx, webhooks.Trigger{Name: "again", StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: "deploy", Enabled: true}); err == nil {
		t.Fatal("a deploy trigger was admitted for a host stack")
	}
	for _, action := range actions {
		tr := triggers[action]
		body := `{"id":"` + action + `"}`
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		r := httptest.NewRequest("POST", "/hooks/"+tr.id, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Brine-Timestamp", ts)
		r.Header.Set("Brine-Signature", webhooks.Sign([]byte(tr.key), ts, []byte(body)))
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		if w.Code != 403 || !strings.Contains(w.Body.String(), "deploys to another target") {
			t.Fatalf("%s at ingress: %d %s", action, w.Code, w.Body.String())
		}
	}
	// A request that was accepted before the stack was given a host is refused
	// when it executes, and the reason stays with it.
	for _, action := range actions {
		trigger := webhooks.Trigger{Name: action, StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: action, Enabled: true}
		got := d.Execute(ctx, trigger, webhooks.IncomingRequest{ID: "queued-" + action, TriggerID: "trigger", IdempotencyKey: "key"})
		if got.Status != "rejected" || got.Reason != HostStackAutomationReason {
			t.Fatalf("%s at execution: %+v", action, got)
		}
	}
	if logPath.sent() != 0 {
		t.Fatalf("Brine's own agent was asked %d times", logPath.sent())
	}
}
