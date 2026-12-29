package main

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// With --synthetic-stack-jobs the Backups tab has a stack with several jobs
// (homepage), one (observability), none (notes), and one (ledger) whose backup
// is set up for a job its recipe no longer has. Stacks with a snapshot block
// were deployed with it and have a job (gallery) or none (vault), were never
// deployed (mailbox), or had their last deploy fail (ferry).
var stackJobs = map[string][]string{
	"homepage":      {"backup", "migrate"},
	"observability": {"backup"},
	"notes":         nil,
	"ledger":        {"backup", "export"},
	"gallery":       {"backup"},
	"vault":         nil,
	"mailbox":       nil,
	"ferry":         nil,
}

// stackSnapshots are those of stackJobs whose service has a snapshot block.
var stackSnapshots = []string{"gallery", "vault", "mailbox", "ferry"}

// seedStackDeploys records the deploys of the stacks with a snapshot block.
func seedStackDeploys(dir string) error {
	plan, err := protojson.Marshal(&agentapi.DeployPlan{Images: &agentapi.PlanImages{Items: []*agentapi.PlannedImage{
		{Reference: fixtureUpdateImage, Services: []string{"web"}, Snapshots: []string{"web"}},
	}}})
	if err != nil {
		return err
	}
	records := hostdeploy.NewStore(filepath.Join(dir, "host-deploys"))
	sent := time.Now().UTC()
	for i, d := range []struct {
		stack   string
		outcome hostdeploy.Outcome
	}{{"gallery", hostdeploy.OutcomeSucceeded}, {"vault", hostdeploy.OutcomeSucceeded}, {"ferry", hostdeploy.OutcomeFailed}} {
		if err := records.Save(&hostdeploy.Record{
			Version: 1, RequestID: fmt.Sprintf("%032x", 0xb0+i), Stack: d.stack, StackID: idOf(d.stack), Host: hostdeploy.LocalHost, Actor: "operator",
			CreatedAt: sent, SentAt: &sent, UpdatedAt: sent, Source: "workspace", Plan: plan, State: hostdeploy.StateRecorded, Outcome: d.outcome,
		}); err != nil {
			return err
		}
	}
	return nil
}

func seedGoneBackup(hooks *webhooks.Service, stacks *store.FSStore) error {
	ledger, err := stacks.Find("", "ledger")
	if err != nil {
		return err
	}
	_, _, err = hooks.SaveTrigger(context.Background(), webhooks.Trigger{
		Name: "Backup of ledger", StackID: webhooks.StackID(ledger.ID, ledger.CreatedAt), TargetID: "fixture-local",
		Action: webhooks.ActionBackup, Enabled: true, Job: "dump", MaxAgeHours: webhooks.DefaultBackupMaxAgeHours,
		Schedule: &webhooks.DailySchedule{At: "03:00", Zone: "UTC"},
	})
	return err
}
