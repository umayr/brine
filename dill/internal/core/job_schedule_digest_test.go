package core_test

import (
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// A schedule is no part of what a job is.
func TestAScheduleChangesNoRevisionOrDownHookDigest(t *testing.T) {
	every := config.GracePeriod(3600)
	schedules := []*config.Schedule{nil, {At: "07:40"}, {Every: &every, Zone: "Europe/Berlin"}}
	var revision, digest string
	var labels map[string]string
	for i, schedule := range schedules {
		cfg := storageConfig()
		// Only a manual job can have one.
		cfg.Jobs["migrate"].Trigger, cfg.Jobs["migrate"].Schedule = "manual", schedule
		again, spec := jobRevision(t, cfg)
		hooked := digestFixture()
		hooked.Jobs["migrate"].Schedule = schedule
		sum, err := config.DownHookDigest(hooked, "web")
		if err != nil || sum == "" {
			t.Fatal(sum, err)
		}
		if hooked.Jobs["migrate"].Schedule != schedule {
			t.Fatal("the recipe was changed")
		}
		if i == 0 {
			revision, digest, labels = again, sum, spec.Labels
			continue
		}
		if again != revision {
			t.Fatal("the revision follows the schedule")
		}
		for label, value := range labels {
			if spec.Labels[label] != value && label != orchestrator.JobStartedLabel {
				t.Fatal("a label follows the schedule: ", label)
			}
		}
		if sum != digest {
			t.Fatal("the down-hook digest follows the schedule")
		}
	}
}
