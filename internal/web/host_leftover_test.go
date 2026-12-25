package web

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
)

// The review of a new stack, on this machine or a paired host, names the volumes
// of its name that hold data, and applies only with the confirmation.
func TestReviewAsksBeforeUsingLeftoverVolumes(t *testing.T) {
	for _, target := range []string{"paired", "local"} {
		t.Run(target, func(t *testing.T) {
			r, _ := updateRig(t, target, hosttest.NewImage())
			r.host.Answer = nil // a plan that only creates
			r.host.Volumes = []*agentapi.Volume{{Name: "web_data", Stack: "web"}, {Name: "other_data", Stack: "other"}}
			review := r.post("/web/stacks/web/host/plan", url.Values{}).Body.String()
			asks := strings.Contains(review, "data-host-volumes") && strings.Contains(review, "web_data") && strings.Contains(review, `name="take_over"`) &&
				strings.Contains(review, "Use the existing data in these volumes")
			if !asks || strings.Contains(review, "other_data") || strings.Contains(review, "Not deployed by Brine") {
				t.Fatalf("review: %s", review)
			}
			id := requestID(t, review)
			if w := r.post("/web/stacks/web/host/apply", url.Values{"request": {id}}); r.host.Applies != 0 {
				t.Fatalf("applied without confirmation: %d %s", w.Code, w.Body.String())
			}
			if w := r.post("/web/stacks/web/host/apply", url.Values{"request": {id}, "take_over": {"on"}}); w.Code != 200 || r.host.Applies != 1 {
				t.Fatalf("apply: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestReviewSaysWhenVolumesAreUnknown(t *testing.T) {
	r, _ := updateRig(t, "paired", hosttest.NewImage())
	r.host.Answer = nil
	r.host.VolumesErr = errors.New("no answer")
	review := r.post("/web/stacks/web/host/plan", url.Values{}).Body.String()
	for _, want := range []string{"data-host-volumes-unknown", "could not read which volumes", `name="take_over"`, "Continue although existing data is unknown"} {
		if !strings.Contains(review, want) {
			t.Fatalf("review lacks %q: %s", want, review)
		}
	}
}

// The API's up, its job and its update, and Git auto-deploy, refuse rather than
// use leftover volumes; an update pulls nothing.
func TestAutomatedDeploysRefuseLeftoverVolumes(t *testing.T) {
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) { automatedDeploysRefuse(t, target) })
	}
}

func automatedDeploysRefuse(t *testing.T, target string) {
	r, _ := updateRig(t, target, hosttest.NewImage())
	r.host.Actions = []string{"up", "job"}
	r.host.Volumes = []*agentapi.Volume{{Name: "web_data", Stack: "web"}}
	r.host.Answer = func(req *agentapi.DeployRequest) []*agentapi.PlannedChange {
		return []*agentapi.PlannedChange{hosttest.PullChange(webImage, "web")}
	}
	ctx := context.Background()
	_, up := r.handler.deploys.Run(ctx, "web", "api: k", hostdeploy.ActionUp, "", nil)
	_, job := r.handler.deploys.Job(ctx, "web", "api: k", "migrate", false)
	_, update := r.handler.deploys.UpdatePull(ctx, "web", "api: k", nil, false, false)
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

// platformRig is updateRig with a platform set on db.
func platformRig(t *testing.T, target string) *deployRig {
	t.Helper()
	r, _ := updateRig(t, target, hosttest.NewImage())
	setPlatform(r)
	return r
}

// An update that sets a platform pulls while applying, without a login. An
// image that needs one refuses the update before anything is pulled, and no
// review is offered.
func TestUpdateWithPlatformRefusesAnImageThatNeedsALogin(t *testing.T) {
	login := map[string]agentapi.ImageAccess{webImage: agentapi.ImageAccess_IMAGE_ACCESS_LOGIN_REQUIRED}
	const says = "Registry login needed by web, and platform set by db."
	for _, target := range []string{"paired", "local"} {
		t.Run(target, func(t *testing.T) {
			r := platformRig(t, target)
			r.host.Access = login
			for name, body := range map[string]string{
				"button":     r.post("/web/stacks/web/host/plan", url.Values{"action": {"update"}}).Body.String(),
				"with login": r.post("/web/stacks/web/host/update-pull", pullForm("registry.example.com", "u", "p")).Body.String(),
			} {
				if !strings.Contains(body, says) || !strings.Contains(body, "Pull the images on the host first") || strings.Contains(body, "data-host-apply-button") {
					t.Errorf("%s: %s", name, body)
				}
			}
			var refused *deploys.PlatformLoginError
			if _, err := r.handler.deploys.UpdatePull(context.Background(), "web", "api: k", nil, false, false); target == "local" && !errors.As(err, &refused) {
				t.Fatalf("api: %v", err)
			}
			if len(r.host.Pulled) != 0 || reviewed(t, r) != 0 || r.host.Applies != 0 {
				t.Fatalf("pulls %d, reviews %d", len(r.host.Pulled), reviewed(t, r))
			}
		})
	}
}

// Without a login to need, the review is offered as before. A login given for
// an image the engine says nothing clear about is refused with the reason.
func TestUpdateWithPlatformAndNoLoginNeededStillWorks(t *testing.T) {
	for _, target := range []string{"paired", "local"} {
		for name, access := range map[string]agentapi.ImageAccess{"open": agentapi.ImageAccess_IMAGE_ACCESS_OPEN, "unclear": agentapi.ImageAccess_IMAGE_ACCESS_UNSPECIFIED} {
			t.Run(target+"/"+name, func(t *testing.T) {
				r := platformRig(t, target)
				r.host.Access = map[string]agentapi.ImageAccess{webImage: access, dbImage: access}
				body := r.post("/web/stacks/web/host/plan", url.Values{"action": {"update"}}).Body.String()
				if !strings.Contains(body, "data-host-apply-button") || len(r.host.Checked) != 2 || len(r.host.Pulled) != 0 {
					t.Fatalf("checked %v: %s", r.host.Checked, body)
				}
				_, err := r.handler.deploys.PlanUpdate(context.Background(), &deploys.Update{
					In:    hostdeploy.PlanInput{Host: map[string]string{"paired": "h1", "local": hostdeploy.LocalHost}[target]},
					Pulls: hostdeploy.UpdatePulls{Images: []hostdeploy.Pull{{Ref: webImage}}, Platform: []string{"db"}, Users: map[string][]string{webImage: {"web"}}},
				}, credentials(), nil)
				var refused *deploys.PlatformLoginError
				if name == "open" && !errors.Is(err, deploys.ErrRegistryLogin) || name == "unclear" && !errors.As(err, &refused) {
					t.Fatalf("with a login: %v", err)
				}
			})
		}
	}
}

// setPlatform has db set a platform, which the rig's agent cannot pull for.
func setPlatform(r *deployRig) {
	r.host.Images[1].Platform = "linux/arm64"
}

func credentials() []engine.RegistryPullCredentials {
	return []engine.RegistryPullCredentials{{Registry: "registry.example.com", Username: "u", Password: "p"}}
}

// Planning a review again without rollback asks about the leftover volumes
// again, and applies only with the confirmation.
func TestReviewWithoutRollbackKeepsTheTakeOverQuestion(t *testing.T) {
	r, _ := updateRig(t, "paired", hosttest.NewImage())
	r.host.Actions = []string{"up", "recover"}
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
		if w := r.post("/web/stacks/web/host/apply", url.Values{"request": {id}}); r.host.Applies != 0 {
			t.Fatalf("applied without confirmation: %d %s", w.Code, w.Body.String())
		}
	}
	if r.lastPlanned().GetRollback() {
		t.Fatal("planned with rollback")
	}
}

// An update planned again without rollback, after its project came to set a
// platform and need a login, is refused: nothing is pulled, reviewed or applied.
func TestUpdateWithoutRollbackStillRefusesWhatCannotBeApplied(t *testing.T) {
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r, _ := updateRig(t, target, hosttest.NewImage())
			r.host.Actions = []string{"up", "recover"}
			_, review, _ := pullAnswer(r.post("/web/stacks/web/host/update-pull", url.Values{}))
			id := requestID(t, review)
			setPlatform(r)
			r.host.Access = map[string]agentapi.ImageAccess{webImage: agentapi.ImageAccess_IMAGE_ACCESS_LOGIN_REQUIRED}
			pulled := len(r.host.Pulled)
			again := r.plan(url.Values{"action": {"update"}, "rollback": {"off"}, "request": {id}})
			if !strings.Contains(again, "Registry login needed by web") || strings.Contains(again, "data-host-apply-button") || len(r.host.Pulled) != pulled || r.host.Applies != 0 {
				t.Fatalf("%d more pulls: %s", len(r.host.Pulled)-pulled, again)
			}
		})
	}
}
