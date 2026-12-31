package findings

import (
	"slices"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// The stack's backup job counts as a backup while it has a schedule that is not
// paused, and not once it is gone or paused.
func TestAChosenBackupJobIsABackup(t *testing.T) {
	t.Parallel()
	facts := Facts{StacksRead: Done, Stacks: []*store.Stack{{ID: "a", Name: "writes", BackupJob: "dump"}}, ContainersRead: Done, StackBackupsRead: Done,
		Containers: []engine.ContainerInfo{{ID: "w", Name: "writes-db", Stack: "writes", State: "running", Status: "Up", WritesStorage: true}}}
	for scheduled, want := range map[bool]bool{true: false, false: true} {
		facts.JobRuns = map[store.StackID]deploys.StackRuns{"a": {Answered: true, Current: true, JobScheduled: scheduled}}
		if got := slices.ContainsFunc(Judge(facts, now).Findings, func(f Finding) bool { return f.Kind == StackNoBackup }); got != want {
			t.Errorf("scheduled %v: No backup %v", scheduled, got)
		}
	}
}

// What the backup schedule of Brine's left failed is over once the stack's
// backup job succeeded after it, and not by any other job.
func TestTheBackupJobMakesUpForAFailedSchedule(t *testing.T) {
	t.Parallel()
	sent := now.Add(-2 * time.Hour)
	runs := func(job string, succeeded time.Time) map[store.StackID]deploys.StackRuns {
		return map[store.StackID]deploys.StackRuns{"web": {Answered: true, Current: true, Jobs: []host.JobStatus{{Name: job, Succeeded: succeeded}}}}
	}
	record := func(action hostdeploy.Action, by string, outcome hostdeploy.Outcome) Deploy {
		d := deployAt("web", "alpha", action, outcome, 2*time.Hour)
		d.Record.Actor = by
		return d
	}
	judged := func(d Deploy, job string, seen map[store.StackID]deploys.StackRuns) []Finding {
		return Judge(Facts{StacksRead: Done, Stacks: []*store.Stack{{ID: "web", Name: "web", BackupJob: job}}, DeploysRead: Done, Deploys: []Deploy{d},
			JobRuns: seen, StackBackupsRead: Done, StackBackups: []StackBackup{{Stack: "local/web", Schedule: webhooks.Trigger{Enabled: true, MaxAgeHours: 36, CreatedAt: now},
				Last: &webhooks.IncomingRequest{Status: "completed", Outcome: "failure", CreatedAt: sent}}}}, now).Findings
	}
	said := func(findings []Finding, kind Kind) bool {
		return slices.ContainsFunc(findings, func(f Finding) bool { return f.Kind == kind })
	}
	save := record(hostdeploy.ActionSave, deploys.BackupActor, hostdeploy.OutcomeFailed)
	for _, c := range []struct {
		name, job    string
		seen         map[store.StackID]deploys.StackRuns
		record, last bool // said still
	}{
		{name: "succeeded since", job: "dump", seen: runs("dump", now.Add(-time.Hour))},
		{name: "succeeded before", job: "dump", seen: runs("dump", now.Add(-3*time.Hour)), record: true, last: true},
		{name: "no choice", seen: runs("dump", now.Add(-time.Hour)), record: true, last: true},
		{name: "another job", job: "dump", seen: runs("prune", now.Add(-time.Hour)), record: true, last: true},
		{name: "runs not read", job: "dump", record: true, last: true},
	} {
		got := judged(save, c.job, c.seen)
		if said(got, DeployFailed) != c.record || said(got, StackBackupFailed) != c.last {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
	for name, d := range map[string]Deploy{
		"by hand": record(hostdeploy.ActionSave, "admin", hostdeploy.OutcomeFailed),
		"unknown": record(hostdeploy.ActionSave, deploys.BackupActor, hostdeploy.OutcomeUnknown),
	} {
		got := judged(d, "dump", runs("dump", now.Add(-time.Hour)))
		if !said(got, DeployFailed) && !said(got, DeployUnknown) {
			t.Errorf("%s is not said: %+v", name, got)
		}
	}
}
