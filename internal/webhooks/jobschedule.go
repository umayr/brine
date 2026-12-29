package webhooks

import (
	"context"
	"database/sql"
	"time"
)

// A job schedule is a trigger that runs one job of a stack, one for each job. It
// is queued, recorded and dispatched as a scheduled backup is, has no credential
// and no end date, and admits the same. Unlike a backup, it may run many times a
// day, so it keeps less.

// ActionJob is only ever scheduled, or asked for with RunJobNow.
const ActionJob = "job"

// ranRun is the SQL test for a request that ran or was refused, rather than
// queued, running or left out.
const ranRun = "status IN ('completed','rejected','unknown','resolved')"

// queueJob is queueDaily for a job. A time that comes while the job's last run
// still goes is left out without a record.
func (s *dispatching) queueJob(ctx context.Context, tx *sql.Tx, t Trigger, now time.Time) error {
	slot, e := t.Schedule.Latest(now)
	if e != nil {
		return storage(e)
	}
	if !t.UpdatedAt.Before(slot) {
		return nil
	}
	key := t.Schedule.key(slot)
	// It has a record, a later time has one, or a run was going at it. One that
	// is queued and late is cancelled at its claim.
	if n, e := count(ctx, tx, `SELECT COUNT(*) FROM incoming_requests WHERE trigger_id=? AND (idempotency_key=? OR status='running'
 OR status='accepted' AND created>=? OR created>=? AND substr(idempotency_key,1,4)<>? OR `+ranRun+` AND updated>=?)`,
		t.ID, key, encodeTime(now.Add(-t.Schedule.lateLimit())), encodeTime(slot), backupNowPrefix, encodeTime(slot)); e != nil || n > 0 {
		return e
	}
	total, queued, e := queueSize(ctx, tx)
	if e != nil || total >= maxRequests {
		return e
	}
	unresolved, e := count(ctx, tx, unresolvedRequests, t.StackID, t.TargetID)
	if e != nil {
		return e
	}
	r := IncomingRequest{ID: newID("req_"), TriggerID: t.ID, IdempotencyKey: key, Status: StatusCancelled, Binding: t, CreatedAt: slot.UTC(), UpdatedAt: now}
	switch {
	case now.Sub(slot) > t.Schedule.lateLimit():
		r.Reason = ReasonScheduleMissed
	case unresolved > 0:
		r.Reason = ReasonScheduleBusy
	case queued >= maxQueued:
		r.Reason = ReasonQueueFull
	default:
		r.Status, r.Reason = StatusAccepted, ReasonScheduleDue
		return saveRequest(ctx, tx, r, "")
	}
	// The job's own unknown outcome says it, and one record says a reason that
	// goes on.
	last, e := firstRecord[IncomingRequest](ctx, tx, "SELECT record FROM incoming_requests WHERE trigger_id=?"+newestFirst, t.ID)
	if e != nil || last != nil && (last.Status == StatusUnknown || last.Status == StatusCancelled && last.Reason == r.Reason) {
		return e
	}
	if e := saveRequest(ctx, tx, r, ""); e != nil {
		return e
	}
	return s.publishSkipped(ctx, tx, r)
}

// thinJobRuns keeps of a job schedule what a person may still ask about, once r
// is saved: every failed and unknown run, the newest record, the newest success
// and the newest that ran. Older successes and times left out go, and so do
// older refusals that say what r says, of which nothing was sent.
func thinJobRuns(ctx context.Context, tx *sql.Tx, r IncomingRequest) error {
	if r.Status == StatusAccepted || r.Status == StatusRunning {
		return nil
	}
	refused := ""
	if r.Status == StatusRejected && r.Deploy == nil {
		refused = r.Reason
	}
	const newest = "SELECT x.rowid FROM incoming_requests x WHERE x.trigger_id=?1"
	const order = " ORDER BY x.created DESC,x.rowid DESC LIMIT 1"
	return write(ctx, tx, `DELETE FROM incoming_requests WHERE trigger_id=?1
 AND (`+succeededRun+` OR status='cancelled' OR status='rejected' AND json_extract(CAST(record AS TEXT),'$.deploy') IS NULL AND json_extract(CAST(record AS TEXT),'$.reason')=?2)
 AND rowid NOT IN (COALESCE((`+newest+order+`),0),COALESCE((`+newest+" AND "+succeededRun+order+`),0),COALESCE((`+newest+" AND "+ranRun+order+`),0))`, r.TriggerID, refused)
}

// JobSchedules are the job schedules of a stack, by job.
func (s *triggers) JobSchedules(ctx context.Context, stackID string) ([]Trigger, error) {
	return records[Trigger](ctx, s.db, "SELECT config FROM triggers WHERE json_extract(CAST(config AS TEXT),'$.action')=? AND json_extract(CAST(config AS TEXT),'$.stack_id')=? ORDER BY json_extract(CAST(config AS TEXT),'$.job')", ActionJob, stackID)
}

// LastRan is the newest run of a schedule that ran or was refused, or nil.
func (s *requests) LastRan(ctx context.Context, triggerID string) (*IncomingRequest, error) {
	return firstRecord[IncomingRequest](ctx, s.db, "SELECT record FROM incoming_requests WHERE trigger_id=? AND "+ranRun+newestFirst, triggerID)
}

// RunJobNow queues one run of a job schedule, behind what else is queued. It
// refuses with ErrBusy while a run of the job is queued or running, or anything
// for the stack is unresolved.
func (s *requests) RunJobNow(ctx context.Context, triggerID string) (IncomingRequest, error) {
	var t Trigger
	if e := one(ctx, s.db, "SELECT config FROM triggers WHERE id=?", triggerID).into(jsonColumn{&t}); e != nil {
		return IncomingRequest{}, e
	}
	if t.Action != ActionJob || !t.Enabled {
		return IncomingRequest{}, ErrConflict
	}
	return s.queueNow(ctx, t, ReasonJobRequested, `SELECT COUNT(*) FROM incoming_requests WHERE status IN ('accepted','running','unknown') AND json_extract(CAST(binding AS TEXT),'$.stack_id')=? AND json_extract(CAST(binding AS TEXT),'$.target_id')=? AND (status='unknown' OR trigger_id=?)`, t.ID)
}
