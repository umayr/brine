package web

import (
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hosts"
)

// deployedRig is a stack on host h1 that Brine deployed once, successfully.
func deployedRig(t *testing.T) *deployRig {
	t.Helper()
	r := newDeployRig(t)
	if err := r.store.SetHost("web", "h1"); err != nil {
		t.Fatal(err)
	}
	id := requestID(t, r.post("/web/stacks/web/host/plan", nil).Body.String())
	if w := r.post("/web/stacks/web/host/apply", url.Values{"request": {id}, "take_over": {"on"}}); w.Code != 200 || r.host.applies != 1 {
		t.Fatalf("deploy: %d %s", w.Code, w.Body.String())
	}
	r.host.planReqs = nil
	return r
}

func (r *deployRig) drift(t *testing.T, query string) string {
	t.Helper()
	w := r.do("GET", "/web/stacks/web/drift"+query, r.session, nil)
	if w.Code != 200 {
		t.Fatalf("drift: %d %s", w.Code, w.Body.String())
	}
	return w.Body.String()
}

// The drift line is Dill's plan of the last deploy's files on the host: no
// upload, no apply, the deployed snapshot, and only the changes that say the
// running stack differs.
func TestDriftIsDillsPlanOfTheLastDeploy(t *testing.T) {
	r := deployedRig(t)
	uploads, applies := r.host.uploads, r.host.applies
	r.host.verb = "recreate"
	body := r.drift(t, "")
	if !strings.Contains(body, `data-drift="changed"`) || !strings.Contains(body, "changed outside Brine") || !strings.Contains(body, "container web-app: recreate") {
		t.Fatalf("changed: %s", body)
	}
	if len(r.host.planReqs) != 1 || r.host.uploads != uploads || r.host.applies != applies {
		t.Fatalf("plans=%d uploads=%d applies=%d", len(r.host.planReqs), r.host.uploads, r.host.applies)
	}
	req := r.host.planReqs[0].GetRequest()
	if req.GetRecipe().GetSnapshotId() != "snap" || req.GetAction() != agentapi.DeployAction_DEPLOY_ACTION_UP {
		t.Fatalf("planned %v", req)
	}
	if strings.Contains(body, "source changed") {
		t.Fatalf("the source did not change: %s", body)
	}

	// A check is reused for a while; Check again plans again.
	r.drift(t, "")
	if len(r.host.planReqs) != 1 {
		t.Fatalf("not reused: %d plans", len(r.host.planReqs))
	}
	for _, verb := range []string{"none", "keep", "pull"} {
		r.host.verb = verb
		if body := r.drift(t, "?fresh=1"); !strings.Contains(body, `data-drift="matches"`) || !strings.Contains(body, "matches the last deploy") {
			t.Errorf("%s: %s", verb, body)
		}
	}
}

// An edit after the deploy is a source change, beside what the host says.
func TestDriftSaysWhenTheSourceChanged(t *testing.T) {
	r := deployedRig(t)
	r.host.verb = "none"
	if err := r.store.WriteFile("web", "compose.pkl", "amends \"y\"\n"); err != nil {
		t.Fatal(err)
	}
	body := r.drift(t, "")
	if !strings.Contains(body, "source changed since the last deploy (files)") || !strings.Contains(body, `data-drift="matches"`) {
		t.Fatalf("source: %s", body)
	}
}

// A host that cannot be reached, a refusal and a check that fails are
// unknown, never a match; files no longer on the host are not compared.
func TestDriftUnknownSaysWhy(t *testing.T) {
	r := deployedRig(t)
	r.host.refusal = &agentapi.Refusal{Reason: "secret_file_unavailable"}
	if body := r.drift(t, "?fresh=1"); !strings.Contains(body, `data-drift="unknown"`) || !strings.Contains(body, "drift unknown") || !strings.Contains(body, "Bind each secret") {
		t.Errorf("refused: %s", body)
	}
	r.host.refusal = nil
	r.host.planErr = agentapi.NewError(agentapi.ReasonNotFound, "that snapshot does not exist for this stack")
	if body := r.drift(t, "?fresh=1"); !strings.Contains(body, `data-drift="unchecked"`) || !strings.Contains(body, "no longer on the host") {
		t.Errorf("snapshot gone: %s", body)
	}
	r.host.planErr = nil
	r.dir.listed = []hosts.Host{{ID: "h2", Name: "spare", Connected: true}}
	if body := r.drift(t, "?fresh=1"); !strings.Contains(body, `data-drift="unknown"`) || strings.Contains(body, "matches") {
		t.Errorf("unreachable: %s", body)
	}
}

// Nothing deployed is nothing to compare with, and the line stays quiet.
func TestDriftNeedsADeploy(t *testing.T) {
	r := newDeployRig(t)
	if err := r.store.SetHost("web", "h1"); err != nil {
		t.Fatal(err)
	}
	body := r.do("GET", "/web/stacks/web/drift", r.session, nil).Body.String()
	if !strings.Contains(body, `data-drift=""`) || len(r.host.planReqs) != 0 || strings.Contains(body, "Check again") {
		t.Fatalf("never deployed: %s", body)
	}
}

// The stack page asks for the line only for the owner's browser session, and
// the route lets nobody else plan on the host.
func TestDriftIsTheOwnersOnly(t *testing.T) {
	r := deployedRig(t)
	page := r.do("GET", "/stacks/web", r.session, nil).Body.String()
	if !strings.Contains(page, `id="stack-drift"`) || !strings.Contains(page, `hx-trigger="load, stack-drift"`) || !strings.Contains(page, "/static/stack-drift.js") {
		t.Fatal("the stack page has no drift line")
	}
	if page := r.do("GET", "/stacks/web", hostsBearer(), nil).Body.String(); strings.Contains(page, `id="stack-drift"`) {
		t.Error("a token's page has a drift line")
	}
	if w := r.do("GET", "/web/stacks/web/drift", nil, nil); w.Code == 200 {
		t.Errorf("anonymous drift: %d", w.Code)
	}
	if len(r.host.planReqs) != 0 {
		t.Fatalf("planned %d times", len(r.host.planReqs))
	}
}

// A newer deploy whose outcome is unknown leaves nothing settled to compare
// with, so the host is not asked, even though an older deploy succeeded.
func TestDriftNeverRunsAfterAnUnknownOutcome(t *testing.T) {
	r := deployedRig(t)
	r.host.outcome = "unknown"
	id := requestID(t, r.post("/web/stacks/web/host/plan", nil).Body.String())
	if w := r.post("/web/stacks/web/host/apply", url.Values{"request": {id}}); w.Code != 200 {
		t.Fatalf("deploy: %d %s", w.Code, w.Body.String())
	}
	r.host.planReqs = nil
	body := r.drift(t, "?fresh=1")
	if !strings.Contains(body, `data-drift=""`) || len(r.host.planReqs) != 0 {
		t.Fatalf("after an unknown outcome: %d plans, %s", len(r.host.planReqs), body)
	}
}
