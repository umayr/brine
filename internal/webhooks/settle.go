package webhooks

import (
	"context"
	"errors"
)

// NoteDeploy saves which deploy a running request sent, before it is sent, so
// that a restart settles the request from the deploy's record.
func (s *Service) NoteDeploy(ctx context.Context, requestID string, ref DeployRef) error {
	return write(ctx, s.db, "UPDATE incoming_requests SET record=CAST(json_set(CAST(record AS TEXT),'$.deploy',json(?)) AS BLOB) WHERE id=? AND status='running'", string(marshal(ref)), requestID)
}

// follow records how a sent deploy ended, once its record says.
func (s *Service) follow(ctx context.Context, d TriggerDispatcher, r IncomingRequest) {
	settler, ok := d.(Settler)
	if !ok || r.Deploy == nil {
		s.recordResult(ctx, r, unconfirmed)
		return
	}
	if result, settled := settler.Settle(ctx, r.Binding, r); settled {
		s.recordResult(ctx, r, result)
	}
}

// resumeSettling follows the deploys an earlier Brine sent and did not see end.
// It runs before anything is claimed.
func (s *Service) resumeSettling(ctx context.Context, d TriggerDispatcher) error {
	sent, e := requestsWhere(ctx, s.db, "status='running'")
	if e != nil {
		return e
	}
	for _, r := range sent {
		s.runs.Go(func() { s.follow(ctx, d, r) })
	}
	return nil
}

// settleUnknown ends the unknown requests whose deploy's record is settled by
// now, so that a stack is not held for what its History already answers. It
// runs once a minute and reads one record for each unknown request.
func (s *Service) settleUnknown(ctx context.Context, d TriggerDispatcher) error {
	settler, ok := d.(Settler)
	if !ok {
		return nil
	}
	unknown, e := requestsWhere(ctx, s.db, "status='unknown'")
	if e != nil {
		return e
	}
	for _, r := range unknown {
		if r.Deploy == nil || !settler.Settled(r) {
			continue
		}
		result, ok := settler.Settle(ctx, r.Binding, r)
		if !ok {
			continue
		}
		if result.Status == "unknown" {
			e = s.ResolveRequest(ctx, r.ID, r.UpdatedAt)
		} else {
			e = s.finishIncoming(r, result)
		}
		if e != nil && !errors.Is(e, ErrConflict) {
			return e
		}
	}
	return nil
}

// requestsWhere are the requests where is true of, each with its trigger as it
// was.
func requestsWhere(ctx context.Context, q querier, where string) ([]IncomingRequest, error) {
	return all(ctx, q, func(r *IncomingRequest) []any { return []any{jsonColumn{r}, jsonColumn{&r.Binding}} }, "SELECT record,binding FROM incoming_requests WHERE "+where)
}
