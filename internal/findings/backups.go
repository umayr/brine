package findings

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/webhooks"
)

// StackBackup is a stack's backup schedule and its newest recorded run.
type StackBackup struct {
	// Stack is its "host/name".
	Stack    string
	Schedule webhooks.Trigger
	Last     *webhooks.IncomingRequest
	// Success is the newest run that succeeded, read only when the last one did
	// not.
	Success *webhooks.IncomingRequest
	// Moved is set when the stack's target is no longer the schedule's.
	Moved bool
	// JobSucceeded is when the stack's backup job last did, or zero. Judge fills
	// it from the job's runs.
	JobSucceeded time.Time
}

// BackupResult is a run in words. Anything but a reported success is
// not one.
func BackupResult(r *webhooks.IncomingRequest) (tone, label, why string) {
	switch {
	case r.Status == "accepted":
		return "run", "Queued", ""
	case r.Status == "running":
		return "run", "Running", ""
	case r.Status == webhooks.StatusWaiting:
		return "run", "Waiting", webhooks.WaitWords(r.Job) + "."
	case r.Status == "completed" && r.Outcome == "success":
		tone, label = "ok", "Succeeded"
		if r.Binding.SavesData() {
			label = "Saved"
		}
	case NotRunning(r):
		tone, label = "warn", "Skipped"
	case r.Status == "completed" && r.Outcome == "failure":
		tone, label = "err", "Failed"
	case r.Status == "rejected":
		tone, label = "err", "Did not run"
	case r.Status == "cancelled":
		tone, label = "warn", "Skipped"
	default:
		tone, label = "unknown", "Unknown"
	}
	return tone, label, BackupReason(r)
}

// BackupReasons say why a scheduled run did not happen or did not succeed, by
// its code.
var BackupReasons = map[string]string{
	"schedule_busy":              "An earlier request for this stack has no confirmed outcome.",
	"schedule_missed":            "Brine was not running, or not watching, within an hour of the scheduled time.",
	"queued_too_long":            "It could not start within an hour, so it was not sent.",
	"schedule_queue_full":        "Too many requests were queued.",
	"trigger_changed":            "The schedule changed before it ran.",
	"trigger_revoked":            "The schedule changed before it ran.",
	"trigger_target_changed":     "The stack's target changed. Save the schedule again.",
	"admission_denied":           "The stack or its target did not admit it. Check that the stack can run a job, then save the schedule again.",
	"host_unavailable":           "The host was not connected.",
	"host_busy":                  "The host was busy with other uploads.",
	"host_not_deployable":        "The host does not take deploys. Check its access on the Hosts page.",
	"engine_mismatch":            "The stack file is for another engine than the host's.",
	"engine_changed":             "The host's engine changed since the stack was deployed.",
	"source_unavailable":         "The stack's files could not be read.",
	"project_does_not_evaluate":  "The stack file does not evaluate.",
	"variables_unavailable":      "The stack's variables could not be read.",
	"secrets_unavailable":        "A secret of the stack could not be provided.",
	"registry_logins_unreadable": "The saved registry logins could not be read.",
	"backup_source_not_approved": "Skipped: the stack's files or variables are not those last approved and deployed.",
	// Only a save of the stack's data has these.
	"never_deployed":                 "Deploy the stack first.",
	"last_deploy_unsuccessful":       "Deploy the stack again: the last deploy did not succeed.",
	"recovered_since_deploy":         "Deploy the stack again: it was recovered since the last deploy.",
	"deployed_files_gone":            "Deploy the stack again: the host no longer has its files.",
	"variables_changed_since_deploy": "Deploy the stack: its variables changed.",
	"secrets_changed_since_deploy":   "Deploy the stack: its secrets changed.",
	"no_snapshot_block":              "Add a snapshot block to a service and deploy the stack.",
	"nothing_running":                "Start the stack: no service to save is running.",
	"agent_source_not_planned":       "Skipped: an agent wrote the stack's source, and nobody has applied a plan of it yet. Press Plan on the stack's page.",
	"source_restored":                "Skipped: an earlier version of the stack's files was restored, and nobody has applied a plan of it yet. Press Plan on the stack's page.",
	"repository_moved":               "Skipped: the stack's repository has another address, branch or folder, and nobody has applied a plan of the stack since. Press Plan on the stack's page.",
	"agent_source_unknown":           "Skipped: whether an agent wrote the stack's source could not be read.",
	"deploy_state_unreadable":        "What was last deployed could not be read.",
	"not_deployed_by_brine":          "The stack was not deployed by Brine. Deploy it from its page first.",
	"broker_stack":                   "The stack's containers carry Dill's secret broker or secret-enabled labels.",
	"review_replaced":                "A newer request on this stack took its place.",
	"plan_refused":                   "Dill refused the plan. Run the job from the stack's page to see why.",
	"deploy_refused":                 "It was refused before anything was sent. Run the job from the stack's page to see why.",
	"operation_journal_capacity":     "The operation journal is full.",
	"stack_busy":                     "The stack was busy.",
	"unresolved_request":             "An earlier request on this stack has no confirmed outcome. Inspect it in History.",
	"job_retry_required":             "The job's last attempt has no known exit. Check what it changed, then press Run now on the Jobs tab, which leads to the retry.",
	"unknown_job":                    "The stack has no job of this name.",
	"take_over_needs_review":         "The stack was not deployed by Brine. Deploy it from its page first.",
	"execution_failed":               "The job failed. See History.",
	"execution_unconfirmed":          "No final answer was received. It is not sent again.",
	"restart_requires_inspection":    "Brine restarted while it ran. It is not sent again.",
	"operator_inspected":             "Marked as inspected. The outcome stays unknown.",
}

// NotRunning is a save that was skipped since none of its services ran.
func NotRunning(r *webhooks.IncomingRequest) bool {
	return r.Status == "rejected" && r.Reason == webhooks.ReasonNothingRunning
}

// saveReasons are the reasons of a save of the stack's data that BackupReasons
// words for a job, or not at all.
var saveReasons = map[string]string{
	"admission_denied":           "The stack or its target did not admit it. Save the schedule again.",
	"backup_source_not_approved": "Deploy the stack with a second person's approval.",
	"check_failed":               "A check failed on the host. See History.",
	"deploy_refused":             "It was refused before anything was sent. Deploy the stack again.",
	"engine_changed":             "The host's engine changed. Deploy the stack again.",
	"execution_failed":           "Saving failed. See History.",
	"plan_refused":               "Dill refused it. Deploy the stack again.",
	"target_declined":            "The host refused it before changing anything. See History.",
}

// BackupReason is why of a run, in words.
func BackupReason(r *webhooks.IncomingRequest) string {
	if why, ok := saveReasons[r.Reason]; ok && r.Binding.SavesData() {
		return why
	}
	if why, ok := BackupReasons[r.Reason]; ok {
		return why
	}
	if r.Reason == "" {
		return "No reason was recorded."
	}
	return "Reason: " + r.Reason + "."
}

// StackBackupFinding is why a stack's backup needs a person, or ok false.
func StackBackupFinding(b StackBackup, now time.Time) (Finding, bool) {
	t, last := b.Schedule, b.Last
	about := of(b.Stack)
	about.Job = t.Job
	found := func(kind Kind, sev Severity, word, why string, at time.Time) (Finding, bool) {
		return Finding{Kind: kind, Severity: sev, Word: word, Reason: why, Subject: about, Since: at, SinceIs: since(at, Happened)}, true
	}
	// ran is a finding of the last run, and of no other.
	ran := func(kind Kind, sev Severity, word, why string) (Finding, bool) {
		f, ok := found(kind, sev, word, why, last.CreatedAt)
		f.Occurrence = once(last.ID)
		return f, ok
	}
	switch {
	case b.Moved:
		return found(StackBackupMoved, Warn, "Backup schedule is for another target", "The stack's target changed. Save the schedule again.", t.UpdatedAt)
	case !t.Enabled:
		return found(StackBackupOff, Warn, "Backup schedule is off", "No backup runs until the schedule is saved again.", t.UpdatedAt)
	}
	overdue := func(last time.Time) (Finding, bool) {
		return found(StackBackupOverdue, Warn, "Backup overdue", "The last backup is older than the limit of "+strconv.Itoa(t.MaxAgeHours)+" hours.", last)
	}
	if last != nil && (NotRunning(last) || last.Status == webhooks.StatusWaiting) {
		// It was skipped since nothing ran, or waits for a job, which is no
		// concern of its own: only the age of the last backup is.
		since := t.CreatedAt
		if b.Success != nil {
			since = b.Success.CreatedAt
		}
		switch {
		case now.Sub(since) <= t.MaxAge():
			return Finding{}, false
		case b.Success == nil:
			return found(StackBackupMissing, Warn, "No backup recorded", "Nothing was saved within the limit of "+strconv.Itoa(t.MaxAgeHours)+" hours.", since)
		}
		return overdue(since)
	}
	if last == nil {
		if now.Sub(t.CreatedAt) <= t.MaxAge() {
			return Finding{}, false
		}
		return found(StackBackupMissing, Warn, "No backup recorded", "Nothing has run within the limit of "+strconv.Itoa(t.MaxAgeHours)+" hours.", t.CreatedAt)
	}
	tone, label, detail := BackupResult(last)
	switch tone {
	case "err":
		// The stack's backup job has made up for it since.
		if b.JobSucceeded.After(last.CreatedAt) {
			return Finding{}, false
		}
		return ran(StackBackupFailed, Err, "Backup "+strings.ToLower(label), detail)
	case "warn":
		return ran(StackBackupSkipped, Warn, "Backup skipped", detail)
	case "unknown":
		return ran(StackBackupUnknown, Unknown, "Backup outcome unknown", detail)
	case "ok":
		if now.Sub(last.CreatedAt) > t.MaxAge() {
			return overdue(last.CreatedAt)
		}
	}
	return Finding{}, false
}

// stackBackupFindings is a finding for each scheduled backup job whose last run
// did not succeed, is unknown, or is too old.
func (j *judging) stackBackupFindings() []Finding {
	var out []Finding
	if j.StackBackupsRead == Failed {
		out = append(out, Finding{Kind: StackBackupsUnavailable, Severity: Unknown, Word: "Unavailable",
			Reason:  "Backup schedules and their runs could not be read, so none can be assumed fine.",
			Subject: Subject{Name: "Stack backups"}, Since: j.now, SinceIs: Judged})
	}
	for _, b := range j.StackBackups {
		if f, ok := StackBackupFinding(b, j.now); ok {
			out = append(out, f)
		}
	}
	return out
}

// noBackupFindings is a finding for each stack whose containers can write to
// storage that outlives them, and that has no backup schedule of Brine's and, as
// last deployed, no schedule of a save or of its backup job that is not paused.
// One that has a backup schedule, on or off, has that schedule's own findings.
// Where the stacks, the schedules or a stack's containers were not read, none is
// made, and NotJudged says so.
func (j *judging) noBackupFindings() []Finding {
	if j.StacksRead != Done || j.StackBackupsRead != Done {
		return nil
	}
	scheduled := map[string]bool{}
	for _, b := range j.StackBackups {
		scheduled[b.Stack] = true
	}
	var out []Finding
	for _, s := range j.Stacks {
		at := j.at(s.Host, s.Name)
		if runs := j.JobRuns[s.ID]; scheduled[at] || runs.SavesScheduled || runs.JobScheduled {
			continue
		}
		writes := func(c engine.ContainerInfo) bool { return c.Stack == s.Name && c.WritesStorage && !engine.SetAside(c) }
		if slices.ContainsFunc(j.containersRead(s.Host), writes) {
			out = append(out, Finding{Kind: StackNoBackup, Severity: Warn, Word: "No backup",
				Reason: "It writes to storage and has no backup.", Subject: of(at)})
		}
	}
	return out
}

// containersRead are the containers of a stack's host, or none where they were
// not read now.
func (j *judging) containersRead(host string) []engine.ContainerInfo {
	if host == "" || host == hostdeploy.LocalHost {
		if j.ContainersRead != Done {
			return nil
		}
		return j.Containers
	}
	for _, h := range j.Hosts {
		if read := j.HostContainers[h.ID]; h.ID == host && usable(h) && read.State == fleet.Known && read.Why == "" {
			return read.Containers
		}
	}
	return nil
}

// backupFindings reports a scheduled run that failed and has not been followed
// by a success, a schedule whose newest success is older than twice its
// interval, and an unreadable history. Manual-only installs are never
// "overdue".
func (j *judging) backupFindings() []Finding {
	if j.BackupsRead == Failed {
		return []Finding{{Kind: BackupHistoryUnavailable, Severity: Unknown, Word: "Unavailable",
			Reason:  "Recorded backups could not be read, so none can be assumed fine.",
			Subject: Subject{Name: "Backup history"}, Since: j.now, SinceIs: Judged}}
	}
	var out []Finding
	var newestSched, newestOK *backup.Record
	for i := range j.Backups {
		rec := &j.Backups[i]
		if rec.Trigger == "schedule" && (newestSched == nil || rec.At.After(newestSched.At)) {
			newestSched = rec
		}
		if rec.Result == backup.Succeeded && (newestOK == nil || rec.At.After(newestOK.At)) {
			newestOK = rec
		}
	}
	// Alert while the newest scheduled run failed and no success (of any
	// trigger) is newer than it. A later manual failure does not clear it.
	if newestSched != nil && newestSched.Result != backup.Succeeded && (newestOK == nil || !newestOK.At.After(newestSched.At)) {
		reason := newestSched.Reason
		if reason == "" {
			reason = "No reason was recorded."
		}
		out = append(out, Finding{Kind: BackupFailed, Severity: Err, Word: "Backup failed", Reason: reason,
			Subject: Subject{Name: "Scheduled backup"}, Since: newestSched.At, SinceIs: since(newestSched.At, Happened),
			Occurrence: once(newestSched.At.UTC().Format(time.RFC3339Nano))})
	}
	if j.BackupInterval > 0 && newestOK != nil && j.now.Sub(newestOK.At) > 2*j.BackupInterval {
		out = append(out, Finding{Kind: BackupOverdue, Severity: Warn, Word: "Backup overdue",
			Reason:  "The newest successful snapshot is older than twice the schedule interval.",
			Subject: Subject{Name: "Backups"}, Every: j.BackupInterval, Since: newestOK.At, SinceIs: since(newestOK.At, LastSuccess)})
	}
	return out
}

// triggerFindings is a finding for each incoming trigger past its end date, and
// for webhook workers whose storage fails.
func (j *judging) triggerFindings() []Finding {
	var out []Finding
	add := func(kind Kind, sev Severity, name, word, why string) {
		out = append(out, Finding{Kind: kind, Severity: sev, Word: word, Reason: why, Subject: Subject{Name: name}, Since: j.now, SinceIs: Judged})
	}
	if j.Automation.Incoming == "failing" {
		add(TriggerStorageFailing, Err, "Schedules and triggers", "Storage error", "Brine cannot save or read their records. It keeps trying; check disk space on Brine's machine.")
	}
	if j.Automation.Delivery == "failing" {
		add(DeliveryStorageFailing, Warn, "Webhook delivery", "Storage error", "Brine cannot save or read its records. It keeps trying; check disk space on Brine's machine.")
	}
	if j.TriggersRead == Failed {
		add(TriggersUnavailable, Unknown, "Incoming triggers", "Unavailable", "Triggers could not be read, so none can be assumed to run.")
		return out
	}
	for _, t := range j.Triggers {
		if t.Expired(j.now) {
			out = append(out, Finding{Kind: TriggerExpired, Severity: Warn, Word: "Trigger expired", Reason: "It starts nothing until its end date is changed or removed.",
				Subject: Subject{Name: t.Name}, Since: t.ExpiresAt, SinceIs: since(t.ExpiresAt, Ended), Occurrence: once(t.ID)})
		}
	}
	return out
}
