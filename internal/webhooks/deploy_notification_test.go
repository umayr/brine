package webhooks

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/umayr/brine/internal/testutil"
)

// A deployment's result is what its dispatcher reported. A destination that
// fails the notification does not change that result, and the notification's
// retry does not run the request again.
func TestFailingDestinationDoesNotChangeOrRepeatADeployment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	ep, _ := testEndpoint(t, s)
	tr, key := testTrigger(t, s)
	d := &testDispatcher{}
	var operationID string
	d.execute = func(_ Trigger, r IncomingRequest) TriggerResult {
		// The dispatcher journals its operation the way the real one does.
		operationID = r.ID
		op, e := s.BeginOperation(ctx, Event{ID: r.ID, Stack: Resource{ID: "example", Kind: "stack"}, Source: Resource{Kind: "workspace"}, Target: Resource{ID: "local", Kind: "local"}, Action: "deploy"})
		if e != nil || op.Started(ctx) != nil || op.Finish(ctx, "operation.completed", "success", "unknown", "") != nil {
			t.Fatal("operation not journaled", e)
		}
		return TriggerResult{Status: "completed", OperationID: r.ID, Outcome: "success"}
	}
	if _, e := acceptRequest(s, tr, key, `{"id":"deploy-once"}`, d); e != nil {
		t.Fatal(e)
	}
	if ran, e := s.executeOne(ctx, d); e != nil || !ran {
		t.Fatal("request not executed", ran, e)
	}
	if d.calls != 1 {
		t.Fatalf("dispatcher calls %d", d.calls)
	}
	testutil.OK(t, s.reconcileOperations(ctx))
	// The destination refuses every notification.
	attempts := 0
	s.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		attempts++
		return &http.Response{StatusCode: 500, Header: make(http.Header), Body: http.NoBody}, nil
	})}
	if sent, e := s.sendOne(ctx); !sent || e != nil {
		t.Fatalf("send %v %v", sent, e)
	}
	if attempts != 1 {
		t.Fatalf("notification attempts %d", attempts)
	}
	ds, e := s.Deliveries(ctx, ep.ID)
	if e != nil || len(ds) != 1 || ds[0].Status == "delivered" || ds[0].Event.Type != "operation.completed" || ds[0].Event.Outcome != "success" {
		t.Fatalf("deliveries: %+v %v", ds, e)
	}
	// The failed notification is retried later, by the sender alone.
	testutil.OK(t, s.reconcileOperations(ctx))
	if ran, _ := s.executeOne(ctx, d); ran {
		t.Fatal("a notification queued the deployment again")
	}
	if d.calls != 1 {
		t.Fatalf("a notification ran the deployment again: %d calls", d.calls)
	}
	if _, e := s.BeginOperation(ctx, Event{ID: operationID, Stack: Resource{ID: "example", Kind: "stack"}, Source: Resource{Kind: "workspace"}, Target: Resource{ID: "local", Kind: "local"}, Action: "deploy"}); !errors.Is(e, ErrConflict) {
		t.Fatalf("the operation was journaled again: %v", e)
	}
	ds, _ = s.Deliveries(ctx, ep.ID)
	for _, d := range ds {
		if d.Event.Outcome != "success" {
			t.Fatalf("notification changed the outcome: %+v", d.Event)
		}
	}
}
