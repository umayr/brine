package deploys

import (
	"context"
	"errors"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
)

// A trigger's update pulls the images on the stack's host and deploys what
// changed; with nothing newer it sends nothing.
func TestUnattendedUpdatePullsThenApplies(t *testing.T) {
	t.Parallel()
	deployed := func(t *testing.T, target string, after *agentapi.PlannedChange) *rig {
		r := newRig(t)
		r.host.RunsTwoImages(after)
		if target == "paired" {
			r.pair(t)
		}
		r.deploy(t)
		r.host.Existing = []*agentapi.Container{{Id: "web", Name: "web-web", Stack: "web", State: "running", Status: "Up 1 hour", Labels: map[string]string{"dill.stack": "web", "dill.service": "web"}}}
		return r
	}
	for _, target := range []string{"paired", "local"} {
		t.Run(target, func(t *testing.T) {
			r := deployed(t, target, hosttest.NewImage())
			out, err := r.UnattendedUpdate(context.Background(), "web", "schedule: nightly", nil)
			if err != nil || !out.Sent || out.Record.ActionName() != hostdeploy.ActionUpdate || len(r.host.Pulled) != 2 {
				t.Fatalf("out %+v err %v pulls %d", out.Sent, err, len(r.host.Pulled))
			}
		})
		t.Run(target+" nothing newer", func(t *testing.T) {
			r := deployed(t, target, hosttest.Unchanged())
			// A job that changed is no newer image, and has no schedule deploy.
			r.host.PlanJobs = []*agentapi.PlannedJob{{Job: "hello", Change: "added"}}
			before := r.saved(t)
			out, err := r.UnattendedUpdate(context.Background(), "web", "schedule: nightly", nil)
			if !errors.Is(err, hostdeploy.ErrNothingToUpdate) || out.Sent || r.saved(t) != before {
				t.Fatalf("out %+v err %v", out.Sent, err)
			}
		})
	}
}
