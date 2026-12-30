package findings

import (
	"testing"
	"time"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/webhooks"
)

// A failed scheduled save stays until a later run of the schedule succeeds,
// though the schedule may since run a job, whose records are never a newer save.
func TestFailedScheduledSaveAndLaterBackups(t *testing.T) {
	t.Parallel()
	run := func(status webhooks.RequestStatus, outcome webhooks.Outcome, age time.Duration) *webhooks.IncomingRequest {
		return &webhooks.IncomingRequest{Status: status, Outcome: outcome, CreatedAt: now.Add(-age)}
	}
	succeeded := func(age time.Duration) *webhooks.IncomingRequest { return run("completed", "success", age) }
	save := func(by string, outcome hostdeploy.Outcome) Deploy {
		d := deployAt("web", "alpha", hostdeploy.ActionSave, outcome, 2*time.Hour)
		d.Record.Actor = by
		return d
	}
	scheduled := save(deploys.BackupActor, hostdeploy.OutcomeFailed)
	for _, tc := range []struct {
		name          string
		save          Deploy
		stack         string // of the schedule
		read          Read   // Done unless unread is set
		unread        bool
		last, success *webhooks.IncomingRequest
		kept          bool
	}{
		{name: "a later run succeeded", save: scheduled, last: succeeded(time.Hour)},
		{name: "succeeded before a skipped run", save: scheduled, last: run("cancelled", "", time.Minute), success: succeeded(time.Hour)},
		{name: "succeeded before a failed run", save: scheduled, last: run("completed", "failure", time.Minute), success: succeeded(time.Hour)},
		{name: "succeeded before a running run", save: scheduled, last: run("running", "", time.Minute), success: succeeded(time.Hour)},
		{name: "a save by hand", save: save("admin", hostdeploy.OutcomeFailed), last: succeeded(time.Hour), kept: true},
		{name: "an unknown save", save: save(deploys.BackupActor, hostdeploy.OutcomeUnknown), last: succeeded(time.Hour), kept: true},
		{name: "no run", save: scheduled, kept: true},
		{name: "no later success", save: scheduled, last: run("completed", "failure", time.Hour), kept: true},
		{name: "failed after the success", save: scheduled, last: succeeded(3 * time.Hour), kept: true},
		{name: "failed after an earlier success", save: scheduled, last: run("completed", "failure", time.Hour), success: succeeded(3 * time.Hour), kept: true},
		{name: "another stack's success", save: scheduled, stack: "local/shop", last: succeeded(time.Hour), kept: true},
		{name: "runs not read", save: scheduled, unread: true, last: succeeded(time.Hour), kept: true},
		{name: "runs unreadable", save: scheduled, read: Failed, last: succeeded(time.Hour), kept: true},
	} {
		if tc.stack == "" {
			tc.stack = "local/web"
		}
		if !tc.unread && tc.read == Unread {
			tc.read = Done
		}
		b := StackBackup{Stack: tc.stack, Last: tc.last, Success: tc.success, Schedule: webhooks.Trigger{Enabled: true, Job: "backup", MaxAgeHours: 36, CreatedAt: now}}
		got := Judge(Facts{DeploysRead: Done, Deploys: []Deploy{tc.save}, StackBackupsRead: tc.read, StackBackups: []StackBackup{b}}, now)
		kept := false
		for _, f := range got.Findings {
			kept = kept || f.Request != "" && (f.Kind == DeployFailed || f.Kind == DeployUnknown)
		}
		if kept != tc.kept {
			t.Errorf("%s: kept %v, want %v: %+v", tc.name, kept, tc.kept, got.Findings)
		}
	}

	// Data a restore left unknown is not for a backup to settle.
	got := Judge(Facts{DeploysRead: Done, Noted: []Noted{{Stack: "local/web", Host: "h", Noted: hostdeploy.Noted{Host: "h", At: now.Add(-2 * time.Hour), Items: []hostdeploy.Unknown{{Service: "db"}}}}},
		StackBackupsRead: Done, StackBackups: []StackBackup{{Stack: "local/web", Last: succeeded(time.Hour), Schedule: webhooks.Trigger{Enabled: true, MaxAgeHours: 36}}}}, now)
	if len(got.Findings) != 1 || got.Findings[0].Kind != DataUnknown {
		t.Errorf("unknown data: %+v", got.Findings)
	}
}
