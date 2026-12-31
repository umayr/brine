package main

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// With --synthetic-stack-jobs the Backups tab has a stack without a scheduled
// backup that has several jobs (homepage), one (observability) or none (notes).
// By what the deploy left scheduled, orchard saves its data and no backup job is
// chosen, lantern's job is chosen, quarry's chosen job is gone and meadow's is
// paused.
var stackJobs = map[string][]string{
	"homepage":      {"backup", "migrate"},
	"observability": {"backup"},
	"notes":         nil,
	"orchard":       {"backup"},
	"lantern":       {"backup"},
	"quarry":        {"export"},
	"meadow":        {"backup"},
}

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

// seedStackDeploys records the deploys of the stacks with a schedule. orchard's
// service has a snapshot block.
func seedStackDeploys(dir string) error {
	records := hostdeploy.NewStore(filepath.Join(dir, "host-deploys"))
	sent := time.Now().UTC()
	for i, d := range []struct {
		stack   string
		outcome hostdeploy.Outcome
	}{{"orchard", hostdeploy.OutcomeSucceeded}, {"lantern", hostdeploy.OutcomeSucceeded}, {"quarry", hostdeploy.OutcomeSucceeded}, {"meadow", hostdeploy.OutcomeSucceeded}} {
		image := &agentapi.PlannedImage{Reference: fixtureUpdateImage, Services: []string{"web"}, Jobs: stackJobs[d.stack]}
		if d.stack == "orchard" {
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
