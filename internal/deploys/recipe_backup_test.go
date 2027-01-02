package deploys

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/testutil"
)

// A stack can be backed up by what its last deploy has, with a schedule or
// without: the chosen job, else a save. What cannot be read is an error.
func TestRecipeBackup(t *testing.T) {
	t.Parallel()
	image := func(snapshot bool, jobs ...string) *agentapi.PlannedImage {
		out := &agentapi.PlannedImage{Services: []string{"web"}, Jobs: jobs}
		if snapshot {
			out.Snapshots = []string{"web"}
		}
		return out
	}
	garble := func(t *testing.T, r *rig) {
		records, err := filepath.Glob(filepath.Join(r.records, "*", "*.json"))
		testutil.OK(t, err)
		if len(records) == 0 {
			t.Fatal("no record to spoil")
		}
		testutil.OK(t, os.WriteFile(records[0], []byte("{"), 0o600))
	}
	for name, c := range map[string]struct {
		deployed *agentapi.PlannedImage // nil: never deployed
		chosen   string
		then     func(*testing.T, *rig)
		job      string
		any      bool
		err      error
	}{
		"never deployed":                   {chosen: "dump"},
		"neither":                          {deployed: image(false)},
		"unscheduled snapshot":             {deployed: image(true), any: true},
		"unscheduled chosen job":           {deployed: image(false, "dump"), chosen: "dump", job: "dump", any: true},
		"the job before the save":          {deployed: image(true, "dump"), chosen: "dump", job: "dump", any: true},
		"a job nobody chose":               {deployed: image(false, "dump")},
		"the chosen job gone":              {deployed: image(false, "prune"), chosen: "dump"},
		"the chosen job gone, and a save":  {deployed: image(true, "prune"), chosen: "dump", any: true},
		"unreadable records":               {deployed: image(true), then: garble, err: hostdeploy.ErrUnreadable},
		"unreadable records of a job":      {deployed: image(false, "dump"), chosen: "dump", then: garble, err: hostdeploy.ErrUnreadable},
		"the last deploy did not succeed":  {deployed: image(true), then: failDeploy, err: hostdeploy.ErrSaveDeployFailed},
		"and still has the job it may run": {deployed: image(true, "dump"), chosen: "dump", then: failDeploy, job: "dump", any: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			if c.deployed != nil {
				r.host.Images = []*agentapi.PlannedImage{c.deployed}
				r.deploy(t)
			}
			testutil.OK(t, r.stacks.SetBackupJob("web", c.chosen))
			if c.then != nil {
				c.then(t, r)
			}
			job, any, err := r.RecipeBackup(r.stack(t))
			if job != c.job || any != c.any || !errors.Is(err, c.err) {
				t.Fatalf("%q %v %v, want %q %v %v", job, any, err, c.job, c.any, c.err)
			}
		})
	}
}

func failDeploy(t *testing.T, r *rig) {
	t.Helper()
	r.host.Outcome = hostdeploy.OutcomeFailed
	out, err := r.Run(t.Context(), "web", "admin", hostdeploy.ActionUp, "", nil)
	if out.Record == nil || out.Record.Succeeded() {
		t.Fatal("the deploy did not fail", err)
	}
}
