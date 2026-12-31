package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

// plan and up say once that dill runs nothing on a schedule, and nothing of it
// for a stack without one.
func TestPlanAndUpNoteSchedules(t *testing.T) {
	const note = "Note: Only Brine runs jobs on a schedule.\n"
	for _, scheduled := range []int{0, 2} {
		cfg := testConfig()
		cfg.Jobs = map[string]*config.Job{}
		for _, name := range []string{"backup", "sweep"} {
			job := &config.Job{Image: "busybox", Command: []string{"true"}, Trigger: "manual"}
			if scheduled > 0 {
				job.Schedule = &config.Schedule{At: "07:40"}
			}
			cfg.Jobs[name] = job
		}
		for _, args := range [][]string{{"plan"}, {"plan", "--format", "json"}, {"up", "--dry-run"}} {
			withTestRuntime(t, newFakeEngine(), cfg, func() {
				out, errs, err := captureCommand(t, "", func() error { return run(args) })
				if err != nil && !errors.Is(err, errPlanHasChanges) {
					t.Fatal(args, err)
				}
				if got, want := strings.Count(errs, note), min(scheduled, 1); got != want || strings.Contains(out, note) {
					t.Errorf("%v with %d schedules: said %d times: %q %q", args, scheduled, got, out, errs)
				}
			})
		}
	}
}

// A stack that saves on a schedule is told of both in one note, in place of
// that of its jobs.
func TestPlanAndUpNoteSaveSchedules(t *testing.T) {
	const note = "Note: Only Brine saves data and runs jobs on a schedule.\n"
	for _, jobs := range []bool{false, true} {
		cfg := testConfig()
		for _, service := range cfg.Services {
			service.Snapshot = &config.Snapshot{Image: "busybox", Save: []string{"true"},
				Keep: config.SnapshotKeep{Count: 1}, Schedule: &config.Schedule{At: "03:00"}}
		}
		if jobs {
			cfg.Jobs = map[string]*config.Job{"sweep": {Image: "busybox", Command: []string{"true"}, Trigger: "manual",
				Schedule: &config.Schedule{At: "07:40"}}}
		}
		for _, args := range [][]string{{"plan"}, {"plan", "--format", "json"}, {"up", "--dry-run"}} {
			withTestRuntime(t, newFakeEngine(), cfg, func() {
				out, errs, err := captureCommand(t, "", func() error { return run(args) })
				if err != nil && !errors.Is(err, errPlanHasChanges) {
					t.Fatal(args, err)
				}
				if strings.Count(errs, note) != 1 || strings.Count(errs, "Only Brine") != 1 || strings.Contains(out, note) {
					t.Errorf("%v with jobs %v: %q %q", args, jobs, out, errs)
				}
			})
		}
	}
}
