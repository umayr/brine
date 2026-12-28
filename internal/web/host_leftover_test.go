package web

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
)

// The review of a new stack, on this machine or a paired host, names the volumes
// of its name that hold data, and applies only with the confirmation.
func TestReviewAsksBeforeUsingLeftoverVolumes(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"paired", "local"} {
		t.Run(target, func(t *testing.T) {
			r, _ := updateRig(t, target, hosttest.NewImage())
			r.host.Answer = nil // a plan that only creates
			r.host.Volumes = []*agentapi.Volume{{Name: "web_data", Stack: "web"}, {Name: "other_data", Stack: "other"}}
			review := r.post("/web/stacks/local/web/host/plan", url.Values{}).Body.String()
			asks := strings.Contains(review, "data-host-volumes") && strings.Contains(review, "web_data") && strings.Contains(review, `name="take_over"`) &&
				strings.Contains(review, "Use the existing data in these volumes")
			if !asks || strings.Contains(review, "other_data") || strings.Contains(review, "Not deployed by Brine") {
				t.Fatalf("review: %s", review)
			}
			id := requestID(t, review)
			if w := r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}}); r.host.Applies != 0 {
				t.Fatalf("applied without confirmation: %d %s", w.Code, w.Body.String())
			}
			if w := r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}, "take_over": {"on"}}); w.Code != 200 || r.host.Applies != 1 {
				t.Fatalf("apply: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestReviewSaysWhenVolumesAreUnknown(t *testing.T) {
	t.Parallel()
	r, _ := updateRig(t, "paired", hosttest.NewImage())
	r.host.Answer = nil
	r.host.VolumesErr = errors.New("no answer")
	review := r.post("/web/stacks/local/web/host/plan", url.Values{}).Body.String()
	for _, want := range []string{"data-host-volumes-unknown", "could not read which volumes", `name="take_over"`, "Continue although existing data is unknown"} {
		if !strings.Contains(review, want) {
			t.Fatalf("review lacks %q: %s", want, review)
		}
	}
}

// The API's up, its job and its update, and Git auto-deploy, refuse rather than
// use leftover volumes; an update pulls nothing.
func TestAutomatedDeploysRefuseLeftoverVolumes(t *testing.T) {
	t.Parallel()
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) { automatedDeploysRefuse(t, target) })
	}
}

func automatedDeploysRefuse(t *testing.T, target string) {
	r, _ := updateRig(t, target, hosttest.NewImage())
	r.host.Volumes = []*agentapi.Volume{{Name: "web_data", Stack: "web"}}
	r.host.Answer = func(req *agentapi.DeployRequest) []*agentapi.PlannedChange {
		return []*agentapi.PlannedChange{hosttest.PullChange(webImage, "web")}
	}
	ctx := context.Background()
	_, up := r.handler.Deploys.Run(ctx, "web", "api: k", hostdeploy.ActionUp, "", nil)
	_, job := r.handler.Deploys.Job(ctx, "web", "api: k", "migrate", false)
	_, update := r.handler.Deploys.UpdatePull(ctx, "web", "api: k", nil, false, false)
	for _, err := range []error{up, job, update} {
		var takeOver *hostdeploy.TakeOverError
		if !errors.As(err, &takeOver) || strings.Join(takeOver.Volumes, ",") != "web_data" {
			t.Errorf("%v", err)
		}
	}
	if r.host.Applies != 0 || len(r.host.Pulled) != 0 || reviewed(t, r) != 0 {
		t.Fatalf("applies %d, pulls %d, reviews %d", r.host.Applies, len(r.host.Pulled), reviewed(t, r))
	}
}

// Planning a review again without rollback asks about the leftover volumes
// again, and applies only with the confirmation.
func TestReviewWithoutRollbackKeepsTheTakeOverQuestion(t *testing.T) {
	t.Parallel()
	r, _ := updateRig(t, "paired", hosttest.NewImage())
	r.host.Answer = nil // a plan that only creates
	r.host.Volumes = []*agentapi.Volume{{Name: "web_data", Stack: "web"}}
	for _, form := range []url.Values{{}, {"rollback": {"off"}}} {
		review := r.plan(form)
		for _, want := range []string{"data-host-volumes", "web_data", `name="take_over"`} {
			if !strings.Contains(review, want) {
				t.Fatalf("%v lacks %q: %s", form, want, review)
			}
		}
		id := requestID(t, review)
		if w := r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}}); r.host.Applies != 0 {
			t.Fatalf("applied without confirmation: %d %s", w.Code, w.Body.String())
		}
	}
	if r.lastPlanned().GetRollback() {
		t.Fatal("planned with rollback")
	}
}
