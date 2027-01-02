package routines

import (
	"testing"

	"github.com/umayr/brine/internal/webhooks"
)

// A routine backs a stack up by itself only with a schedule, and the stack it
// was saved with, not a later one of its name.
func TestBacksUp(t *testing.T) {
	t.Parallel()
	step := func(action, identity, job string) []Step {
		return []Step{{Action: Stop}, {Action: action, On: []Target{{Stack: "web", Identity: identity, Job: job}}}}
	}
	daily := &webhooks.DailySchedule{At: "03:00", Zone: "UTC"}
	for name, c := range map[string]struct {
		routine Routine
		job     string // the stack's backup job
		want    bool
	}{
		"a Back up step":             {Routine{Schedule: daily, Steps: step(Backup, "now", "")}, "", true},
		"a step of the backup job":   {Routine{Schedule: daily, Steps: step(Job, "now", "dump")}, "dump", true},
		"a step of another job":      {Routine{Schedule: daily, Steps: step(Job, "now", "prune")}, "dump", false},
		"a job step, none chosen":    {Routine{Schedule: daily, Steps: step(Job, "now", "dump")}, "", false},
		"another action":             {Routine{Schedule: daily, Steps: step(Restart, "now", "")}, "", false},
		"no schedule":                {Routine{Steps: step(Backup, "now", "")}, "", false},
		"a replaced stack, its name": {Routine{Schedule: daily, Steps: step(Backup, "before", "")}, "", false},
		"another stack":              {Routine{Schedule: daily, Steps: []Step{{Action: Backup, On: []Target{{Stack: "db", Identity: "now"}}}}}, "", false},
	} {
		if got := c.routine.BacksUp("web", "now", c.job); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
