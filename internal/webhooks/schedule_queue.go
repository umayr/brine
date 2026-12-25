package webhooks

import (
	"context"
	"database/sql"
	"time"
)

// busyRequests counts what holds a stack on a target.
const busyRequests = `SELECT COUNT(*) FROM incoming_requests WHERE status IN ('accepted','running','unknown') AND json_extract(CAST(binding AS TEXT),'$.stack_id')=? AND json_extract(CAST(binding AS TEXT),'$.target_id')=?`

// unresolvedRequests counts the ones of them whose outcome nobody knows.
const unresolvedRequests = busyRequests + " AND status='unknown'"

// requestsSince counts what a trigger was asked for since a time.
const requestsSince = `SELECT COUNT(*) FROM incoming_requests WHERE trigger_id=? AND created>=?`

// LateLimit is how long after its time a schedule may still be queued, and how
// long any queued request waits for its stack before it is recorded as not run.
const LateLimit = time.Hour

// queueSchedules is called once per newly observed UTC minute by the single
// trigger worker. Each schedule's latest time gets one record: queued, or not
// run and why. It inserts the grant snapshot and local-date key atomically; the
// unique constraint keeps a day from running twice.
func (s *dispatching) queueSchedules(ctx context.Context, now time.Time) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		grants, e := records[Trigger](ctx, tx, `SELECT config FROM triggers WHERE json_type(CAST(config AS TEXT),'$.schedule')='object' ORDER BY id`)
		if e != nil {
			return e
		}
		for _, t := range grants {
			queue := s.queueDaily
			if t.Action == ActionAutoUpdate {
				queue = s.queueUpdate
			}
			if !t.Enabled || t.Expired(now) {
				continue
			}
			if e := queue(ctx, tx, t, now); e != nil {
				return e
			}
		}
		return nil
	})
}

func (s *dispatching) queueDaily(ctx context.Context, tx *sql.Tx, t Trigger, now time.Time) error {
	slot, e := t.Schedule.Latest(now)
	if e != nil {
		return storage(e)
	}
	// A schedule saved since then had no run to miss.
	if !t.UpdatedAt.Before(slot) {
		return nil
	}
	key := "daily:" + slot.Format("2006-01-02")
	if n, e := count(ctx, tx, `SELECT COUNT(*) FROM incoming_requests WHERE trigger_id=? AND idempotency_key=?`, t.ID, key); e != nil || n > 0 {
		return e
	}
	total, queued, e := queueSize(ctx, tx)
	if e != nil || total >= maxRequests {
		return e
	}
	// Work that is queued or running is waited for; an outcome nobody knows is
	// not.
	unresolved, e := count(ctx, tx, unresolvedRequests, t.StackID, t.TargetID)
	if e != nil {
		return e
	}
	r := IncomingRequest{ID: newID("req_"), TriggerID: t.ID, IdempotencyKey: key, Status: "cancelled", Binding: t, CreatedAt: slot.UTC(), UpdatedAt: now}
	switch {
	case now.Sub(slot) > LateLimit:
		r.Reason = "schedule_missed"
	case unresolved > 0:
		r.Reason = "schedule_busy"
	case queued >= maxQueued:
		r.Reason = "schedule_queue_full"
	default:
		r.Status, r.Reason = "accepted", "schedule_due"
		if t.Action == ActionBackup {
			r.BackupID = backupID(now, r.ID)
		}
	}
	if e := saveRequest(ctx, tx, r, ""); e != nil || r.Status == "accepted" {
		return e
	}
	return s.publishSkipped(ctx, tx, r)
}

// maxRequests is the most requests kept, and maxQueued the most that wait or
// run.
const (
	maxRequests = 100000
	maxQueued   = 1000
)

func queueSize(ctx context.Context, tx *sql.Tx) (total, queued int, e error) {
	e = one(ctx, tx, `SELECT COUNT(*),count(CASE WHEN status IN ('accepted','running') THEN 1 END) FROM incoming_requests`).into(&total, &queued)
	return total, queued, e
}

// queueRoom is ErrCapacity when no other request can be queued.
func queueRoom(ctx context.Context, tx *sql.Tx) error {
	total, queued, e := queueSize(ctx, tx)
	if e == nil && (total >= maxRequests || queued >= maxQueued) {
		e = ErrCapacity
	}
	return e
}

// saveRequest is the only writer of a request's status, which is in a column and
// in the record beside it. was is the status that the caller read, "" for a new
// request; a request that has another by now is left alone.
func saveRequest(ctx context.Context, tx *sql.Tx, r IncomingRequest, was string) error {
	if was == "" {
		return write(ctx, tx, `INSERT INTO incoming_requests(id,trigger_id,idempotency_key,digest,binding,record,status,created,updated) VALUES(?,?,?,?,?,?,?,?,?)`, r.ID, r.TriggerID, r.IdempotencyKey, requestDigest([]byte(r.IdempotencyKey)), marshal(r.Binding), marshal(r), r.Status, encodeTime(r.CreatedAt), encodeTime(r.UpdatedAt))
	}
	return write(ctx, tx, "UPDATE incoming_requests SET status=?,record=?,updated=? WHERE id=? AND status=?", r.Status, marshal(r), encodeTime(r.UpdatedAt), r.ID, was)
}

// publishSkipped says that a scheduled time passed without a run.
func (s *requests) publishSkipped(ctx context.Context, tx *sql.Tx, r IncomingRequest) error {
	t := r.Binding
	return s.journal.outbox.publishTx(ctx, tx, Event{ID: r.ID + ":skipped", SchemaVersion: 1, Type: "schedule.skipped", OccurredAt: s.now(), Stack: Resource{ID: t.StackID, Kind: "stack"}, Target: Resource{ID: t.TargetID}, Action: t.Action, Reason: r.Reason}, "")
}
