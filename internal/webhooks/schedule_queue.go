package webhooks

import (
	"context"
	"encoding/json"
	"time"
)

// busyRequests counts what holds a stack on a target.
const busyRequests = `SELECT COUNT(*) FROM incoming_requests WHERE status IN ('accepted','running','unknown','awaiting_review') AND json_extract(CAST(binding AS TEXT),'$.stack_id')=? AND json_extract(CAST(binding AS TEXT),'$.target_id')=?`

// Called once per newly observed UTC minute by the single trigger worker. Do
// not enumerate elapsed minutes. Insert the grant snapshot and local-date key
// atomically; the existing unique constraint fences concurrent observations.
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
		if !t.Enabled || t.expired(now) || !t.UpdatedAt.Before(now.Truncate(time.Minute)) {
			continue
		}
		if t.Action == ActionBackup {
			if e := missedBackup(ctx, tx, t, now); e != nil {
				return e
			}
		}
		date, due, e := t.Schedule.slot(now)
		if e != nil {
			return errStorage
		}
		if !due {
			continue
		}
		var total, queued, busy int
		if tx.QueryRowContext(ctx, `SELECT COUNT(*),count(CASE WHEN status IN ('accepted','running') THEN 1 END) FROM incoming_requests`).Scan(&total, &queued) != nil {
			return errStorage
		}
		if total >= 100000 {
			continue
		}
		if tx.QueryRowContext(ctx, busyRequests, t.StackID, t.TargetID).Scan(&busy) != nil {
			return errStorage
		}
		r := IncomingRequest{ID: newID("req_"), TriggerID: t.ID, IdempotencyKey: "daily:" + date, Status: "accepted", Reason: "schedule_due", Binding: t, CreatedAt: now, UpdatedAt: now}
		if t.Action == ActionBackup {
			r.BackupID = backupID(now, r.ID)
		}
		if queued >= 1000 || busy > 0 {
			r.Status = "cancelled"
			r.Reason = "schedule_busy"
		}
		if _, e = tx.ExecContext(ctx, `INSERT INTO incoming_requests(id,trigger_id,idempotency_key,digest,binding,record,status,created,updated) VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(trigger_id,idempotency_key) DO NOTHING`, r.ID, t.ID, r.IdempotencyKey, requestDigest([]byte(r.IdempotencyKey)), marshal(t), marshal(r), r.Status, encodeTime(now), encodeTime(now)); e != nil {
			return errStorage
		}
	}
	if tx.Commit() != nil {
		return errStorage
	}
	return nil
}

func (s *Service) cancelPendingSchedules(ctx context.Context) error {
	// Running work is reconciled by recoverIncoming; never declare it cancelled.
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return errStorage
	}
	defer tx.Rollback()
	rows, e := tx.QueryContext(ctx, `SELECT record FROM incoming_requests WHERE status='accepted' AND json_type(CAST(binding AS TEXT),'$.schedule')='object'`)
	if e != nil {
		return errStorage
	}
	var pending []IncomingRequest
	for rows.Next() {
		var b []byte
		var r IncomingRequest
		if rows.Scan(&b) != nil || json.Unmarshal(b, &r) != nil {
			rows.Close()
			return errStorage
		}
		pending = append(pending, r)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return errStorage
	}
	for _, r := range pending {
		r.Status = "cancelled"
		r.Reason = "schedule_worker_restarted"
		r.UpdatedAt = s.now()
		if _, e = tx.ExecContext(ctx, `UPDATE incoming_requests SET status=?,record=?,updated=? WHERE id=? AND status='accepted'`, r.Status, marshal(r), encodeTime(r.UpdatedAt), r.ID); e != nil {
			return errStorage
		}
	}
	if tx.Commit() != nil {
		return errStorage
	}
	return nil
}
