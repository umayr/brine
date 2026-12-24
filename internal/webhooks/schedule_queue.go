package webhooks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// busyRequests counts what holds a stack on a target.
const busyRequests = `SELECT COUNT(*) FROM incoming_requests WHERE status IN ('accepted','running','unknown') AND json_extract(CAST(binding AS TEXT),'$.stack_id')=? AND json_extract(CAST(binding AS TEXT),'$.target_id')=?`

// LateLimit is how long after its time a schedule may still be queued, and how
// long any queued request waits for its stack before it is recorded as not run.
const LateLimit = time.Hour

// Called once per newly observed UTC minute by the single trigger worker. Each
// schedule's latest time gets one record: queued, or not run and why. Insert the
// grant snapshot and local-date key atomically; the unique constraint keeps a
// day from running twice.
func (s *Service) queueSchedules(ctx context.Context, now time.Time) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return errStorage
	}
	defer tx.Rollback()
	rows, e := tx.QueryContext(ctx, `SELECT config FROM triggers WHERE json_type(CAST(config AS TEXT),'$.schedule')='object' ORDER BY id LIMIT 100`)
	if e != nil {
		return errStorage
	}
	var grants []Trigger
	for rows.Next() {
		var b []byte
		var t Trigger
		if rows.Scan(&b) != nil || json.Unmarshal(b, &t) != nil || t.Schedule == nil {
			rows.Close()
			return errStorage
		}
		grants = append(grants, t)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return errStorage
	}
	for _, t := range grants {
		if !t.Enabled || t.Expired(now) {
			continue
		}
		if t.Action == ActionAutoUpdate {
			if e := s.queueUpdate(ctx, tx, t, now); e != nil {
				return e
			}
			continue
		}
		slot, skipped, e := t.Schedule.Latest(now)
		if e != nil {
			return errStorage
		}
		// A schedule saved since then had no run to miss.
		if !t.UpdatedAt.Before(slot) {
			continue
		}
		key := "daily:" + slot.Format("2006-01-02")
		var total, queued, recorded, unresolved int
		if tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM incoming_requests WHERE trigger_id=? AND idempotency_key=?`, t.ID, key).Scan(&recorded) != nil {
			return errStorage
		}
		if recorded != 0 {
			continue
		}
		if tx.QueryRowContext(ctx, `SELECT COUNT(*),count(CASE WHEN status IN ('accepted','running') THEN 1 END) FROM incoming_requests`).Scan(&total, &queued) != nil {
			return errStorage
		}
		if total >= 100000 {
			continue
		}
		// Work that is queued or running is waited for; an outcome nobody knows
		// is not.
		if tx.QueryRowContext(ctx, busyRequests+" AND status='unknown'", t.StackID, t.TargetID).Scan(&unresolved) != nil {
			return errStorage
		}
		r := IncomingRequest{ID: newID("req_"), TriggerID: t.ID, IdempotencyKey: key, Status: "cancelled", Binding: t, CreatedAt: slot.UTC(), UpdatedAt: now}
		switch {
		case skipped:
			r.Reason = "schedule_clock_skipped"
		case now.Sub(slot) > LateLimit:
			r.Reason = "schedule_missed"
		case unresolved > 0:
			r.Reason = "schedule_busy"
		case queued >= 1000:
			r.Reason = "schedule_queue_full"
		default:
			r.Status, r.Reason = "accepted", "schedule_due"
			if t.Action == ActionBackup {
				r.BackupID = backupID(now, r.ID)
			}
		}
		if e = insertRequest(ctx, tx, r); e != nil {
			return e
		}
		if r.Status == "cancelled" {
			if e = s.publishSkipped(ctx, tx, r, t); e != nil {
				return e
			}
		}
	}
	if tx.Commit() != nil {
		return errStorage
	}
	return nil
}

func insertRequest(ctx context.Context, tx *sql.Tx, r IncomingRequest) error {
	if _, e := tx.ExecContext(ctx, `INSERT INTO incoming_requests(id,trigger_id,idempotency_key,digest,binding,record,status,created,updated) VALUES(?,?,?,?,?,?,?,?,?)`, r.ID, r.TriggerID, r.IdempotencyKey, requestDigest([]byte(r.IdempotencyKey)), marshal(r.Binding), marshal(r), r.Status, encodeTime(r.CreatedAt), encodeTime(r.UpdatedAt)); e != nil {
		return errStorage
	}
	return nil
}

// publishSkipped says that a scheduled time passed without a run. A full
// outbox does not stop the schedules.
func (s *Service) publishSkipped(ctx context.Context, tx *sql.Tx, r IncomingRequest, t Trigger) error {
	e := s.publishTx(ctx, tx, Event{ID: r.ID + ":skipped", SchemaVersion: 1, Type: "schedule.skipped", OccurredAt: s.now(), Stack: Resource{ID: t.StackID, Kind: "stack"}, Target: Resource{ID: t.TargetID}, Action: t.Action, Reason: r.Reason}, "")
	if errors.Is(e, ErrCapacity) {
		return nil
	}
	return e
}
