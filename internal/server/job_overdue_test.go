package server

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// A job that missed a time of its schedule is found and alerted of once, until a
// scheduled run of it starts.
func TestAMissedScheduledJobIsAlertedOfOnce(t *testing.T) {
	t.Parallel()
	rig := newJobsRig(t)
	// The stack has a job, which the engine shows and the host lists.
	rig.says(nil, nil)
	rig.has(exited("c1", "0"))
	saved, err := rig.s.webhooks.AlertDestinations(t.Context())
	testutil.OK(t, err)
	_, err = rig.s.webhooks.SaveAlertDestination(t.Context(), webhooks.AlertInput{ID: saved[0].ID, Kinds: []string{"job_failed", "job_overdue"}})
	testutil.OK(t, err)
	stack, err := rig.s.Stacks.Get("blog")
	testutil.OK(t, err)
	// kept is what Brine kept of the schedule, which a restart reads.
	kept := func(missed string) {
		job := map[string]any{"schedule": host.JobSchedule{At: "07:40"}, "zone": "UTC", "since": time.Now()}
		if missed != "" {
			job["missed"], job["missed_why"] = missed, "missed"
		}
		data, err := json.Marshal(map[string]any{string(stack.ID): map[string]any{"born": stack.CreatedAt, "host": "local", "jobs": map[string]any{"migrate": job}}})
		testutil.OK(t, err)
		testutil.OK(t, os.WriteFile(filepath.Join(rig.s.Config.DataDir, scheduleFile), data, 0o600))
		rig.restart()
	}
	const found = "Missed %s 07:40: Job migrate was not started by its schedule. Nothing could start it in time."

	kept("2026-03-10T07:40:00Z")
	rig.expect("missed", 1, fmt.Sprintf(found, "10 Mar"))
	rig.expect("still", 1, fmt.Sprintf(found, "10 Mar"))
	kept("")
	rig.expect("started", 1)
	kept("2026-03-11T07:40:00Z")
	rig.expect("missed again", 2, fmt.Sprintf(found, "11 Mar"))
}

// A save that missed its time is alerted of the same way, apart from a job of
// its name, until the schedule is over it.
func TestAMissedScheduledSaveIsAlertedOfOnce(t *testing.T) {
	t.Parallel()
	rig := newJobsRig(t)
	rig.says(nil, nil)
	rig.has(exited("c1", "0"))
	saved, err := rig.s.webhooks.AlertDestinations(t.Context())
	testutil.OK(t, err)
	_, err = rig.s.webhooks.SaveAlertDestination(t.Context(), webhooks.AlertInput{ID: saved[0].ID, Kinds: []string{"job_failed", "job_overdue"}})
	testutil.OK(t, err)
	stack, err := rig.s.Stacks.Get("blog")
	testutil.OK(t, err)
	kept := func(job, save string) {
		at := func(missed string) map[string]any {
			m := map[string]any{"schedule": host.JobSchedule{At: "07:40"}, "zone": "UTC", "since": time.Now()}
			if missed != "" {
				m["missed"], m["missed_why"] = missed, "missed"
			}
			return m
		}
		data, err := json.Marshal(map[string]any{string(stack.ID): map[string]any{"born": stack.CreatedAt, "host": "local",
			"jobs": map[string]any{"migrate": at(job)}, "saves": map[string]any{"migrate": at(save)}}})
		testutil.OK(t, err)
		testutil.OK(t, os.WriteFile(filepath.Join(rig.s.Config.DataDir, scheduleFile), data, 0o600))
		rig.restart()
	}
	const job = "Missed 10 Mar 07:40: Job migrate was not started by its schedule. Nothing could start it in time."

	kept("", "2026-03-10T07:40:00Z")
	// jobsRig.judged answers what is found of jobs, which a save is none of.
	rig.expect("missed", 1)
	rig.expect("still", 1)
	kept("2026-03-10T07:40:00Z", "2026-03-10T07:40:00Z")
	rig.expect("the job too", 2, job)
	kept("2026-03-10T07:40:00Z", "")
	rig.expect("saved", 2, job)
	kept("2026-03-10T07:40:00Z", "2026-03-11T07:40:00Z")
	rig.expect("missed again", 3, job)
}
