package webhooks

// A scheduled backup job is a daily trigger that runs one job of a stack. It is
// queued, recorded and dispatched like any schedule. It has no credential and
// no end date. (Brine's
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

// MaxAge is how old the last backup may be before it needs attention.
func (t Trigger) MaxAge() time.Duration { return time.Duration(t.MaxAgeHours) * time.Hour }

// backupID names one run; the job reads it as BRINE_BACKUP_ID. It sorts by time
// and is safe in a file name.
func backupID(now time.Time, requestID string) string {
	return now.UTC().Format("20060102T150405Z") + "-" + requestID[max(0, len(requestID)-8):]
}

// BackupTrigger is the backup schedule of a stack, or nil.
func (s *Service) BackupTrigger(ctx context.Context, stackID string) (*Trigger, error) {
	return s.stackTrigger(ctx, stackID, ActionBackup)
}

// stackTrigger is a stack's one trigger of an action, or nil.
func (s *Service) stackTrigger(ctx context.Context, stackID, action string) (*Trigger, error) {
	var config []byte
	var t Trigger
	e := s.db.QueryRowContext(ctx, "SELECT config FROM triggers WHERE json_extract(CAST(config AS TEXT),'$.action')=? AND json_extract(CAST(config AS TEXT),'$.stack_id')=?", action, stackID).Scan(&config)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, nil
	}
	if e != nil || json.Unmarshal(config, &t) != nil {
		return nil, errStorage
	}
	return &t, nil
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
	var config []byte
	var t Trigger
	e := s.db.QueryRowContext(ctx, "SELECT config FROM triggers WHERE id=?", triggerID).Scan(&config)
	if errors.Is(e, sql.ErrNoRows) {
		return none, ErrNotFound
	}
	if e != nil || json.Unmarshal(config, &t) != nil {
		return none, errStorage
	}
	if t.Action != ActionBackup || !t.Enabled {
		return none, ErrConflict
	}
	// A schedule that changes meanwhile cancels this at its claim.
	return s.queueNow(ctx, t, "backup_requested", busyRequests)
}
