package webhooks

// A scheduled backup job is a daily trigger that runs one job of a stack. It is
// queued, recorded and dispatched like any schedule. It has no credential and
// does not expire: a backup that stopped by itself would go unnoticed. (Brine's
// backup of its own state is internal/backup and Service.BackupTo.)

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

const (
	// ActionBackup runs a stack's backup job. It is only ever scheduled, or
	// asked for with BackUpNow.
	ActionBackup = "backup"
	// DefaultBackupMaxAgeHours allows one daily run to be a little late, not
	// to be missed.
	DefaultBackupMaxAgeHours = 36
	maxBackupAgeHours        = 24 * 366
	backupNowPrefix          = "now:"
)

func (t Trigger) expired(now time.Time) bool {
	return t.Action != ActionBackup && !now.Before(t.ExpiresAt)
}

// MaxAge is how old the last backup may be before it needs attention.
func (t Trigger) MaxAge() time.Duration { return time.Duration(t.MaxAgeHours) * time.Hour }

// backupID names one run; the job reads it as BRINE_BACKUP_ID. It sorts by time
// and is safe in a file name.
func backupID(now time.Time, requestID string) string {
	return now.UTC().Format("20060102T150405Z") + "-" + requestID[max(0, len(requestID)-8):]
}

// BackupTrigger is the backup schedule of a stack, or nil.
func (s *Service) BackupTrigger(ctx context.Context, stackID string) (*Trigger, error) {
	all, e := s.Triggers(ctx)
	if e != nil {
		return nil, e
	}
	for i := range all {
		if all[i].Action == ActionBackup && all[i].StackID == stackID {
			return &all[i], nil
		}
	}
	return nil, nil
}

// LastBackup is the newest recorded run of a backup schedule, run or not, or
// nil when none is recorded.
func (s *Service) LastBackup(ctx context.Context, triggerID string) (*IncomingRequest, error) {
	return s.newestRun(ctx, "trigger_id=?", triggerID)
}

// LastBackupSuccess is the newest run that reported success, or nil.
func (s *Service) LastBackupSuccess(ctx context.Context, triggerID string) (*IncomingRequest, error) {
	return s.newestRun(ctx, "trigger_id=? AND "+succeededRun, triggerID)
}

// succeededRun is the SQL test for a request that reported success.
const succeededRun = "status='completed' AND json_extract(CAST(record AS TEXT),'$.outcome')='success'"

func (s *Service) newestRun(ctx context.Context, where, triggerID string) (*IncomingRequest, error) {
	var b []byte
	var r IncomingRequest
	e := s.db.QueryRowContext(ctx, "SELECT record FROM incoming_requests WHERE "+where+" ORDER BY created DESC,rowid DESC LIMIT 1", triggerID).Scan(&b)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, nil
	}
	if e != nil || json.Unmarshal(b, &r) != nil {
		return nil, errStorage
	}
	return &r, nil
}

// BackUpNow queues one run of a backup schedule. It refuses with ErrBusy while
// anything for the stack is queued, running or unresolved; nothing is queued
// for later.
func (s *Service) BackUpNow(ctx context.Context, triggerID string) (IncomingRequest, error) {
	var none IncomingRequest
	if !s.incomingAdmissionAvailable() {
		return none, errStorage
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return none, errStorage
	}
	defer tx.Rollback()
	var config []byte
	var t Trigger
	e = tx.QueryRowContext(ctx, "SELECT config FROM triggers WHERE id=?", triggerID).Scan(&config)
	if errors.Is(e, sql.ErrNoRows) {
		return none, ErrNotFound
	}
	if e != nil || json.Unmarshal(config, &t) != nil {
		return none, errStorage
	}
	if t.Action != ActionBackup || !t.Enabled {
		return none, ErrConflict
	}
	var total, queued, busy int
	if tx.QueryRowContext(ctx, `SELECT COUNT(*),count(CASE WHEN status IN ('accepted','running') THEN 1 END) FROM incoming_requests`).Scan(&total, &queued) != nil {
		return none, errStorage
	}
	if total >= 100000 || queued >= 1000 {
		return none, ErrCapacity
	}
	if tx.QueryRowContext(ctx, busyRequests, t.StackID, t.TargetID).Scan(&busy) != nil {
		return none, errStorage
	}
	if busy > 0 {
		return none, ErrBusy
	}
	now := s.now()
	r := IncomingRequest{ID: newID("req_"), TriggerID: t.ID, Status: "accepted", Reason: "backup_requested", Binding: t, CreatedAt: now, UpdatedAt: now}
	r.IdempotencyKey = backupNowPrefix + r.ID
	r.BackupID = backupID(now, r.ID)
	if _, e = tx.ExecContext(ctx, `INSERT INTO incoming_requests(id,trigger_id,idempotency_key,digest,binding,record,status,created,updated) VALUES(?,?,?,?,?,?,?,?,?)`, r.ID, t.ID, r.IdempotencyKey, requestDigest([]byte(r.IdempotencyKey)), config, marshal(r), r.Status, encodeTime(now), encodeTime(now)); e != nil {
		return none, errStorage
	}
	if tx.Commit() != nil {
		return none, errStorage
	}
	return r, nil
}

// missedBackup records the newest scheduled time that passed with nothing
// recorded, because Brine was not running or not observing then. It is not run.
func missedBackup(ctx context.Context, tx *sql.Tx, t Trigger, now time.Time) error {
	loc, e := t.Schedule.location()
	if e != nil {
		return errStorage
	}
	at, e := time.Parse("15:04", t.Schedule.At)
	if e != nil {
		return errStorage
	}
	local := now.In(loc)
	slot := time.Date(local.Year(), local.Month(), local.Day(), at.Hour(), at.Minute(), 0, 0, loc)
	if !slot.Before(now.Truncate(time.Minute)) {
		slot = time.Date(local.Year(), local.Month(), local.Day()-1, at.Hour(), at.Minute(), 0, 0, loc)
	}
	// A schedule saved since then had no run to miss.
	if !t.UpdatedAt.Before(slot) {
		return nil
	}
	r := IncomingRequest{ID: newID("req_"), TriggerID: t.ID, IdempotencyKey: "daily:" + slot.Format("2006-01-02"), Status: "cancelled", Reason: "schedule_missed", Binding: t, CreatedAt: slot.UTC(), UpdatedAt: now}
	if _, e = tx.ExecContext(ctx, `INSERT INTO incoming_requests(id,trigger_id,idempotency_key,digest,binding,record,status,created,updated) VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(trigger_id,idempotency_key) DO NOTHING`, r.ID, t.ID, r.IdempotencyKey, requestDigest([]byte(r.IdempotencyKey)), marshal(t), marshal(r), r.Status, encodeTime(slot), encodeTime(now)); e != nil {
		return errStorage
	}
	return nil
}
