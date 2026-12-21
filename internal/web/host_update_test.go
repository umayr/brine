package web

import (
	"net/url"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/umayr/brine/internal/agentapi"
)

// Update is offered, reviewed and applied for a paired host's stack and one on
// this machine alike; a pull that fails is shown as failed, not as deployed.
func TestUpdateIsReviewedAndAppliedOnEitherTarget(t *testing.T) {
	for _, target := range []string{"paired", "local"} {
		t.Run(target, func(t *testing.T) {
			var r *deployRig
			if target == "local" {
				r, _ = newLocalDeployRig(t)
			} else {
				r = newDeployRig(t)
				r.store.SetHost("web", "h1")
			}
			// An unchanged container: the review must still be applicable.
			r.host.verb = "none"
			body := r.do("GET", "/stacks/web", r.session, nil).Body.String()
			if b := button(t, body, "host-update-button"); !strings.Contains(b, `"action":"update"`) || !strings.Contains(b, "data-host-plan-button") {
				t.Fatalf("button: %s", b)
			}
			noToken := map[string]string{"Cookie": r.session["Cookie"]}
			if w := r.do("POST", "/web/stacks/web/host/plan", noToken, url.Values{"action": {"update"}}); w.Code != 403 || len(r.host.planReqs) != 0 {
				t.Fatalf("without a CSRF token: %d", w.Code)
			}
			review := r.post("/web/stacks/web/host/plan", url.Values{"action": {"update"}}).Body.String()
			for _, want := range []string{"Review · Update", "data-host-update-note", "may still be recreated", "data-host-apply-button"} {
				if !strings.Contains(review, want) {
					t.Fatalf("review lacks %q: %s", want, review)
				}
			}
			if strings.Contains(review, "Nothing to apply") || strings.Contains(review, "nothing to change") {
				t.Fatalf("review says there is nothing to do: %s", review)
			}
			planned := r.host.planReqs[len(r.host.planReqs)-1].GetRequest()
			if planned.GetAction() != agentapi.DeployAction_DEPLOY_ACTION_UP || planned.GetPull() != agentapi.PullPolicy_PULL_POLICY_ALWAYS {
				t.Fatalf("planned %v", planned)
			}
			r.host.outcome = "failed"
			id := requestID(t, review)
			if w := r.post("/web/stacks/web/host/apply", url.Values{"request": {id}, "take_over": {"on"}}); w.Code != 200 || r.host.applies != 1 {
				t.Fatalf("apply: %d %s", w.Code, w.Body.String())
			}
			if !proto.Equal(r.host.applied.GetRequest(), planned) || r.host.applied.GetDigest() != "d" {
				t.Fatalf("applied %v", r.host.applied)
			}
			history := r.do("GET", "/web/stacks/web/host/history", r.session, nil).Body.String()
			if !strings.Contains(history, "Update") || !strings.Contains(history, "Failed") || strings.Contains(history, "Succeeded") {
				t.Fatalf("history: %s", history)
			}
		})
	}
}
