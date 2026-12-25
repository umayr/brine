package webhooks

import (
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
