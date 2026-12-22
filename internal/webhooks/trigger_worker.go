package webhooks

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"time"
)

// A known-stopped worker cannot promise processing for new work. Initial
// offline/component services remain usable; authenticated duplicates are reads.
func (s *Service) incomingAdmissionAvailable() bool {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	return !s.closed && (s.incomingDone == nil || s.incomingRunning)
}

func (s *Service) recoverIncoming(ctx context.Context) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return errStorage
	}
	defer tx.Rollback()
	rows, e := tx.QueryContext(ctx, "SELECT record FROM incoming_requests WHERE status='running'")
	if e != nil {
		return errStorage
	}
	out := []IncomingRequest{}
	for rows.Next() {
		var b []byte
		var r IncomingRequest
		if rows.Scan(&b) != nil || json.Unmarshal(b, &r) != nil {
			rows.Close()
			return errStorage
		}
		r.Status = "unknown"
		r.Outcome = "unknown"
		r.Reason = "restart_requires_inspection"
		r.UpdatedAt = s.now()
		out = append(out, r)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return errStorage
	}
	for _, r := range out {
		var terminalBytes []byte
		e = tx.QueryRowContext(ctx, "SELECT terminal FROM lifecycle_records WHERE id=?", r.ID).Scan(&terminalBytes)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return errStorage
		}
		if len(terminalBytes) > 0 {
			var terminal Event
			if json.Unmarshal(terminalBytes, &terminal) != nil || !validEvent(terminal) || terminal.OperationID != r.ID {
				return errStorage
			}
			r.OperationID = terminal.OperationID
			r.Outcome = terminal.Outcome
			r.Reason = terminal.Reason
			switch terminal.Type {
			case "operation.completed":
				r.Status = "completed"
			case "operation.rejected":
				r.Status = "rejected"
				if terminal.Reason == "interactive_review_required" {
					r.Status = "awaiting_review"
				}
			case "operation.outcome_unknown":
				r.Status = "unknown"
			default:
				return errStorage
			}
		}
		if _, e = tx.ExecContext(ctx, "UPDATE incoming_requests SET record=?,status=?,updated=? WHERE id=?", marshal(r), r.Status, encodeTime(r.UpdatedAt), r.ID); e != nil {
			return errStorage
		}
	}
	if tx.Commit() != nil {
		return errStorage
	}
	return nil
}

func (s *Service) RunTriggers(ctx context.Context, dispatcher TriggerDispatcher) error {
	if dispatcher == nil {
		return ErrUnsupported
	}
	s.lifecycle.Lock()
	if s.closed || s.incomingRunning {
		s.lifecycle.Unlock()
		return ErrConflict
	}
	s.incomingRunning = true
	ctx, s.incomingCancel = context.WithCancel(ctx)
	s.incomingDone = make(chan struct{})
	done := s.incomingDone
	s.lifecycle.Unlock()
	defer func() { s.lifecycle.Lock(); close(done); s.incomingRunning = false; s.lifecycle.Unlock() }()
	// Runs before the above: a stopping worker waits for its backups to record
	// how they ended.
	defer func() { s.incomingCancel(); s.backups.Wait() }()
	if ctx.Err() != nil {
		return nil
	}
	if e := s.recoverIncoming(ctx); e != nil {
		if ctx.Err() != nil {
			return nil
		}
		return e
	}
	if e := s.cancelPendingSchedules(ctx); e != nil {
		return e
	}
	lastMinute := s.now().UTC().Truncate(time.Minute)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return nil
		}
		now := s.now()
		if advanceScheduleMinute(&lastMinute, now) {
			if e := s.queueSchedules(ctx, now); e != nil {
				return e
			}
		}
		executed, e := s.executeOne(ctx, dispatcher)
		if e != nil {
			if ctx.Err() != nil {
				return nil
			}
			return e
		}
		if executed {
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// advanceScheduleMinute observes clock corrections without dispatching on a
// rewind. Later forward ticks should not wait for the previous high-water mark.
func advanceScheduleMinute(last *time.Time, now time.Time) bool {
	minute := now.UTC().Truncate(time.Minute)
	forward := minute.After(*last)
	*last = minute
	return forward
}

func (s *Service) claimIncoming(ctx context.Context) (IncomingRequest, Trigger, error) {
	var r IncomingRequest
	var t Trigger
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return r, t, errStorage
	}
	defer tx.Rollback()
	var record, binding, current []byte
	e = tx.QueryRowContext(ctx, "SELECT record,binding FROM incoming_requests WHERE status='accepted' ORDER BY created,id LIMIT 1").Scan(&record, &binding)
	if errors.Is(e, sql.ErrNoRows) {
		return r, t, sql.ErrNoRows
	}
	if e != nil || json.Unmarshal(record, &r) != nil || json.Unmarshal(binding, &t) != nil {
		return r, t, errStorage
	}
	e = tx.QueryRowContext(ctx, "SELECT config FROM triggers WHERE id=?", t.ID).Scan(&current)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return r, t, errStorage
	}
	r.UpdatedAt = s.now()
	r.Status = "running"
	if e != nil || !bytes.Equal(current, binding) || !t.Enabled || t.expired(s.now()) {
		r.Status = "cancelled"
		r.Reason = "trigger_revoked"
	}
	if _, e = tx.ExecContext(ctx, "UPDATE incoming_requests SET status=?,record=?,updated=? WHERE id=?", r.Status, marshal(r), encodeTime(r.UpdatedAt), r.ID); e != nil {
		return r, t, errStorage
	}
	if tx.Commit() != nil {
		return r, t, errStorage
	}
	return r, t, nil
}

func safeExecute(ctx context.Context, d TriggerDispatcher, t Trigger, r IncomingRequest) (result TriggerResult) {
	defer func() {
		if recover() != nil {
			result = TriggerResult{Status: "unknown", Outcome: "unknown", Reason: "execution_unconfirmed"}
		}
	}()
	return d.Execute(ctx, t, r)
}

// backupRunTimeout is how long a backup's answer is waited for, the longest
// Brine reads a host's answer at all.
const backupRunTimeout = 2 * time.Hour

// executeOne claims and dispatches the oldest queued request. A backup can run
// for hours, so it runs beside the queue, and one stack's backup does not make
// another miss its time. A stack still has only one request at a time.
func (s *Service) executeOne(ctx context.Context, d TriggerDispatcher) (bool, error) {
	r, t, e := s.claimIncoming(ctx)
	if errors.Is(e, sql.ErrNoRows) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	if r.Status == "cancelled" {
		return true, nil
	}
	result := TriggerResult{Status: "rejected", Reason: "admission_denied"}
	timeout := 6 * time.Minute
	if t.Action == ActionBackup {
		timeout = backupRunTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	started := false
	defer func() {
		if !started {
			cancel()
		}
	}()
	validationErr := d.Validate(runCtx, t)
	if errors.Is(validationErr, ErrTargetRetired) {
		result.Reason = "target_retired"
	}
	if validationErr == nil {
		admitted, err := s.admitIncoming(runCtx, &r, t)
		if err != nil {
			return true, err
		}
		if !admitted {
			return true, nil
		}
		if t.Action == ActionBackup {
			started = true
			s.backups.Add(1)
			go func() {
				defer s.backups.Done()
				defer cancel()
				// A record that cannot be saved stays running, and the next start
				// reads it as unknown.
				if s.finishIncoming(r, t, safeExecute(runCtx, d, t, r)) != nil {
					log.Print("webhooks: a backup's result could not be recorded; inspect the request and the stack's history")
				}
			}()
			return true, nil
		}
		result = safeExecute(runCtx, d, t, r)
	}
	return true, s.finishIncoming(r, t, result)
}

// finishIncoming records how a claimed request ended.
func (s *Service) finishIncoming(r IncomingRequest, t Trigger, result TriggerResult) error {
	if !contains([]string{"completed", "awaiting_review", "rejected", "unknown"}, result.Status) {
		result = TriggerResult{Status: "unknown", Outcome: "unknown", Reason: "execution_unconfirmed"}
	}
	if len(result.OperationID) > 256 || len(result.Outcome) > 128 || len(result.Reason) > 128 {
		result = TriggerResult{Status: "unknown", Outcome: "unknown", Reason: "invalid_execution_result"}
	}
	if result.Status == "unknown" && result.Outcome == "" {
		result.Outcome = "unknown"
	}
	r.Status = result.Status
	// An uncertain response cannot replace the slot ID persisted at admission.
	if result.Status != "unknown" || r.OperationID == "" {
		r.OperationID = result.OperationID
	}
	r.Outcome = result.Outcome
	r.Reason = result.Reason
	r.UpdatedAt = s.now()
	saveCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	_, e := s.db.ExecContext(saveCtx, "UPDATE incoming_requests SET status=?,record=?,updated=? WHERE id=? AND status='running'", r.Status, marshal(r), encodeTime(r.UpdatedAt), r.ID)
	if e != nil {
		return errStorage
	}
	if r.Status == "rejected" {
		_ = s.recordRejectedRequest(saveCtx, r, t)
	}
	return nil
}
