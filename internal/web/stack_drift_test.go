package web

import (
	"context"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// deployedRig is a stack on host h1 that Brine deployed once, successfully.
func deployedRig(t *testing.T) *deployRig {
	t.Helper()
	r := newDeployRig(t)
	testutil.OK(t, r.store.SetHost("web", "h1"))
	id := requestID(t, r.post("/web/stacks/local/web/host/plan", nil).Body.String())
	if w := r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}, "take_over": {"on"}}); w.Code != 200 || r.host.Applies != 1 {
		t.Fatalf("deploy: %d %s", w.Code, w.Body.String())
	}
	r.host.PlanReqs = nil
	return r
}

func (r *deployRig) drift(t *testing.T, query string) string {
	t.Helper()
	w := r.do("GET", "/web/stacks/local/web/drift"+query, r.session, nil)
	if w.Code != 200 {
		t.Fatalf("drift: %d %s", w.Code, w.Body.String())
	}
	return w.Body.String()
}

// The drift line is Dill's plan of the last deploy's files on the host: no
// upload, no apply, the deployed snapshot, and only the changes that say the
// running stack differs.
func TestDriftIsDillsPlanOfTheLastDeploy(t *testing.T) {
	t.Parallel()
	r := deployedRig(t)
	uploads, applies := r.host.Uploads, r.host.Applies
	r.host.Verb = "recreate"
	body := r.drift(t, "")
	if !strings.Contains(body, `data-drift="changed"`) || !strings.Contains(body, "Changed outside Brine") || !strings.Contains(body, "container web-app: recreate") {
		t.Fatalf("changed: %s", body)
	}
	if len(r.host.PlanReqs) != 1 || r.host.Uploads != uploads || r.host.Applies != applies {
		t.Fatalf("plans=%d uploads=%d applies=%d", len(r.host.PlanReqs), r.host.Uploads, r.host.Applies)
	}
	req := r.host.PlanReqs[0].GetRequest()
	if req.GetRecipe().GetSnapshotId() != "snap" || req.GetAction() != agentapi.DeployAction_DEPLOY_ACTION_UP {
		t.Fatalf("planned %v", req)
	}
	if !strings.Contains(body, `data-source="same"`) {
		t.Fatalf("the source did not change: %s", body)
	}

	// A check is reused for a while; Refresh plans again.
	r.drift(t, "")
	if len(r.host.PlanReqs) != 1 {
		t.Fatalf("not reused: %d plans", len(r.host.PlanReqs))
	}
	for _, verb := range []string{"none", "keep", "pull"} {
		r.host.Verb = verb
		if body := r.drift(t, "?fresh=1"); !strings.Contains(body, `data-drift="matches"`) || strings.Contains(body, "ui-alert") {
			t.Errorf("%s: %s", verb, body)
		}
	}
}

// An edit after the deploy is a source change, beside what the host says.
func TestDriftSaysWhenTheSourceChanged(t *testing.T) {
	t.Parallel()
	r := deployedRig(t)
	r.host.Verb = "none"
	testutil.OK(t, r.store.WriteFile("web", "compose.pkl", "amends \"y\"\n"))
	body := r.drift(t, "")
	if !strings.Contains(body, `data-source="changed"`) || !strings.Contains(body, `data-drift="matches"`) {
		t.Fatalf("source: %s", body)
	}
}

// notDeployed is which pages say that the stack's saved source is not deployed.
func (r *deployRig) notDeployed(t *testing.T, stack string) (out string) {
	t.Helper()
	st, err := r.store.Get(store.StackID(stack))
	if err != nil {
		t.Fatal(err)
	}
	r.host.Existing = []*agentapi.Container{{Id: "c1", Name: stack + "-app", Stack: stack, State: "running", Status: "Up 2 hours"}}
	if r.handler.Deploys.Undeployed(st) {
		out = "said"
	}
	for _, at := range []struct{ path, says string }{
		{"/web/dashboard", "not deployed"}, {"/web/stacks", "not deployed"}, {"/stacks/local/" + stack, `id="stack-ahead"`},
	} {
		if got := strings.Contains(r.page(at.path), at.says); got != (out != "") {
			t.Errorf("%s says %q: %v, want %v", at.path, at.says, got, out != "")
		}
	}
	return out
}

// A saved change shows on every page until it is deployed or put back.
func TestASavedChangeIsNotDeployed(t *testing.T) {
	t.Parallel()
	r := deployedRig(t)
	was, err := r.store.ReadFile("web", "compose.pkl")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.notDeployed(t, "web"); got != "" {
		t.Fatal("just deployed:", got)
	}
	for _, step := range []struct{ source, want string }{{was + "// changed\n", "said"}, {was, ""}, {was + "// again\n", "said"}} {
		testutil.OK(t, r.store.WriteFile("web", "compose.pkl", step.source))
		if got := r.notDeployed(t, "web"); got != step.want {
			t.Fatalf("%q: %q, want %q", step.source, got, step.want)
		}
	}

	// An agent's change has its own notice on the stack page, and only that.
	testutil.OK(t, r.store.MarkAgentSource("web", ""))
	if page := r.page("/stacks/local/web"); !strings.Contains(page, `id="stack-agent-source"`) || strings.Contains(page, `id="stack-ahead"`) {
		t.Error("an agent's change shows other than its one notice")
	}

	r.apply(t, r.plan(nil))
	if got := r.notDeployed(t, "web"); got != "" {
		t.Fatal("deployed again:", got)
	}

	// Nor does a change that a plan found to change nothing.
	testutil.OK(t, r.store.WriteFile("web", "compose.pkl", was+"// a word\n"))
	if got := r.notDeployed(t, "web"); got != "said" {
		t.Fatal("before a plan:", got)
	}
	r.host.Verb = "none"
	r.plan(nil)
	if got := r.notDeployed(t, "web"); got != "" {
		t.Fatal("after one that changes nothing:", got)
	}

	// An agent's does until a person applies it, whatever its plan says.
	testutil.OK(t, r.store.WriteFile("web", "compose.pkl", was+"// an agent's word\n"))
	testutil.OK(t, r.store.MarkAgentSource("web", ""))
	r.plan(nil)
	if st, err := r.store.Get("web"); err != nil || !r.handler.Deploys.Undeployed(st) {
		t.Fatal("an agent's change counts as deployed:", err)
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
	if _, err := r.handler.Deploys.AutoDeployGit(context.Background(), "g"); err != nil {
		t.Fatal(err)
	}
	repo, _ := r.store.RepoDir("g")
	pull := func(body, want string) {
		t.Helper()
		push(body)
		if _, err := r.handler.Git.Pull(context.Background(), repo); err != nil {
			t.Fatal(err)
		}
		r.remake(t) // which has not read the source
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
	testutil.OK(t, r.svc.Store.Save(recs[0]))
	if got := r.notDeployed(t, "g"); got != "" {
		t.Error("a record that cannot tell:", got)
	}
}

// A host that cannot be reached, a refusal and a check that fails are
// unknown, never a match; files no longer on the host are not compared.
func TestDriftUnknownSaysWhy(t *testing.T) {
	t.Parallel()
	r := deployedRig(t)
	r.host.Refusal = &agentapi.Refusal{Reason: "secret_file_unavailable"}
	if body := r.drift(t, "?fresh=1"); !strings.Contains(body, `data-drift="unknown"`) || !strings.Contains(body, "ui-alert-unknown") || !strings.Contains(body, "Give each secret a source") {
		t.Errorf("refused: %s", body)
	}
	r.host.Refusal = nil
	r.host.PlanErr = agentapi.NewError(agentapi.ReasonNotFound, "that snapshot does not exist for this stack")
	if body := r.drift(t, "?fresh=1"); !strings.Contains(body, `data-drift="unchecked"`) || !strings.Contains(body, "<dd>No: the last deploy&#39;s files are no longer on the host") {
		t.Errorf("snapshot gone: %s", body)
	}
	r.host.PlanErr = nil
	r.dir.Listed = []hosts.Host{{ID: "h2", Name: "spare", Connected: true}}
	if body := r.drift(t, "?fresh=1"); !strings.Contains(body, `data-drift="unknown"`) || strings.Contains(body, "matches") {
		t.Errorf("unreachable: %s", body)
	}
}

// Nothing deployed is nothing to compare with, and the line stays quiet.
func TestDriftNeedsADeploy(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	testutil.OK(t, r.store.SetHost("web", "h1"))
	body := r.do("GET", "/web/stacks/local/web/drift", r.session, nil).Body.String()
	if !strings.Contains(body, `data-drift=""`) || len(r.host.PlanReqs) != 0 || strings.Contains(body, "ui-alert") || strings.Contains(body, "Compared") {
		t.Fatalf("never deployed: %s", body)
	}
}

// The stack page asks for the line only for the owner's browser session, and
// the route lets nobody else plan on the host.
func TestDriftIsTheOwnersOnly(t *testing.T) {
	t.Parallel()
	r := deployedRig(t)
	page := r.do("GET", "/stacks/local/web", r.session, nil).Body.String()
	if !strings.Contains(page, `id="stack-drift"`) || !strings.Contains(page, `hx-trigger="load, stack-drift"`) || !strings.Contains(page, "/static/stack-drift.js") {
		t.Fatal("the stack page has no drift line")
	}
	if page := r.do("GET", "/stacks/local/web", hostsBearer(), nil).Body.String(); strings.Contains(page, `id="stack-drift"`) {
		t.Error("a token's page has a drift line")
	}
	if w := r.do("GET", "/web/stacks/local/web/drift", nil, nil); w.Code == 200 {
		t.Errorf("anonymous drift: %d", w.Code)
	}
	if len(r.host.PlanReqs) != 0 {
		t.Fatalf("planned %d times", len(r.host.PlanReqs))
	}
}

// A newer deploy whose outcome is unknown leaves nothing settled to compare
// with, so the host is not asked, even though an older deploy succeeded.
func TestDriftNeverRunsAfterAnUnknownOutcome(t *testing.T) {
	t.Parallel()
	r := deployedRig(t)
	r.host.Outcome = "unknown"
	id := requestID(t, r.post("/web/stacks/local/web/host/plan", nil).Body.String())
	if w := r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}}); w.Code != 200 {
		t.Fatalf("deploy: %d %s", w.Code, w.Body.String())
	}
	r.host.PlanReqs = nil
	body := r.drift(t, "?fresh=1")
	if !strings.Contains(body, `data-drift="unchecked"`) || !strings.Contains(body, "<dd>No: the last deploy has no final answer") || len(r.host.PlanReqs) != 0 {
		t.Fatalf("after an unknown outcome: %d plans, %s", len(r.host.PlanReqs), body)
	}
}

// While a deploy runs nothing is compared, and the host is not asked.
func TestDriftWhileADeployRuns(t *testing.T) {
	t.Parallel()
	r := deployedRig(t)
	r.host.Outcome = "running"
	id := requestID(t, r.post("/web/stacks/local/web/host/plan", nil).Body.String())
	r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}})
	r.host.PlanReqs = nil
	body := r.drift(t, "?fresh=1")
	if !strings.Contains(body, `data-drift="unchecked"`) || !strings.Contains(body, "<dd>No: a deploy is running") || len(r.host.PlanReqs) != 0 {
		t.Fatalf("during a deploy: %d plans, %s", len(r.host.PlanReqs), body)
	}
}

// A request sent after a check makes it stale, and a stop through Brine is no
// drift: Dill would start the stack again because Brine stopped it.
func TestDriftAfterABrineStop(t *testing.T) {
	t.Parallel()
	r := deployedRig(t)
	r.host.Verb = "none"
	if body := r.drift(t, ""); !strings.Contains(body, `data-drift="matches"`) {
		t.Fatalf("before: %s", body)
	}
	id := requestID(t, r.post("/web/stacks/local/web/host/plan", url.Values{"action": {"stop"}}).Body.String())
	if w := r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}}); w.Code != 200 {
		t.Fatalf("stop: %d %s", w.Code, w.Body.String())
	}
	r.host.PlanReqs = nil
	r.host.Verb = "start"
	body := r.drift(t, "") // not fresh: the cached match is stale now
	if !strings.Contains(body, `data-drift="unchecked"`) || !strings.Contains(body, "<dd>No: stopped through Brine") || len(r.host.PlanReqs) != 0 {
		t.Fatalf("after a stop: %d plans, %s", len(r.host.PlanReqs), body)
	}
}

// A check whose request was cancelled is not kept: the next view checks again.
// A host that fails or times out is kept as unknown.
func TestDriftCheckCutOffIsNotKept(t *testing.T) {
	t.Parallel()
	r := deployedRig(t)
	r.host.Verb = "none"
	ctx, cancel := context.WithCancel(context.Background())
	r.host.OnPlan = cancel
	r.host.PlanErr = context.Canceled
	req := httptest.NewRequest("GET", r.onHost("/web/stacks/local/web/drift"), nil).WithContext(ctx)
	for k, v := range r.session {
		req.Header.Set(k, v)
	}
	r.router.ServeHTTP(httptest.NewRecorder(), req)
	r.host.OnPlan, r.host.PlanErr = nil, nil
	if body := r.drift(t, ""); !strings.Contains(body, `data-drift="matches"`) || len(r.host.PlanReqs) != 2 {
		t.Fatalf("after a cancelled check, %d plans: %s", len(r.host.PlanReqs), body)
	}

	r.host.PlanErr = context.DeadlineExceeded
	r.drift(t, "?fresh=1")
	plans := len(r.host.PlanReqs)
	r.host.PlanErr = nil
	if body := r.drift(t, ""); !strings.Contains(body, `data-drift="unknown"`) || len(r.host.PlanReqs) != plans {
		t.Fatalf("a failure is kept: %s", body)
	}
}

// What is not compared says why in the same line, and where per-variable
// digests cannot tell whether the stack reads a changed variable, the Variables
// tab keeps the plan.
func TestDriftNotComparedSaysWhyBesideIt(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	vars, err := configvars.New(t.TempDir(), r.store)
	if err != nil {
		t.Fatal(err)
	}
	d := dill.New()
	d.Variables = vars
	r.handler.Agent = hosttest.Local(t, agent.NewLocalAgent(r.local, d), r.handler.Stacks, t.TempDir())
	r.remake(t)
	testutil.OK(t, r.store.SetHost("web", "h1"))
	id := requestID(t, r.post("/web/stacks/synthetic/web/host/plan", nil).Body.String())
	r.post("/web/stacks/synthetic/web/host/apply", url.Values{"request": {id}, "take_over": {"on"}})
	testutil.OK(t, vars.SetContext(context.Background(), "web", "ADDED", "synthetic-value", false, nil))
	body := r.drift(t, "?fresh=1")
	_, ahead, _ := strings.Cut(body, `id="stack-variables-ahead"`)
	if !strings.Contains(body, "<dd>No: variables changed, and the earlier values are not kept") || !strings.Contains(ahead, r.onHost("/web/stacks/synthetic/web/host/plan")) || strings.Contains(body, "synthetic-value") {
		t.Fatalf("after adding a variable: %s", body)
	}
}
