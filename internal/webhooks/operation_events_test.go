package webhooks

import (
	"context"
	"slices"
	"testing"
)

// However often the journal is reconciled, an operation publishes one accepted,
// one started and one terminal event, whatever its action is named.
func TestOperationPublishesEachEventOnce(t *testing.T) {
	for _, action := range []string{"update", "job", "an-action-no-one-listed"} {
		t.Run(action, func(t *testing.T) {
			s := testService(t, 10)
			ctx := context.Background()
			ep, _ := testEndpoint(t, s)
			ep.Events = []string{"operation.accepted", "operation.started", "operation.completed"}
			if _, _, err := s.SaveEndpoint(ctx, ep); err != nil {
				t.Fatal(err)
			}
			event := testEvent("op_" + action)
			event.Action = action
			op, err := s.BeginSentOperation(ctx, event)
			if err != nil {
				t.Fatal(err)
			}
			if err = s.reconcileOperations(ctx); err != nil {
				t.Fatal(err)
			}
			if err = op.Finish(ctx, "operation.completed", "success", "unknown", ""); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err = s.reconcileOperations(ctx); err != nil {
					t.Fatal(err)
				}
			}
			rows, err := s.db.Query("SELECT id FROM events ORDER BY id")
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var ids []string
			for rows.Next() {
				var id string
				if err = rows.Scan(&id); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, id)
			}
			want := []string{event.ID + ":accepted", event.ID + ":started", event.ID + ":terminal"}
			if !slices.Equal(ids, want) {
				t.Fatalf("events: %v", ids)
			}
		})
	}
}
