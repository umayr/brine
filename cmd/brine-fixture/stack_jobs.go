package main

import (
	"context"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// With --synthetic-stack-jobs the Backups tab has a stack with several jobs
// (homepage), one (observability), none (notes), and one (ledger) whose backup
// is set up for a job its recipe no longer has.
var stackJobs = map[string][]string{
	"homepage":      {"backup", "migrate"},
	"observability": {"backup"},
	"notes":         nil,
	"ledger":        {"backup", "export"},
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
