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
)

// The stack's backup job counts as a backup while it has a schedule that is not
// paused, and not once it is gone or paused.
func TestAChosenBackupJobIsABackup(t *testing.T) {
	t.Parallel()
	facts := Facts{StacksRead: Done, Stacks: []*store.Stack{{ID: "a", Name: "writes", BackupJob: "dump"}}, ContainersRead: Done, DeploysRead: Done,
		Containers: []engine.ContainerInfo{{ID: "w", Name: "writes-db", Stack: "writes", State: "running", Status: "Up", WritesStorage: true}}}
	for scheduled, want := range map[bool]bool{true: false, false: true} {
		facts.JobRuns = map[store.StackID]deploys.StackRuns{"a": {Answered: true, Current: true, JobScheduled: scheduled}}
		if got := slices.ContainsFunc(Judge(facts, now).Findings, func(f Finding) bool { return f.Kind == StackNoBackup }); got != want {
			t.Errorf("scheduled %v: No backup %v", scheduled, got)
		}
	}
}

// A save that a run's backup left failed is over once the stack's backup job
// succeeded after it, and not by any other job.
func TestTheBackupJobMakesUpForAFailedSave(t *testing.T) {
	t.Parallel()
	runs := func(job string, succeeded time.Time) map[store.StackID]deploys.StackRuns {
		return map[store.StackID]deploys.StackRuns{"web": {Answered: true, Current: true, Jobs: []host.JobStatus{{Name: job, Succeeded: succeeded}}}}
	}
	record := func(action hostdeploy.Action, by string, outcome hostdeploy.Outcome) Deploy {
		d := deployAt("web", "alpha", action, outcome, 2*time.Hour)
		d.Record.Actor = by
		return d
	}
	said := func(d Deploy, job string, seen map[store.StackID]deploys.StackRuns) bool {
		found := Judge(Facts{StacksRead: Done, Stacks: []*store.Stack{{ID: "web", Name: "web", BackupJob: job}}, DeploysRead: Done, Deploys: []Deploy{d}, JobRuns: seen}, now).Findings
		return slices.ContainsFunc(found, func(f Finding) bool { return f.Kind == DeployFailed || f.Kind == DeployUnknown })
	}
	save := record(hostdeploy.ActionSave, deploys.BackupActor, hostdeploy.OutcomeFailed)
	for _, c := range []struct {
		name, job string
		seen      map[store.StackID]deploys.StackRuns
		said      bool
	}{
		{name: "succeeded since", job: "dump", seen: runs("dump", now.Add(-time.Hour))},
		{name: "succeeded before", job: "dump", seen: runs("dump", now.Add(-3*time.Hour)), said: true},
		{name: "no choice", seen: runs("dump", now.Add(-time.Hour)), said: true},
		{name: "another job", job: "dump", seen: runs("prune", now.Add(-time.Hour)), said: true},
		{name: "runs not read", job: "dump", said: true},
	} {
		if said(save, c.job, c.seen) != c.said {
			t.Errorf("%s: said %v", c.name, !c.said)
		}
	}
	for name, d := range map[string]Deploy{
		"by hand": record(hostdeploy.ActionSave, "admin", hostdeploy.OutcomeFailed),
		"unknown": record(hostdeploy.ActionSave, deploys.BackupActor, hostdeploy.OutcomeUnknown),
	} {
		if !said(d, "dump", runs("dump", now.Add(-time.Hour))) {
			t.Errorf("%s is not said", name)
		}
	}
}
