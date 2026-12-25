package webhooks

import (
	"context"
	"errors"
	"time"
)

// A scheduled backup job is a daily trigger that runs one job of a stack. It is
// queued, recorded and dispatched like any schedule. It has no credential and
// no end date. (Brine's
// backup of its own state is internal/backup and Service.BackupTo.)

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
func (s *triggers) BackupTrigger(ctx context.Context, stackID string) (*Trigger, error) {
	return s.stackTrigger(ctx, stackID, ActionBackup)
}

// stackTrigger is a stack's one trigger of an action, or nil.
func (s *triggers) stackTrigger(ctx context.Context, stackID, action string) (*Trigger, error) {
	return firstRecord[Trigger](ctx, s.db, "SELECT config FROM triggers WHERE json_extract(CAST(config AS TEXT),'$.action')=? AND json_extract(CAST(config AS TEXT),'$.stack_id')=?", action, stackID)
}

// firstRecord is the first record of a query, or nil when there is none.
func firstRecord[T any](ctx context.Context, q querier, query string, args ...any) (*T, error) {
	v := new(T)
	switch e := one(ctx, q, query, args...).into(jsonColumn{v}); {
	case errors.Is(e, ErrNotFound):
		return nil, nil
	case e != nil:
		return nil, e
	}
	return v, nil
}

// succeededRun is the SQL test for a request that reported success, and
// newestFirst their order.
const (
	succeededRun = "status='completed' AND json_extract(CAST(record AS TEXT),'$.outcome')='success'"
	newestFirst  = " ORDER BY created DESC,rowid DESC LIMIT 1"
)

// LastBackup is the newest recorded run of a backup schedule, run or not, or
// nil when none is recorded.
func (s *requests) LastBackup(ctx context.Context, triggerID string) (*IncomingRequest, error) {
	return firstRecord[IncomingRequest](ctx, s.db, "SELECT record FROM incoming_requests WHERE trigger_id=?"+newestFirst, triggerID)
}

// LastBackupSuccess is the newest run that reported success, or nil.
func (s *requests) LastBackupSuccess(ctx context.Context, triggerID string) (*IncomingRequest, error) {
	return firstRecord[IncomingRequest](ctx, s.db, "SELECT record FROM incoming_requests WHERE trigger_id=? AND "+succeededRun+newestFirst, triggerID)
}

// BackUpNow queues one run of a backup schedule. It refuses with ErrBusy while
// anything for the stack is queued, running or unresolved; nothing is queued
// for later.
func (s *requests) BackUpNow(ctx context.Context, triggerID string) (IncomingRequest, error) {
	var t Trigger
	if e := one(ctx, s.db, "SELECT config FROM triggers WHERE id=?", triggerID).into(jsonColumn{&t}); e != nil {
		return IncomingRequest{}, e
	}
	if t.Action != ActionBackup || !t.Enabled {
		return IncomingRequest{}, ErrConflict
	}
	// A schedule that changes meanwhile cancels this at its claim.
	return s.queueNow(ctx, t, "backup_requested", busyRequests)
}
