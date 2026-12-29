package webhooks

import (
	"time"
)

// A scheduled backup is a daily or weekly trigger that saves the data of a
// stack's services, or runs one job of the stack. It is queued, recorded and
// dispatched like any schedule. It has no credential and no end date. (Brine's
// backup of its own state is internal/backup and Service.BackupTo.)

const (
	// ActionBackup backs a stack up. It is only ever scheduled, or asked for
	// with BackUpNow.
	ActionBackup = "backup"
	// DefaultBackupMaxAgeHours allows one daily run to be a little late, not
	// to be missed.
	DefaultBackupMaxAgeHours = 36
	// WeeklyBackupMaxAgeHours is as lenient with a weekly run.
	WeeklyBackupMaxAgeHours = 7*24 + 12
	maxBackupAgeHours       = 24 * 366
	backupNowPrefix         = "now:"
)

// SavesData reports a backup of the stack's own data: one that names no job.
func (t Trigger) SavesData() bool { return t.Action == ActionBackup && t.Job == "" }

// defaultMaxAge is the limit of a backup that was saved without one.
func (t Trigger) defaultMaxAge() int {
	if t.Schedule != nil {
		return BackupMaxAgeFor(t.Schedule.Day)
	}
	return DefaultBackupMaxAgeHours
}

// BackupMaxAgeFor is that limit for a schedule of this weekday, "" for daily.
func BackupMaxAgeFor(day string) int {
	if day != "" {
		return WeeklyBackupMaxAgeHours
	}
	return DefaultBackupMaxAgeHours
}

// MaxAge is how old the last backup may be before it needs attention.
func (t Trigger) MaxAge() time.Duration { return time.Duration(t.MaxAgeHours) * time.Hour }

// backupID names one run; the job reads it as BRINE_BACKUP_ID. It sorts by time
// and is safe in a file name.
func backupID(now time.Time, requestID string) string {
	return now.UTC().Format("20060102T150405Z") + "-" + requestID[max(0, len(requestID)-8):]
}
