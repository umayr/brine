package webhooks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"time"
)

// requests is the queue. A known-stopped worker cannot promise processing for new
// work. Initial offline/component services remain usable; authenticated
// duplicates are reads.
type requests struct {
	*database
	journal  *journal
	incoming worker
}

// dispatching is the queue at work, for as long as RunTriggers runs.
type dispatching struct {
	*requests
	does TriggerDispatcher
}

// busy says others work on the stack of t.
func (s *dispatching) busy(ctx context.Context, t Trigger) bool {
	checker, ok := s.does.(BusyChecker)
	return ok && checker.Busy(ctx, t)
}

// recoverIncoming ends what an earlier Brine was running: as its operation says,
// or as unknown.
func (s *requests) recoverIncoming(ctx context.Context) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		running, e := records[IncomingRequest](ctx, tx, "SELECT record FROM incoming_requests WHERE status='running'")
		if e != nil {
			return e
		}
		for _, r := range running {
			var stored []byte
			e := one(ctx, tx, "SELECT terminal FROM lifecycle_records WHERE id=?", r.ID).into(&stored)
			if e != nil && !errors.Is(e, ErrNotFound) {
				return e
			}
			r.UpdatedAt = s.now()
			if len(stored) > 0 {
				var terminal Event
				if json.Unmarshal(stored, &terminal) != nil || !validEvent(terminal) || terminal.OperationID != r.ID || endedAs[terminal.Type] == "" {
					return storage(errDamaged)
				}
				r.Status, r.OperationID, r.Outcome, r.Reason = endedAs[terminal.Type], terminal.OperationID, terminal.Outcome, terminal.Reason
			} else if r.Deploy != nil {
				continue // settled from the deploy's record
			} else {
				r.Status, r.Outcome, r.Reason = "unknown", "unknown", "restart_requires_inspection"
			}
			if e := saveRequest(ctx, tx, r, "running"); e != nil {
				return e
			}
		}
		return nil
	})
}

// endedAs is the status of a request whose operation ended so.
var endedAs = map[string]string{
	"operation.completed":       "completed",
	"operation.rejected":        "rejected",
	"operation.outcome_unknown": "unknown",
}

func (s *Service) RunTriggers(ctx context.Context, dispatcher TriggerDispatcher) error {
	if dispatcher == nil {
		return ErrUnsupported
	}
	ctx, end, e := s.incoming.begin(ctx)
	if e != nil {
		return e
	}
	// A stopping worker waits for what it runs to record how it ended.
	defer end()
	(&dispatching{s.requests, dispatcher}).loop(ctx)
	return nil
}

func (s *dispatching) loop(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	// Each step is tried until storage takes it, so an error here means only
	// that the worker is stopping.
	retry := func(step func() error) bool { return s.incoming.untilStored(ctx, step) == nil }
	if !retry(func() error { return errors.Join(s.setAsideDamaged(ctx), s.recoverIncoming(ctx)) }) || !retry(func() error { return s.resumeSettling(ctx) }) {
		return
	}
	// A record that stops reading is set aside, so that it does not stop the
	// queue.
	checked := func(e error) error {
		if e != nil {
			_ = s.setAsideDamaged(ctx)
		}
		return e
	}
	// The first pass queues what came due while Brine was away, within the limit.
	var lastMinute time.Time
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if advanceScheduleMinute(&lastMinute, s.now()) && !retry(func() error {
			return checked(errors.Join(s.settleUnknown(ctx), s.queueSchedules(ctx, s.now())))
		}) {
			return
		}
		// Only claiming returns an error here: nothing was sent, so trying
		// again sends nothing twice.
		started := false
		if !retry(func() (e error) { started, e = s.startOne(ctx); return checked(e) }) {
			return
		}
		if started {
			continue
		}
		select {
		case <-ctx.Done():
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

func (s *dispatching) claimIncoming(ctx context.Context) (IncomingRequest, error) {
	var r IncomingRequest
	e := s.inTx(ctx, func(tx *sql.Tx) (e error) {
		if r, e = s.nextIncoming(ctx, tx); e != nil {
			return e
		}
		stands, e := grantStands(ctx, tx, r.Binding, s.now())
		if e != nil {
			return e
		}
		r.UpdatedAt = s.now()
		reason, late := r.Binding.late(r.CreatedAt, r.UpdatedAt)
		switch {
		case !stands:
			r.Status, r.Reason = "cancelled", "trigger_revoked"
		case late:
			r.Status, r.Reason = "cancelled", reason
		default:
			r.Status = "running"
		}
		if e := saveRequest(ctx, tx, r, "accepted"); e != nil {
			return e
		}
		if r.Reason == "queued_too_long" && r.Binding.Schedule != nil {
			return s.publishSkipped(ctx, tx, r)
		}
		return nil
	})
	return r, e
}

// nextIncoming is the oldest queued request that can be claimed now, or one
// that has waited too long to be, or ErrNotFound. A stack runs one request at a
// time, none after an unknown outcome, and a target perTarget besides backups. A
// scheduled one also waits while others work on its stack.
func (s *dispatching) nextIncoming(ctx context.Context, tx *sql.Tx) (IncomingRequest, error) {
	const sameTarget = `json_extract(CAST(o.binding AS TEXT),'$.target_id')=json_extract(CAST(q.binding AS TEXT),'$.target_id')`
	type waiting struct {
		IncomingRequest
		held    bool
		running int
	}
	for w, e := range each(ctx, tx, func(w *waiting) []any {
		return []any{jsonColumn{&w.IncomingRequest}, jsonColumn{&w.Binding}, &w.held, &w.running}
	}, `SELECT record,binding,
 EXISTS(SELECT 1 FROM incoming_requests o WHERE o.status IN ('running','unknown') AND `+sameTarget+` AND json_extract(CAST(o.binding AS TEXT),'$.stack_id')=json_extract(CAST(q.binding AS TEXT),'$.stack_id')),
 (SELECT COUNT(*) FROM incoming_requests o WHERE o.status='running' AND `+sameTarget+` AND json_extract(CAST(o.binding AS TEXT),'$.action')<>'backup')
 FROM incoming_requests q WHERE status='accepted' ORDER BY created,id`) {
		if e != nil {
			return IncomingRequest{}, e
		}
		t := w.Binding
		_, late := t.late(w.CreatedAt, s.now())
		if late || !w.held && (t.Action == ActionBackup || w.running < perTarget) && !(t.Schedule != nil && s.busy(ctx, t)) {
			return w.IncomingRequest, nil
		}
	}
	return IncomingRequest{}, ErrNotFound
}

// unconfirmed is the result of a run that did not say how it ended.
var unconfirmed = TriggerResult{Status: "unknown", Reason: "execution_unconfirmed"}

func safeExecute(ctx context.Context, d TriggerDispatcher, t Trigger, r IncomingRequest) (result TriggerResult) {
	defer func() {
		if recover() != nil {
			result = unconfirmed
		}
	}()
	return d.Execute(ctx, t, r)
}

// backupRunTimeout is how long a backup's answer is waited for, the longest
// Brine reads a host's answer at all.
const backupRunTimeout = 2 * time.Hour

// startOne claims the next queued request and runs it beside the queue, so one
// stack's long deploy or backup does not make another stack's wait.
func (s *dispatching) startOne(ctx context.Context) (bool, error) {
	r, e := s.claimIncoming(ctx)
	if errors.Is(e, ErrNotFound) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	if r.Status != "cancelled" {
		s.incoming.beside.Go(func() { s.run(ctx, r) })
	}
	return true, nil
}

// run dispatches one claimed request and records how it ended.
func (s *dispatching) run(ctx context.Context, claimed IncomingRequest) {
	r, t := claimed, claimed.Binding
	result := TriggerResult{Status: "rejected", Reason: "admission_denied"}
	timeout := s.cfg.RunTimeout
	if t.Action == ActionBackup {
		timeout = backupRunTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if s.does.Validate(runCtx, t) == nil {
		var admitted bool
		if s.incoming.untilStored(ctx, func() (e error) {
			r = claimed
			admitted, e = s.admitIncoming(ctx, &r)
			return e
		}) != nil || !admitted {
			return
		}
		result = safeExecute(runCtx, s.does, t, r)
	}
	if result.Status == StatusSent {
		// The deploy goes on past this request's time limit.
		r.Deploy = result.Deploy
		if ref := r.Deploy; ref != nil && s.incoming.untilStored(ctx, func() error { return s.NoteDeploy(ctx, r.ID, *ref) }) != nil {
			return
		}
		s.follow(ctx, r)
		return
	}
	s.recordResult(ctx, r, result)
}

// recordResult saves how a claimed request ended, however long storage takes to
// accept it. One Brine stops before saving stays running, and the next start
// reads it as unknown.
func (s *requests) recordResult(ctx context.Context, r IncomingRequest, result TriggerResult) {
	if s.incoming.untilStored(ctx, func() error { return s.finishIncoming(r, result) }) != nil {
		log.Print("webhooks: a request's result could not be recorded; inspect the request and the stack's history")
	}
}

// finishIncoming records how a claimed request ended.
func (s *requests) finishIncoming(r IncomingRequest, result TriggerResult) error {
	if !slices.Contains([]string{"completed", "rejected", "unknown"}, result.Status) {
		result = unconfirmed
	}
	if len(result.OperationID) > 256 || len(result.Outcome) > 128 || len(result.Reason) > 128 {
		result = TriggerResult{Status: "unknown", Reason: "invalid_execution_result"}
	}
	if result.Status == "unknown" && result.Outcome == "" {
		result.Outcome = "unknown"
	}
	was := r.Status
	r.Status, r.OperationID, r.Outcome, r.Reason = result.Status, result.OperationID, result.Outcome, result.Reason
	if result.Deploy != nil {
		r.Deploy = result.Deploy
	}
	r.UpdatedAt = s.now()
	ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	if e := s.inTx(ctx, func(tx *sql.Tx) error {
		if e := saveRequest(ctx, tx, r, was); e != nil {
			return e
		}
		return holdFailed(ctx, tx, r)
	}); e != nil {
		return e
	}
	if r.Status == "rejected" {
		_ = s.journal.recordRejectedRequest(ctx, r) // or later by reconcileRejectedRequests
	}
	return nil
}
