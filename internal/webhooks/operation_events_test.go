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
			subscribe(t, s, "operation.accepted", "operation.started", "operation.completed")
			event := testEvent("op_" + action)
			event.Action = action
			op, err := s.BeginSentOperation(ctx, event)
			if err != nil {
				t.Fatal(err)
			}
			must(t, s.reconcileOperations(ctx))
			must(t, op.Finish(ctx, "operation.completed", "success", "unknown", ""))
			for range 2 {
				must(t, s.reconcileOperations(ctx))
			}
			rows, err := s.db.Query("SELECT id FROM events ORDER BY id")
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var ids []string
			for rows.Next() {
				var id string
				must(t, rows.Scan(&id))
				ids = append(ids, id)
			}
			want := []string{event.ID + ":accepted", event.ID + ":started", event.ID + ":terminal"}
			if !slices.Equal(ids, want) {
				t.Fatalf("events: %v", ids)
			}
		})
	}
}
