package web

import (
	"context"
	"errors"
	"net/url"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

// A trigger's update pulls the images on the stack's host and deploys what
// changed; with nothing newer it sends nothing.
func TestUnattendedUpdatePullsThenApplies(t *testing.T) {
	// deployed is a stack Brine has deployed, which needs no take-over.
	deployed := func(t *testing.T, target string, after *agentapi.PlannedChange) *deployRig {
		r, _ := updateRig(t, target, after)
		r.host.actions = []string{"up", hostdeploy.ActionRecover}
		if _, err := r.handler.AutomateUnattendedDeploy(context.Background(), "web", "admin", nil); err != nil && target == "local" {
			t.Fatal(err)
		}
		if target == "paired" {
			r.post("/web/stacks/web/host/plan", url.Values{"action": {"up"}})
			all, err := r.svc.Store.List("web")
			if err != nil || len(all) != 1 {
				t.Fatalf("review: %v %v", all, err)
			}
			r.post("/web/stacks/web/host/apply", url.Values{"request": {all[0].RequestID}, "take_over": {"on"}})
		}
		r.host.pulled = nil
		r.host.existing = []*agentapi.Container{{Id: "web", Name: "web-web", Stack: "web", State: "running", Status: "Up 1 hour", Labels: map[string]string{"dill.stack": "web", "dill.service": "web"}}}
		return r
	}
	for _, target := range []string{"paired", "local"} {
		t.Run(target, func(t *testing.T) {
			r := deployed(t, target, newImage())
			out, err := r.handler.AutomateUnattendedUpdate(context.Background(), "web", "schedule: nightly", nil)
			if err != nil || !out.Sent || out.Record.ActionName() != hostdeploy.ActionUpdate || len(r.host.pulled) != 2 {
				t.Fatalf("out %+v err %v pulls %d", out.Sent, err, len(r.host.pulled))
			}
		})
		t.Run(target+" nothing newer", func(t *testing.T) {
			r := deployed(t, target, unchanged())
			before := reviewed(t, r)
			out, err := r.handler.AutomateUnattendedUpdate(context.Background(), "web", "schedule: nightly", nil)
			if !errors.Is(err, hostdeploy.ErrNothingToUpdate) || out.Sent || reviewed(t, r) != before {
				t.Fatalf("out %+v err %v", out.Sent, err)
			}
		})
	}
}
