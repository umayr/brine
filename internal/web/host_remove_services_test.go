package web

import (
	"errors"
	"net/url"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

// A review names what left the recipe and removes it only when asked, which no
// automatic deploy can.
func TestReviewRemovesGoneServicesOnlyWhenAsked(t *testing.T) {
	for _, target := range []string{"local", "paired"} {
		t.Run(target, func(t *testing.T) {
			r := rollbackRig(t, target)
			r.host.answer = func(req *agentapi.DeployRequest) []*agentapi.PlannedChange {
				old := &agentapi.PlannedChange{Verb: "keep", Services: []string{"postgres"},
					Detail:   "the recipe no longer has service db; it is still running; it shares web_data with postgres",
					Resource: &agentapi.DeployResource{Kind: "container", Name: "web_db", Service: "db"}}
				if req.GetPrune() {
					old = &agentapi.PlannedChange{Verb: "remove", Resource: old.Resource}
				}
				return []*agentapi.PlannedChange{old}
			}
			plain := r.plan(url.Values{"action": {"up"}})
			hasAll(t, "review", plain, "data-host-gone", "db shares data with postgres", "Also remove db", `data-prune="on"`,
				"Kept: the recipe no longer has service db; it is still running")
			hasNone(t, "review", plain, " checked aria-describedby=\"host-gone", "turns rollback off")
			if r.lastPlanned().GetPrune() {
				t.Fatal("removing was on by default")
			}
			chosen := r.plan(url.Values{"action": {"up"}, "prune": {"on"}, "rollback": {"on"}})
			hasAll(t, "review", chosen, "this deploy removes the container", "turns rollback off", `data-prune="off" checked`)
			hasNone(t, "review", chosen, "data-host-rollback>")
			if got := r.lastPlanned(); !got.GetPrune() || got.GetRollback() {
				t.Fatalf("planned %v", got)
			}
			if w := r.post("/web/stacks/web/host/apply", url.Values{"request": {requestID(t, chosen)}, "take_over": {"on"}}); w.Code != 200 || !r.host.applied.GetRequest().GetPrune() {
				t.Fatalf("apply: %d %s", w.Code, w.Body.String())
			}
			plans := len(r.host.planReqs)
			_, err := r.svc.Automate(t.Context(), hostdeploy.PlanInput{Stack: "web", Host: "h1", DeployOptions: hostdeploy.DeployOptions{RemoveServices: true}}, nil)
			if !errors.Is(err, hostdeploy.ErrRemoveServicesRequest) || len(r.host.planReqs) != plans {
				t.Fatalf("automate: %v", err)
			}
		})
	}
}
