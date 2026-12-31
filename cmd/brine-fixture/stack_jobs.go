package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// With --synthetic-stack-jobs the Backups tab has a stack with several jobs
// (homepage), one (observability), none (notes), and one (ledger) whose backup
// is set up for a job its recipe no longer has. Stacks with a snapshot block
// were deployed with it and have a job (gallery) or none (vault), were never
// deployed (mailbox), or had their last deploy fail (ferry). By what the deploy
// left scheduled, orchard saves its data and no backup job is chosen, lantern's
// job is chosen, quarry's chosen job is gone and meadow's is paused. homepage,
// ledger, gallery and vault have a backup schedule of an earlier release.
var stackJobs = map[string][]string{
	"homepage":      {"backup", "migrate"},
	"observability": {"backup"},
	"notes":         nil,
	"ledger":        {"backup", "export"},
	"gallery":       {"backup"},
	"vault":         nil,
	"mailbox":       nil,
	"ferry":         nil,
	"orchard":       {"backup"},
	"lantern":       {"backup"},
	"quarry":        {"export"},
	"meadow":        {"backup"},
}

// stackSnapshots are those of stackJobs whose service has a snapshot block.
var stackSnapshots = []string{"gallery", "vault", "mailbox", "ferry", "orchard"}

// stackScheduled is what the host lists of the stacks with a schedule.
var stackScheduled = map[string]*agentapi.Jobs{
	"orchard": {Known: true, Items: []*agentapi.JobStatus{scheduledJob("backup", "04:10")},
		Saves: []*agentapi.DeployedSave{{Service: "web", Schedule: &agentapi.JobSchedule{At: "02:00", Zone: "UTC"}}}},
	"lantern": {Known: true, Items: []*agentapi.JobStatus{succeededJob(scheduledJob("backup", "04:10"))}},
	"quarry":  {Known: true, Items: []*agentapi.JobStatus{scheduledJob("export", "05:00")}},
	"meadow":  {Known: true, Items: []*agentapi.JobStatus{scheduledJob("backup", "04:10")}},
}

func scheduledJob(name, at string) *agentapi.JobStatus {
	return &agentapi.JobStatus{Name: name, Manual: true, Schedule: &agentapi.JobSchedule{At: at, Zone: "UTC"}}
}

func succeededJob(job *agentapi.JobStatus) *agentapi.JobStatus {
	job.Succeeded = timestamppb.New(time.Now().Add(-2 * time.Hour))
	return job
}

// seedSchedules reads what was deployed scheduled, chooses the backup jobs and
// pauses meadow's.
func seedSchedules(service *deploys.Service, st *store.FSStore) error {
	ctx := context.Background()
	for name, jobs := range stackScheduled {
		// A resume of what is not paused reads the schedules, and changes nothing.
		if err := service.ResumeJob(ctx, idOf(name), jobs.Items[0].Name); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	for name, job := range map[string]string{"lantern": "backup", "quarry": "dump", "meadow": "backup"} {
		if err := st.SetBackupJob(idOf(name), job); err != nil {
			return err
		}
	}
	return service.PauseJob(ctx, idOf("meadow"), "operator", "backup")
}

// seedStackDeploys records the deploys of the stacks with a snapshot block or a
// scheduled job.
func seedStackDeploys(dir string) error {
	records := hostdeploy.NewStore(filepath.Join(dir, "host-deploys"))
	sent := time.Now().UTC()
	for i, d := range []struct {
		stack   string
		outcome hostdeploy.Outcome
	}{{"gallery", hostdeploy.OutcomeSucceeded}, {"vault", hostdeploy.OutcomeSucceeded}, {"ferry", hostdeploy.OutcomeFailed},
		{"orchard", hostdeploy.OutcomeSucceeded}, {"lantern", hostdeploy.OutcomeSucceeded}, {"quarry", hostdeploy.OutcomeSucceeded}, {"meadow", hostdeploy.OutcomeSucceeded}} {
		image := &agentapi.PlannedImage{Reference: fixtureUpdateImage, Services: []string{"web"}, Jobs: stackJobs[d.stack]}
		if slices.Contains(stackSnapshots, d.stack) {
			image.Snapshots = []string{"web"}
		}
		plan, err := protojson.Marshal(&agentapi.DeployPlan{Images: &agentapi.PlanImages{Items: []*agentapi.PlannedImage{image}}})
		if err != nil {
			return err
		}
		if err := records.Save(&hostdeploy.Record{
			Version: 1, RequestID: fmt.Sprintf("%032x", 0xb0+i), Stack: d.stack, StackID: idOf(d.stack), Host: hostdeploy.LocalHost, Actor: "operator",
			CreatedAt: sent, SentAt: &sent, UpdatedAt: sent, Source: "workspace", Plan: plan, State: hostdeploy.StateRecorded, Outcome: d.outcome,
		}); err != nil {
			return err
		}
	}
	return nil
}

// seedOldBackups saves the backup schedules that an earlier release's tab made:
// of a job, or of the stack's data where job is "".
func seedOldBackups(hooks *webhooks.Service, stacks *store.FSStore) error {
	for name, job := range map[string]string{"homepage": "backup", "ledger": "dump", "gallery": "", "vault": ""} {
		stack, err := stacks.Find("", name)
		if err != nil {
			return err
		}
		if _, _, err = hooks.SaveTrigger(context.Background(), webhooks.Trigger{
			Name: "Backup of " + name, StackID: webhooks.StackID(stack.ID, stack.CreatedAt), TargetID: "fixture-local",
			Action: webhooks.ActionBackup, Enabled: true, Job: job, MaxAgeHours: webhooks.DefaultBackupMaxAgeHours,
			Schedule: &webhooks.DailySchedule{At: "03:00", Zone: "UTC"},
		}); err != nil {
			return err
		}
	}
	return nil
}
