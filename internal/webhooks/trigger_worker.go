package webhooks

import (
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
		// One that noted its deploy is settled from the deploy's record.
		if len(terminalBytes) == 0 && r.Deploy != nil {
			continue
		}
		r.Status = "unknown"
		r.Outcome = "unknown"
		r.Reason = "restart_requires_inspection"
		r.UpdatedAt = s.now()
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
	s.updates, _ = dispatcher.(UpdateChooser)
	ctx, s.incomingCancel = context.WithCancel(ctx)
	s.incomingDone = make(chan struct{})
	done := s.incomingDone
	s.lifecycle.Unlock()
	defer func() { s.lifecycle.Lock(); close(done); s.incomingRunning = false; s.lifecycle.Unlock() }()
	// Runs before the above: a stopping worker waits for what it runs to record
	// how it ended.
	defer func() { s.incomingCancel(); s.runs.Wait() }()
	if ctx.Err() != nil {
		return nil
	}
	// Each step is tried until storage takes it, so an error here means only
	// that the worker is stopping.
	retry := func(step func() error) bool { return s.untilStored(ctx, &s.incomingFailing, step) == nil }
	if !retry(func() error { return errors.Join(s.setAsideDamaged(ctx), s.recoverIncoming(ctx)) }) || !retry(func() error { return s.resumeSettling(ctx, dispatcher) }) {
		return nil
	}
	// The first pass queues what came due while Brine was away, within the limit.
	var lastMinute time.Time
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return nil
		}
		// A record that stops reading is set aside, so that it does not stop
		// the queue.
		checked := func(e error) error {
			if e != nil {
				_ = s.setAsideDamaged(ctx)
			}
			return e
		}
		if advanceScheduleMinute(&lastMinute, s.now()) && !retry(func() error {
			return checked(errors.Join(s.settleUnknown(ctx, dispatcher), s.queueSchedules(ctx, s.now())))
		}) {
			return nil
		}
		// Only claiming returns an error here: nothing was sent, so trying
		// again sends nothing twice.
		started := false
		if !retry(func() (e error) { started, e = s.startOne(ctx, dispatcher); return checked(e) }) {
			return nil
		}
		if started {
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

func (s *Service) claimIncoming(ctx context.Context, busy func(Trigger) bool) (IncomingRequest, Trigger, error) {
	var r IncomingRequest
	var t Trigger
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return r, t, errStorage
	}
	defer tx.Rollback()
	r, t, late, e := s.nextIncoming(ctx, tx, busy)
	if e != nil {
		return r, t, e
	}
	stands, e := grantStands(ctx, tx, t, s.now())
	if e != nil {
		return r, t, e
	}
	r.UpdatedAt = s.now()
	r.Status = "running"
	if !stands {
		r.Status = "cancelled"
		r.Reason = "trigger_revoked"
	} else if late {
		r.Status = "cancelled"
		r.Reason, _ = t.late(r.CreatedAt, s.now())
	}
	if _, e = tx.ExecContext(ctx, "UPDATE incoming_requests SET status=?,record=?,updated=? WHERE id=?", r.Status, marshal(r), encodeTime(r.UpdatedAt), r.ID); e != nil {
		return r, t, errStorage
	}
	if r.Reason == "queued_too_long" && t.Schedule != nil {
		if e = s.publishSkipped(ctx, tx, r, t); e != nil {
			return r, t, e
		}
	}
	if tx.Commit() != nil {
		return r, t, errStorage
	}
	return r, t, nil
}

// nextIncoming is the oldest queued request that can be claimed now, or one
// that has waited too long to be. A stack runs one request at a time, none
// after an unknown outcome, and a target perTarget besides backups. A
// scheduled one also waits while busy says others work on its stack.
func (s *Service) nextIncoming(ctx context.Context, tx *sql.Tx, busy func(Trigger) bool) (r IncomingRequest, t Trigger, late bool, e error) {
	const sameTarget = `json_extract(CAST(o.binding AS TEXT),'$.target_id')=json_extract(CAST(q.binding AS TEXT),'$.target_id')`
	rows, e := tx.QueryContext(ctx, `SELECT record,binding,
 EXISTS(SELECT 1 FROM incoming_requests o WHERE o.status IN ('running','unknown') AND `+sameTarget+` AND json_extract(CAST(o.binding AS TEXT),'$.stack_id')=json_extract(CAST(q.binding AS TEXT),'$.stack_id')),
 (SELECT COUNT(*) FROM incoming_requests o WHERE o.status='running' AND `+sameTarget+` AND json_extract(CAST(o.binding AS TEXT),'$.action')<>'backup')
 FROM incoming_requests q WHERE status='accepted' ORDER BY created,id`)
	if e != nil {
		return r, t, false, errStorage
	}
	defer rows.Close()
	for rows.Next() {
		var record, binding []byte
		var held bool
		var running int
		r, t = IncomingRequest{}, Trigger{}
		if rows.Scan(&record, &binding, &held, &running) != nil || json.Unmarshal(record, &r) != nil || json.Unmarshal(binding, &t) != nil {
			return r, t, false, errStorage
		}
		_, late = t.late(r.CreatedAt, s.now())
		if !late && (held || t.Action != ActionBackup && running >= perTarget || t.Schedule != nil && busy != nil && busy(t)) {
			continue
		}
		return r, t, late, nil
	}
	if rows.Err() != nil {
		return r, t, false, errStorage
	}
	return r, t, false, sql.ErrNoRows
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

// startOne claims the next queued request and runs it beside the queue, so one
// stack's long deploy or backup does not make another stack's wait.
func (s *Service) startOne(ctx context.Context, d TriggerDispatcher) (bool, error) {
	var busy func(Trigger) bool
	if checker, ok := d.(BusyChecker); ok {
		busy = func(t Trigger) bool { return checker.Busy(ctx, t) }
	}
	r, t, e := s.claimIncoming(ctx, busy)
	if errors.Is(e, sql.ErrNoRows) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	if r.Status != "cancelled" {
		s.runs.Add(1)
		go func() {
			defer s.runs.Done()
			s.run(ctx, d, r, t)
		}()
	}
	return true, nil
}

// run dispatches one claimed request and records how it ended.
func (s *Service) run(ctx context.Context, d TriggerDispatcher, r IncomingRequest, t Trigger) {
	result := TriggerResult{Status: "rejected", Reason: "admission_denied"}
	timeout := s.cfg.RunTimeout
	if t.Action == ActionBackup {
		timeout = backupRunTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if d.Validate(runCtx, t) == nil {
		var admitted bool
		claimed := r
		if s.untilStored(ctx, &s.incomingFailing, func() (e error) {
			r = claimed
			admitted, e = s.admitIncoming(ctx, &r, t)
			return e
		}) != nil || !admitted {
			return
		}
		result = safeExecute(runCtx, d, t, r)
	}
	if result.Status == StatusSent {
		// The deploy goes on past this request's time limit.
		r.Deploy = result.Deploy
		if ref := r.Deploy; ref != nil && s.untilStored(ctx, &s.incomingFailing, func() error { return s.NoteDeploy(ctx, r.ID, *ref) }) != nil {
			return
		}
		s.follow(ctx, d, r, t)
		return
	}
	s.recordResult(ctx, r, t, result)
}

// recordResult saves how a claimed request ended, however long storage takes to
// accept it. One Brine stops before saving stays running, and the next start
// reads it as unknown.
func (s *Service) recordResult(ctx context.Context, r IncomingRequest, t Trigger, result TriggerResult) {
	if s.untilStored(ctx, &s.incomingFailing, func() error { return s.finishIncoming(r, t, result) }) != nil {
		log.Print("webhooks: a request's result could not be recorded; inspect the request and the stack's history")
	}
}

// finishIncoming records how a claimed request ended.
func (s *Service) finishIncoming(r IncomingRequest, t Trigger, result TriggerResult) error {
	if !contains([]string{"completed", "rejected", "unknown"}, result.Status) {
		result = TriggerResult{Status: "unknown", Outcome: "unknown", Reason: "execution_unconfirmed"}
	}
	if len(result.OperationID) > 256 || len(result.Outcome) > 128 || len(result.Reason) > 128 {
		result = TriggerResult{Status: "unknown", Outcome: "unknown", Reason: "invalid_execution_result"}
	}
	if result.Status == "unknown" && result.Outcome == "" {
		result.Outcome = "unknown"
	}
	was := r.Status
	r.Status = result.Status
	r.OperationID = result.OperationID
	r.Outcome = result.Outcome
	r.Reason = result.Reason
	if result.Deploy != nil {
		r.Deploy = result.Deploy
	}
	r.UpdatedAt = s.now()
	saveCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	tx, e := s.db.BeginTx(saveCtx, nil)
	if e != nil {
		return errStorage
	}
	defer tx.Rollback()
	if _, e = tx.ExecContext(saveCtx, "UPDATE incoming_requests SET status=?,record=?,updated=? WHERE id=? AND status=?", r.Status, marshal(r), encodeTime(r.UpdatedAt), r.ID, was); e != nil {
		return errStorage
	}
	if e = holdFailed(saveCtx, tx, r, t); e != nil {
		return e
	}
	if tx.Commit() != nil {
		return errStorage
	}
	if r.Status == "rejected" {
		_ = s.recordRejectedRequest(saveCtx, r, t)
	}
	return nil
}
