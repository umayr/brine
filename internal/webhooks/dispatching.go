package webhooks

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"runtime/debug"
	"slices"
	"time"
)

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
		tick, wake := ticker.C, s.changes()
		if s.resting(ctx) {
			tick = nil
		} else {
			wake = nil
		}
		select {
		case <-ctx.Done():
		case <-wake:
		case <-tick:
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
		reason, late := r.Binding.late(r.since(), r.UpdatedAt)
		switch {
		case !stands:
			r.Status, r.Reason = StatusCancelled, ReasonTriggerRevoked
		case late:
			r.Status, r.Reason = StatusCancelled, reason
		default:
			r.Status = StatusRunning
		}
		if r.Status == StatusCancelled && r.Waited() {
			if e := closeWaited(ctx, tx, r.ID, r.Reason, r.UpdatedAt); e != nil {
				return e
			}
		}
		if e := saveRequest(ctx, tx, r, StatusAccepted); e != nil {
			return e
		}
		if r.Reason == ReasonQueuedTooLong && r.Binding.Schedule != nil {
			return s.publishSkipped(ctx, tx, r)
		}
		return nil
	})
	return r, e
}

// nextIncoming is the oldest queued request that can be claimed now, or one
// that has waited too long to be, or ErrNotFound. A stack runs one request at a
// time, none after an unknown outcome, and a target perTarget besides backups. A
// scheduled one also waits while others work on its stack, and a signed one while
// webhooks are off.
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
		_, late := t.late(w.since(), s.now())
		if late || !w.held && (s.on() || !t.signed()) && (t.Action == ActionBackup || w.running < perTarget) && !(t.Schedule != nil && s.busy(ctx, t)) {
			return w.IncomingRequest, nil
		}
	}
	return IncomingRequest{}, ErrNotFound
}

// unconfirmed is the result of a run that did not say how it ended.
var unconfirmed = TriggerResult{Status: StatusUnknown, Reason: ReasonUnconfirmed}

func safeExecute(ctx context.Context, d TriggerDispatcher, t Trigger, r IncomingRequest) (result TriggerResult) {
	defer func() {
		// The value is not logged: it can hold configuration.
		if value := recover(); value != nil {
			log.Printf("webhooks: recovered a panic while running %s for request %s: %T\n%s", t.Action, r.ID, value, debug.Stack())
			result = unconfirmed
		}
	}()
	return d.Execute(ctx, t, r)
}

// backupRunTimeout is how long a backup job's answer is waited for, the longest
// Brine reads a host's answer to one. saveRunTimeout is the same for a save of
// the stack's data, whose first can be long and whose plan says no limit. A
// request that is waited for no longer goes on, and is followed: it is recorded
// as neither failed nor succeeded until the host says.
const (
	backupRunTimeout = 2 * time.Hour
	saveRunTimeout   = 24 * time.Hour
)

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
	if r.Status != StatusCancelled {
		s.incoming.beside.Go(func() { s.run(ctx, r) })
	}
	return true, nil
}

// runTimeout is how long a request of t is waited for.
func (s *dispatching) runTimeout(t Trigger) time.Duration {
	switch {
	case t.SavesData():
		return saveRunTimeout
	case t.Action == ActionBackup:
		return backupRunTimeout
	}
	return s.cfg.RunTimeout
}

// run dispatches one claimed request and records how it ended.
func (s *dispatching) run(ctx context.Context, claimed IncomingRequest) {
	r, t := claimed, claimed.Binding
	result := TriggerResult{Status: StatusRejected, Reason: ReasonAdmissionDenied}
	runCtx, cancel := context.WithTimeout(ctx, s.runTimeout(t))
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
	if !slices.Contains([]RequestStatus{StatusCompleted, StatusRejected, StatusUnknown, StatusWaiting}, result.Status) {
		result = unconfirmed
	}
	if len(result.OperationID) > 256 || len(result.Outcome) > 128 || len(result.Reason) > 128 {
		result = TriggerResult{Status: StatusUnknown, Reason: ReasonInvalidResult}
	}
	if result.Status == StatusUnknown && result.Outcome == "" {
		result.Outcome = OutcomeUnknown
	}
	was := r.Status
	r.Status, r.OperationID, r.Outcome, r.Reason = result.Status, result.OperationID, result.Outcome, result.Reason
	if result.Deploy != nil {
		r.Deploy = result.Deploy
	}
	r.UpdatedAt = s.now()
	r.Job = result.Job
	ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	if e := s.inTx(ctx, func(tx *sql.Tx) error {
		if e := saveRequest(ctx, tx, r, was); e != nil {
			return e
		}
		// One that was held keeps its operation open until here, where the
		// dispatcher did not end it.
		if r.Waited() && r.Status == StatusRejected {
			if e := closeWaited(ctx, tx, r.ID, r.Reason, r.UpdatedAt); e != nil {
				return e
			}
		}
		return holdFailed(ctx, tx, r)
	}); e != nil {
		return e
	}
	if r.Status == StatusRejected {
		_ = s.journal.recordRejectedRequest(ctx, r) // or later by reconcileRejectedRequests
	}
	return nil
}

// perTarget is how many requests run side by side on one target, backups not
// counted. An agent takes only two uploads at once.
const perTarget = 2

// grantStands reports whether what t was queued under is still as it was. A run
// step other than a backup has nothing stored to compare with.
func grantStands(ctx context.Context, tx *sql.Tx, t Trigger, now time.Time) (bool, error) {
	if !t.Enabled || t.Expired(now) {
		return false, nil
	}
	if t.Step && t.Action != ActionBackup {
		return true, nil
	}
	t.Step = false
	return admission{trigger: t, config: marshal(t)}.stands(ctx, tx)
}

// admitIncoming is the dispatch linearization point, AFTER external validation.
// Revocation/expiry before this transaction prevents execution. Once durably
// admitted, an in-flight action may finish, but it is never replayed.
func (s *requests) admitIncoming(ctx context.Context, r *IncomingRequest) (bool, error) {
	var allowed bool
	e := s.inTx(ctx, func(tx *sql.Tx) (e error) {
		if allowed, e = grantStands(ctx, tx, r.Binding, s.now()); e != nil {
			return e
		}
		r.UpdatedAt = s.now()
		reason, late := r.Binding.late(r.since(), r.UpdatedAt)
		switch {
		case !allowed:
			r.Status, r.Reason = StatusCancelled, ReasonTriggerRevoked
		case late:
			allowed = false
			r.Status, r.Reason = StatusCancelled, reason
		default:
			r.Reason = ReasonDispatchAdmitted
		}
		if r.Status == StatusCancelled && r.Waited() {
			if e := closeWaited(ctx, tx, r.ID, r.Reason, r.UpdatedAt); e != nil {
				return e
			}
		}
		return saveRequest(ctx, tx, *r, StatusRunning)
	})
	return allowed && e == nil, e
}

// follow records how a sent deploy ended, once its record says.
func (s *dispatching) follow(ctx context.Context, r IncomingRequest) {
	settler, ok := s.does.(Settler)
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
func (s *dispatching) resumeSettling(ctx context.Context) error {
	sent, e := requestsWhere(ctx, s.db, "status='running'")
	if e != nil {
		return e
	}
	for _, r := range sent {
		s.incoming.beside.Go(func() { s.follow(ctx, r) })
	}
	return nil
}

// settleUnknown ends the unknown requests whose deploy's record is settled by
// now, so that a stack is not held for what its History already answers. It
// runs once a minute and reads one record for each unknown request.
func (s *dispatching) settleUnknown(ctx context.Context) error {
	settler, ok := s.does.(Settler)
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
		if result.Status == StatusUnknown {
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
