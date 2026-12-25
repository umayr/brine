package web

import (
	"context"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/dill"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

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

// notDeployed is which pages say that the stack's saved source is not deployed.
func (r *deployRig) notDeployed(t *testing.T, stack string) (out string) {
	t.Helper()
	st, err := r.store.Get(stack)
	if err != nil {
		t.Fatal(err)
	}
	r.host.existing = []*agentapi.Container{{Id: "c1", Name: stack + "-app", Stack: stack, State: "running", Status: "Up 2 hours"}}
	if r.handler.undeployed(st) {
		out = "said"
	}
	for _, at := range []struct{ path, says string }{
		{"/web/dashboard", "not deployed"}, {"/web/stacks", "not deployed"}, {"/stacks/" + stack, `id="stack-ahead"`},
	} {
		if got := strings.Contains(r.page(at.path), at.says); got != (out != "") {
			t.Errorf("%s says %q: %v, want %v", at.path, at.says, got, out != "")
		}
	}
	return out
}

// A saved change shows on every page until it is deployed or put back, and the
// lists read the source once per change.
func TestASavedChangeIsNotDeployed(t *testing.T) {
	r := deployedRig(t)
	was, err := r.store.ReadFile("web", "compose.pkl")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.notDeployed(t, "web"); got != "" {
		t.Fatal("just deployed:", got)
	}
	for _, step := range []struct{ source, want string }{{was + "// changed\n", "said"}, {was, ""}, {was + "// again\n", "said"}} {
		if err := r.store.WriteFile("web", "compose.pkl", step.source); err != nil {
			t.Fatal(err)
		}
		if got := r.notDeployed(t, "web"); got != step.want {
			t.Fatalf("%q: %q, want %q", step.source, got, step.want)
		}
	}
	read := r.handler.sources.by["web"].at
	r.page("/stacks")
	if !r.handler.sources.by["web"].at.Equal(read) {
		t.Error("a list read the source again")
	}

	// An agent's change has its own notice on the stack page, and only that.
	if err := r.store.MarkAgentSource("web", ""); err != nil {
		t.Fatal(err)
	}
	if page := r.page("/stacks/web"); !strings.Contains(page, `id="stack-agent-source"`) || strings.Contains(page, `id="stack-ahead"`) {
		t.Error("an agent's change shows other than its one notice")
	}

	r.apply(t, r.plan(nil))
	if got := r.notDeployed(t, "web"); got != "" {
		t.Fatal("deployed again:", got)
	}
}

// Times of a Git checkout are no change, nor is a commit that puts a file back.
// A record from before FilesDigest cannot tell them apart, and says nothing.
func TestAGitChangeIsNotDeployed(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	if err := r.store.Delete("web"); err != nil { // never deployed, which the lists say too
		t.Fatal(err)
	}
	push := gitAutoDeployStack(t, r)
	if _, err := r.handler.deploys.AutoDeployGit(context.Background(), "g"); err != nil {
		t.Fatal(err)
	}
	repo, _ := r.store.RepoDir("g")
	pull := func(body, want string) {
		t.Helper()
		push(body)
		if _, err := r.handler.git.Pull(context.Background(), repo); err != nil {
			t.Fatal(err)
		}
		r.handler.sources.by = nil // as after sourceReread
		if got := r.notDeployed(t, "g"); got != want {
			t.Fatalf("%q: %q, want %q", body, got, want)
		}
	}
	pull("amends \"dill.pkl\"\n// two\n", "said")
	pull("amends \"dill.pkl\"\n", "")
	pull("amends \"dill.pkl\"\n// three\n", "said")
	recs, err := r.svc.Store.List("g")
	if err != nil || len(recs) != 1 {
		t.Fatalf("%d records: %v", len(recs), err)
	}
	recs[0].FilesDigest = ""
	if err := r.svc.Store.Save(recs[0]); err != nil {
		t.Fatal(err)
	}
	if got := r.notDeployed(t, "g"); got != "" {
		t.Error("a record that cannot tell:", got)
	}
}

// A host that cannot be reached, a refusal and a check that fails are
// unknown, never a match; files no longer on the host are not compared.
func TestDriftUnknownSaysWhy(t *testing.T) {
	r := deployedRig(t)
	r.host.refusal = &agentapi.Refusal{Reason: "secret_file_unavailable"}
	if body := r.drift(t, "?fresh=1"); !strings.Contains(body, `data-drift="unknown"`) || !strings.Contains(body, "drift unknown") || !strings.Contains(body, "Give each secret a source") {
		t.Errorf("refused: %s", body)
	}
	r.host.refusal = nil
	r.host.planErr = agentapi.NewError(agentapi.ReasonNotFound, "that snapshot does not exist for this stack")
	if body := r.drift(t, "?fresh=1"); !strings.Contains(body, `data-drift="unchecked"`) || !strings.Contains(body, "not compared · the last deploy&#39;s files are no longer on the host") {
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
	if !strings.Contains(body, `data-drift="unchecked"`) || !strings.Contains(body, "not compared · the last deploy has no final answer") || !strings.Contains(body, "Check again") || len(r.host.planReqs) != 0 {
		t.Fatalf("after an unknown outcome: %d plans, %s", len(r.host.planReqs), body)
	}
}

// While a deploy runs the line stays, says so and keeps Check again, without
// asking the host.
func TestDriftWhileADeployRuns(t *testing.T) {
	r := deployedRig(t)
	r.host.outcome = "running"
	id := requestID(t, r.post("/web/stacks/web/host/plan", nil).Body.String())
	r.post("/web/stacks/web/host/apply", url.Values{"request": {id}})
	r.host.planReqs = nil
	body := r.drift(t, "?fresh=1")
	if !strings.Contains(body, `data-drift="unchecked"`) || !strings.Contains(body, "not compared · a deploy is running") || !strings.Contains(body, "Check again") || len(r.host.planReqs) != 0 {
		t.Fatalf("during a deploy: %d plans, %s", len(r.host.planReqs), body)
	}
}

// A request sent after a check makes it stale, and a stop through Brine is no
// drift: Dill would start the stack again because Brine stopped it.
func TestDriftAfterABrineStop(t *testing.T) {
	r := deployedRig(t)
	r.host.actions = []string{"up", "stop"}
	r.host.verb = "none"
	if body := r.drift(t, ""); !strings.Contains(body, `data-drift="matches"`) {
		t.Fatalf("before: %s", body)
	}
	id := requestID(t, r.post("/web/stacks/web/host/plan", url.Values{"action": {"stop"}}).Body.String())
	if w := r.post("/web/stacks/web/host/apply", url.Values{"request": {id}}); w.Code != 200 {
		t.Fatalf("stop: %d %s", w.Code, w.Body.String())
	}
	r.host.planReqs = nil
	r.host.verb = "start"
	body := r.drift(t, "") // not fresh: the cached match is stale now
	if !strings.Contains(body, `data-drift="unchecked"`) || !strings.Contains(body, "not compared · stopped through Brine") || len(r.host.planReqs) != 0 {
		t.Fatalf("after a stop: %d plans, %s", len(r.host.planReqs), body)
	}
}

// A request that ends while another check of the stack runs gives up rather
// than wait for it.
func TestDriftWaitGivesUpWithTheRequest(t *testing.T) {
	r := deployedRig(t)
	st, err := r.store.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	slot := r.handler.driftCache.slot("web")
	slot.turn <- struct{}{}
	defer func() { <-slot.turn }()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if v := r.handler.drift(ctx, st, "h1", false); !v.Pending || time.Since(start) > 2*time.Second {
		t.Fatalf("waited %v: %+v", time.Since(start), v)
	}
	if len(r.host.planReqs) != 0 {
		t.Fatal("planned while another check ran")
	}
}

// A check whose request was cancelled is not kept: the next view checks again.
// A host that fails or times out is kept as unknown.
func TestDriftCheckCutOffIsNotKept(t *testing.T) {
	r := deployedRig(t)
	r.host.verb = "none"
	ctx, cancel := context.WithCancel(context.Background())
	r.host.onPlan = cancel
	r.host.planErr = context.Canceled
	req := httptest.NewRequest("GET", "/web/stacks/web/drift", nil).WithContext(ctx)
	for k, v := range r.session {
		req.Header.Set(k, v)
	}
	r.router.ServeHTTP(httptest.NewRecorder(), req)
	r.host.onPlan, r.host.planErr = nil, nil
	if body := r.drift(t, ""); !strings.Contains(body, `data-drift="matches"`) || len(r.host.planReqs) != 2 {
		t.Fatalf("after a cancelled check, %d plans: %s", len(r.host.planReqs), body)
	}

	r.host.planErr = context.DeadlineExceeded
	r.drift(t, "?fresh=1")
	plans := len(r.host.planReqs)
	r.host.planErr = nil
	if body := r.drift(t, ""); !strings.Contains(body, `data-drift="unknown"`) || len(r.host.planReqs) != plans {
		t.Fatalf("a failure is kept: %s", body)
	}
}

// "not compared" says why in the same line: a variable added since the deploy
// is enough, whether or not a file reads it.
func TestDriftNotComparedSaysWhyBesideIt(t *testing.T) {
	r := newDeployRig(t)
	vars, err := configvars.New(t.TempDir(), r.store)
	if err != nil {
		t.Fatal(err)
	}
	d := dill.New()
	d.Variables = vars
	r.handler.agent = agent.NewLocalAgent(r.local, d)
	r.remake(t)
	if err := r.store.SetHost("web", "h1"); err != nil {
		t.Fatal(err)
	}
	id := requestID(t, r.post("/web/stacks/web/host/plan", nil).Body.String())
	r.post("/web/stacks/web/host/apply", url.Values{"request": {id}, "take_over": {"on"}})
	if err := vars.SetContext(context.Background(), "web", "ADDED", "synthetic-value", false, nil); err != nil {
		t.Fatal(err)
	}
	body := r.drift(t, "?fresh=1")
	if !strings.Contains(body, "not compared · variables changed, and the earlier values are not kept") || strings.Contains(body, "synthetic-value") {
		t.Fatalf("after adding a variable: %s", body)
	}
}
