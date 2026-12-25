package webhooks

import (
	"context"
	"encoding/json"
	"errors"
)

// NoteDeploy saves which deploy a running request sent, before it is sent, so
// that a restart settles the request from the deploy's record.
func (s *Service) NoteDeploy(ctx context.Context, requestID string, ref DeployRef) error {
	_, e := s.db.ExecContext(ctx, "UPDATE incoming_requests SET record=CAST(json_set(CAST(record AS TEXT),'$.deploy',json(?)) AS BLOB) WHERE id=? AND status='running'", string(marshal(ref)), requestID)
	if e != nil {
		return errStorage
	}
	return nil
}

// ResumeOperation is an operation begun earlier and not yet finished.
func (s *Service) ResumeOperation(id string) *Operation { return &Operation{s: s, id: id} }

// follow records how a sent deploy ended, once its record says.
func (s *Service) follow(ctx context.Context, d TriggerDispatcher, r IncomingRequest, t Trigger) {
	settler, ok := d.(Settler)
	if !ok || r.Deploy == nil {
		s.recordResult(ctx, r, t, TriggerResult{Status: "unknown", Reason: "execution_unconfirmed"})
		return
	}
	if result, settled := settler.Settle(ctx, t, r); settled {
		s.recordResult(ctx, r, t, result)
	}
}

// resumeSettling follows the deploys an earlier Brine sent and did not see end.
// It runs before anything is claimed.
func (s *Service) resumeSettling(ctx context.Context, d TriggerDispatcher) error {
	sent, e := s.requestsIn(ctx, "running")
	if e != nil {
		return e
	}
	for _, r := range sent {
		s.runs.Add(1)
		go func() {
			defer s.runs.Done()
			s.follow(ctx, d, r, r.Binding)
		}()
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
	unknown, e := s.requestsIn(ctx, "unknown")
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
			e = s.finishIncoming(r, r.Binding, result)
		}
		if e != nil && !errors.Is(e, ErrConflict) {
			return e
		}
	}
	return nil
}

// requestsIn are the requests with the status, each with its trigger as it was.
func (s *Service) requestsIn(ctx context.Context, status string) ([]IncomingRequest, error) {
	rows, e := s.db.QueryContext(ctx, "SELECT record,binding FROM incoming_requests WHERE status=?", status)
	if e != nil {
		return nil, errStorage
	}
	defer rows.Close()
	var out []IncomingRequest
	for rows.Next() {
		var record, binding []byte
		var r IncomingRequest
		if rows.Scan(&record, &binding) != nil || json.Unmarshal(record, &r) != nil || json.Unmarshal(binding, &r.Binding) != nil {
			return nil, errStorage
		}
		out = append(out, r)
	}
	if rows.Err() != nil {
		return nil, errStorage
	}
	return out, nil
}
