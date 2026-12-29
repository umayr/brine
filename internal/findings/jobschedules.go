package findings

import (
	"strings"

	"github.com/umayr/brine/internal/webhooks"
)

// JobSchedule is a stack's schedule of one job.
type JobSchedule struct {
	// Stack is its "host/name".
	Stack    string
	Schedule webhooks.Trigger
	// Last is the newest run that ran or was refused.
	Last *webhooks.IncomingRequest
	// Moved is set when the stack's target is no longer the schedule's.
	Moved bool
}

// JobResult is a scheduled run of a job in words. Anything but a reported
// success is not one.
func JobResult(r *webhooks.IncomingRequest) (tone, label, why string) {
	switch {
	case r.Status == "accepted":
		return "run", "Queued", ""
	case r.Status == "running":
		return "run", "Running", ""
	case r.Status == "completed" && r.Outcome == "success":
		return "ok", "Succeeded", ""
	case r.Status == "cancelled":
		tone, label = "warn", "Skipped"
	case r.Status == "rejected", r.Status == "completed" && r.Outcome == "failure":
		tone, label = "err", "Failed"
	default:
		tone, label = "unknown", "Unknown"
	}
	return tone, label, JobReason(r)
}

// jobReasons are the reasons that BackupReasons words for a backup.
var jobReasons = map[string]string{
	"backup_source_not_approved": "The stack's files, variables or scheduled jobs are not those last approved and deployed. Deploy the stack.",
	"schedule_missed":            "Brine was not running, or not watching, at the scheduled time.",
	"queued_too_long":            "It could not start in time, so it was not sent.",
}

// JobReason is why of a scheduled run of a job, in words.
func JobReason(r *webhooks.IncomingRequest) string {
	if why, ok := jobReasons[r.Reason]; ok {
		return why
	}
	why := strings.TrimPrefix(BackupReason(r), "Skipped: ")
	return strings.ToUpper(why[:1]) + why[1:]
}

// jobScheduleFindings is a finding for each job schedule whose newest run did
// not succeed where no deploy record says so, or whose stack moved. One that
// stands for a job takes its older records out of latest, so that the job is
// told of once.
func (j *judging) jobScheduleFindings(latest map[string]Deploy) []Finding {
	var out []Finding
	for _, s := range j.JobSchedules {
		t, r := s.Schedule, s.Last
		if !t.Enabled {
			continue
		}
		about := of(s.Stack)
		about.Job = t.Job
		f := Finding{Subject: about, Scheduled: true}
		switch {
		case s.Moved:
			f.Kind, f.Severity, f.Word = ScheduledJobMoved, Warn, "Job schedule is for another target"
			f.Reason, f.Since, f.SinceIs = "The stack's target changed. Save the schedule again.", t.UpdatedAt, since(t.UpdatedAt, Happened)
			out = append(out, f)
			continue
		// A run that was sent has a deploy record, which says how it ended. One
		// from before a move says nothing of the job now.
		case r == nil || r.Deploy != nil || r.Binding.TargetID != t.TargetID:
			continue
		}
		key := s.Stack + "\x00" + t.Job
		// A run by hand since then has a record of its own.
		if d, ok := latest[key]; ok && d.Record.Sent().After(r.CreatedAt) {
			continue
		}
		tone, _, why := JobResult(r)
		switch tone {
		case "err":
			f.Kind, f.Severity, f.Word = ScheduledJobFailed, Err, "Job failed"
		case "unknown":
			f.Kind, f.Severity, f.Word = ScheduledJobUnknown, Unknown, "Job unknown"
			f.Acknowledged = r.Status == webhooks.StatusResolved
		default:
			continue
		}
		f.Reason, f.Since, f.SinceIs = why, r.CreatedAt, since(r.CreatedAt, Happened)
		delete(latest, key)
		j.toldJobs[key] = true
		out = append(out, f)
	}
	return out
}
