package webhooks

import (
	"context"
	"errors"
)

func (s *Service) recordRejectedRequest(ctx context.Context, r IncomingRequest, t Trigger) error {
	op, e := s.BeginOperation(ctx, Event{ID: r.ID, Stack: Resource{ID: t.StackID, Kind: "stack"}, Source: Resource{Kind: "unknown"}, Target: Resource{ID: t.TargetID, Kind: "unknown"}, Action: t.EventAction()})
	if errors.Is(e, ErrConflict) {
		return nil
	}
	if e != nil {
		return e
	}
	return op.Finish(ctx, "operation.rejected", "unavailable", "none", r.Reason)
}
func (s *Service) reconcileRejectedRequests(ctx context.Context) error {
	rows, e := s.db.QueryContext(ctx, "SELECT record,binding FROM incoming_requests r WHERE r.status='rejected' AND NOT EXISTS(SELECT 1 FROM lifecycle_records o WHERE o.id=r.id) ORDER BY created LIMIT 100")
	if e != nil {
		return storage(e)
	}
	type item struct {
		r IncomingRequest
		t Trigger
	}
	batch := []item{}
	for rows.Next() {
		var i item
		if e := rows.Scan(jsonColumn{&i.r}, jsonColumn{&i.t}); e != nil {
			rows.Close()
			return storage(e)
		}
		batch = append(batch, i)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return storage(e)
	}
	for _, i := range batch {
		if e = s.recordRejectedRequest(ctx, i.r, i.t); e != nil {
			if errors.Is(e, ErrCapacity) {
				return nil
			}
			return e
		}
	}
	return nil
}
