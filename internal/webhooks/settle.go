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
	rows, e := s.db.QueryContext(ctx, "SELECT record,binding FROM incoming_requests WHERE status='running'")
	if e != nil {
		return errStorage
	}
	defer rows.Close()
	var sent []IncomingRequest
	var grants []Trigger
	for rows.Next() {
		var record, binding []byte
		var r IncomingRequest
		var t Trigger
		if rows.Scan(&record, &binding) != nil || json.Unmarshal(record, &r) != nil || json.Unmarshal(binding, &t) != nil {
			return errStorage
		}
		sent, grants = append(sent, r), append(grants, t)
	}
	if e = rows.Err(); e != nil {
		return errors.Join(errStorage, e)
	}
	for i := range sent {
		s.runs.Add(1)
		go func() {
			defer s.runs.Done()
			s.follow(ctx, d, sent[i], grants[i])
		}()
	}
	return nil
}
