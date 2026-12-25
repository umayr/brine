package webhooks

import (
	"context"
	"errors"
)

func (s *journal) recordRejectedRequest(ctx context.Context, r IncomingRequest) error {
	t := r.Binding
	op, e := s.BeginOperation(ctx, Event{ID: r.ID, Stack: Resource{ID: t.StackID, Kind: "stack"}, Source: Resource{Kind: "unknown"}, Target: Resource{ID: t.TargetID, Kind: "unknown"}, Action: t.EventAction()})
	if errors.Is(e, ErrConflict) {
		return nil
	}
	if e != nil {
		return e
	}
	return op.Finish(ctx, "operation.rejected", "unavailable", "none", r.Reason)
}
func (s *journal) reconcileRejectedRequests(ctx context.Context) error {
	batch, e := requestsWhere(ctx, s.db, "status='rejected' AND NOT EXISTS(SELECT 1 FROM lifecycle_records o WHERE o.id=incoming_requests.id) ORDER BY created LIMIT 100")
	if e != nil {
		return e
	}
	for _, r := range batch {
		if e := s.recordRejectedRequest(ctx, r); e != nil {
			if errors.Is(e, ErrCapacity) {
				return nil
			}
			return e
		}
	}
	return nil
}
