package web

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

// localDir is Brine's own agent and nothing else: no host is paired.
type localDir struct {
	host  *hosttest.DeployHost
	asked []string
	down  bool // the agent cannot be reached
}

func (d *localDir) Client(id string) (agentapi.HostServiceClient, error) {
	d.asked = append(d.asked, id)
	if id != hostdeploy.LocalHost || d.down {
		return nil, hosts.ErrNotConnected
	}
	return d.host, nil
}

// newLocalDeployRig is a Brine whose local stacks deploy through its own agent,
// with hosts not enabled at all.
func newLocalDeployRig(t *testing.T) (*deployRig, *localDir) {
	t.Helper()
	r := newDeployRig(t)
	r.handler.fleet = nil // no paired hosts, as without sign-in
	dir := &localDir{host: r.host}
	r.svc = enableDeploys(t, r.handler, hosttest.Requests(dir, hostdeploy.NewStore(t.TempDir())), true)
	return r, dir
}

// A local stack plans, applies and reads its status through Brine's own agent,
// with the review host stacks use, and nothing asks a paired host.
func TestLocalStackDeploysThroughBrinesOwnAgent(t *testing.T) {
	t.Parallel()
	r, dir := newLocalDeployRig(t)
	w := r.post("/web/stacks/local/web/host/plan", nil)
	review := w.Body.String()
	if w.Code != 200 || !strings.Contains(review, "Apply to synthetic") || strings.Contains(review, "Not deployed by Brine") {
		t.Fatalf("plan: %d %s", w.Code, review)
	}
	id := requestID(t, review)
	w = r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}})
	if w.Code != 200 || w.Header().Get("X-Brine-Host-Apply") != "sent" || r.host.Applies != 1 {
		t.Fatalf("apply: %d %s", w.Code, w.Body.String())
	}
	rec, err := r.svc.Store.Load("web", id)
	if err != nil || rec.Host != hostdeploy.LocalHost {
		t.Fatalf("record: %+v %v", rec, err)
	}
	for _, asked := range dir.asked {
		if asked != hostdeploy.LocalHost {
			t.Fatalf("asked host %q", asked)
		}
	}
	r.host.Answered = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: "succeeded"}}}
	if w = r.do("GET", "/web/stacks/local/web/host/status?request="+id, r.session, nil); w.Code != 200 || !strings.Contains(w.Body.String(), `data-level="done"`) {
		t.Fatalf("status: %d %s", w.Code, w.Body.String())
	}
	if w = r.do("GET", "/web/stacks/local/web/host/history", r.session, nil); w.Code != 200 || !strings.Contains(w.Body.String(), `data-host-record="`+id+`"`) {
		t.Fatalf("history: %d %s", w.Code, w.Body.String())
	}
	// Moving between targets needs paired hosts.
	if w = r.post("/web/stacks/local/web/host", url.Values{"host": {"h1"}}); w.Code != 404 {
		t.Fatalf("set target without hosts: %d", w.Code)
	}
}

// The stack page offers the reviewed actions for a local stack; delete stays on
// the dill program.
func TestLocalStackPageReviewsDeploysAndKeepsTheOtherActions(t *testing.T) {
	t.Parallel()
	r, _ := newLocalDeployRig(t)
	body := r.do("GET", "/stacks/synthetic/web", r.session, nil).Body.String()
	for _, unlisted := range []string{"runAction('start'", "runAction('restart'", "runAction('teardown'"} {
		if strings.Contains(body, unlisted) {
			t.Errorf("page offers %s", unlisted)
		}
	}
	for _, want := range []string{`id="host-plan-button"`, `id="host-start-button"`, `id="host-restart-button"`, `id="host-teardown-button"`, `id="host-stop-button"`, `id="host-down-button"`, `id="stack-delete-button"`, "/static/host-deploy.js", `id="stack-host-history"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %s", want)
		}
	}
	for _, unwanted := range []string{`id="deploy-button"`, "runAction('up'", "runAction('stop'", "runAction('down'"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("page still offers %s", unwanted)
		}
	}
	list := r.do("GET", "/web/stacks", r.session, nil).Body.String()
	if !strings.Contains(list, `id="stack-open-web" href="/stacks/synthetic/web"`) || strings.Contains(list, "data-stack-action") || strings.Contains(list, "runAction(") {
		t.Errorf("stack list: %s", list)
	}
}

// With local deploys off nothing deploys a local stack: Plan and Delete are
// disabled with the reason, no other runner is offered, and the host routes say
// so without reaching any agent.
func TestLocalStackWithoutLocalDeploysCannotDeploy(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	body := r.do("GET", "/stacks/local/web", r.session, nil).Body.String()
	disabled := func(id string) bool {
		i := strings.Index(body, `id="`+id+`"`)
		if i < 0 {
			return false
		}
		tag := body[i : i+strings.Index(body[i:], "</button>")]
		return strings.Contains(tag, `disabled aria-describedby="local-deploys-off-reason"`)
	}
	if strings.Contains(body, `id="deploy-button"`) || !disabled("host-plan-button") || !disabled("stack-delete-button") ||
		!strings.Contains(body, `id="local-deploys-off-reason"`) || !strings.Contains(body, "Brine&#39;s own agent is not running") {
		t.Fatalf("page: %s", body)
	}
	if w := r.post("/web/stacks/local/web/host/plan", nil); !strings.Contains(w.Body.String(), "This stack deploys locally") || len(r.host.PlanReqs) != 0 {
		t.Fatalf("plan: %d %s", w.Code, w.Body.String())
	}
	r.handler.fleet = nil
	r.remake(t)
	if w := r.post("/web/stacks/local/web/host/plan", nil); w.Code != 404 {
		t.Fatalf("plan with hosts and local deploys off: %d", w.Code)
	}
}

// A local stack already on the engine, deployed by the dill program with no
// attempt history, is Brine's own: its first plan through the agent is not a
// take-over, and the automation the API's up and down use runs both without a
// person, as the dill program did.
func TestExistingLocalStackDeploysAndGoesDownWithoutHistory(t *testing.T) {
	t.Parallel()
	r, _ := newLocalDeployRig(t)
	r.host.Verb = "recreate"
	r.host.Existing = []*agentapi.Container{{Stack: "web"}}
	r.host.Answered = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: "succeeded"}}}
	w := r.post("/web/stacks/local/web/host/plan", nil)
	if body := w.Body.String(); strings.Contains(body, `name="take_over"`) || strings.Contains(body, "Not deployed by Brine") {
		t.Fatalf("plan: %s", body)
	}
	for _, action := range []hostdeploy.Action{hostdeploy.ActionUp, hostdeploy.ActionDown} {
		out, err := r.handler.Deploys.Run(context.Background(), "web", "token", action, "", nil)
		if err != nil || out.Record == nil || out.Record.TakeOver || out.Record.NotDeployedByBrine {
			t.Fatalf("%s: %+v %v", action, out.Record, err)
		}
	}
	if r.host.Applies != 2 {
		t.Fatalf("applies: %d", r.host.Applies)
	}
	// The broker and secret labels are still refused on a local stack.
	r.host.Existing = []*agentapi.Container{{Stack: "web", Labels: map[string]string{"dill.broker-handle": "x"}}}
	if _, err := r.handler.Deploys.Run(context.Background(), "web", "token", hostdeploy.ActionUp, "", nil); !errors.Is(err, hostdeploy.ErrTakeOverLabel) {
		t.Fatalf("broker label: %v", err)
	}
}

// The stack's status line names the newer of a failed deploy through Brine's
// own agent and an older one.
func TestLocalStackStatusLineNamesTheNewerFailure(t *testing.T) {
	t.Parallel()
	r, _ := newLocalDeployRig(t)
	// Both are later than the stack was made; earlier ones would be another
	// stack's.
	rec := hosttest.Record(hostdeploy.LocalHost, "up", "failed", "workspace", "", -2*time.Minute, "")
	rec.Stack, rec.StackID = "web", "web"
	testutil.OK(t, r.svc.Store.Save(rec))
	page := r.do("GET", "/stacks/local/web", r.session, nil).Body.String()
	const failed = "<b data-host-outcome>Deploy failed</b>"
	if line := deployLine(t, page); !strings.Contains(line, failed) || !strings.Contains(line, "No reason was given.") || !strings.Contains(line, `data-host-record="`+rec.RequestID) {
		t.Fatalf("the agent's failed deploy has no line: %s", line)
	}
	older := hosttest.Record(hostdeploy.LocalHost, "restart", "failed", "workspace", "", -time.Minute, "")
	older.Stack, older.StackID = "web", "web"
	testutil.OK(t, r.svc.Store.Save(older))
	if page = r.do("GET", "/stacks/local/web", r.session, nil).Body.String(); !strings.Contains(deployLine(t, page), failed) {
		t.Fatal("an older failed request hid the agent's newer failure")
	}
	newer := hosttest.Record(hostdeploy.LocalHost, "restart", "failed", "workspace", "", -3*time.Minute, "")
	newer.Stack, newer.StackID = "web", "web"
	testutil.OK(t, r.svc.Store.Save(newer))
	page = r.do("GET", "/stacks/local/web", r.session, nil).Body.String()
	if line := deployLine(t, page); !strings.Contains(line, "<b data-host-outcome>Restart failed</b>") || strings.Contains(page, failed) {
		t.Fatalf("the newer failed request is not the one line: %s", line)
	}
	// Once something later succeeds, no earlier failure is news any more.
	later := hosttest.Record(hostdeploy.LocalHost, "down", "succeeded", "workspace", "", -4*time.Minute, "")
	later.Stack, later.StackID = "web", "web"
	testutil.OK(t, r.svc.Store.Save(later))
	page = r.do("GET", "/stacks/local/web", r.session, nil).Body.String()
	if strings.Contains(page, "<span>Restart failed</span>") || strings.Contains(page, "<span>Deploy failed</span>") {
		t.Fatalf("a failure from before a success is still in an alert: %s", page)
	}
}

// A stack whose entrypoint is gone from its files is refused before anything
// is uploaded, with the reason, rather than sending an empty project.
func TestPlanWithoutTheEntrypointSendsNothing(t *testing.T) {
	t.Parallel()
	r, _ := newLocalDeployRig(t)
	stack, err := r.store.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	testutil.OK(t, os.Remove(stack.PklPath))
	w := r.post("/web/stacks/local/web/host/plan", nil)
	body := w.Body.String()
	if !strings.Contains(body, "The source cannot be read") || !strings.Contains(body, "its entrypoint "+stack.EffectiveEntrypoint()+" is not among the stack&#39;s files. Nothing was sent.") {
		t.Fatalf("plan: %d %s", w.Code, body)
	}
	if r.host.Uploads != 0 || len(r.host.PlanReqs) != 0 {
		t.Fatalf("uploads %d, plans %d", r.host.Uploads, len(r.host.PlanReqs))
	}
}

// A container's own page has Start off while the container runs, with the
// reason, and each action's state answer carries whether it runs now, so Start
// follows it without a reload.
func TestContainerPageStartIsOffWhileItRuns(t *testing.T) {
	t.Parallel()
	r, _ := newLocalDeployRig(t)
	id := strings.Repeat("d", 64)
	r.local.Add(engine.ContainerInfo{ID: id, Name: "plain", Image: "nginx:1", State: "running", Status: "Up 1 hour"})
	page := r.do("GET", "/containers/"+id, r.session, nil).Body.String()
	at := strings.Index(page, "data-detail-start")
	if at < 0 {
		t.Fatalf("no Start: %s", page)
	}
	button := page[at : at+strings.Index(page[at:], "</button>")]
	if !strings.Contains(button, `aria-disabled="true"`) || !strings.Contains(button, `title="It is already running"`) || !strings.Contains(page, `id="detail-start-why" class="sr-only">It is already running`) {
		t.Fatalf("Start while running: %s", button)
	}
	if !strings.Contains(page, `id="container-run-state" data-state="running"`) {
		t.Fatal("the page does not say the container runs")
	}
	w := r.post("/web/containers/"+id+"/stop?view=state", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `id="container-run-state" data-state="exited"`) || !strings.Contains(w.Body.String(), `hx-swap-oob="outerHTML"`) {
		t.Fatalf("stop: %d %s", w.Code, w.Body.String())
	}
	page = r.do("GET", "/containers/"+id, r.session, nil).Body.String()
	at = strings.Index(page, "data-detail-start")
	if button = page[at : at+strings.Index(page[at:], "</button>")]; strings.Contains(button, "aria-disabled") {
		t.Fatalf("Start while stopped: %s", button)
	}
}

// Deleting a local stack leaves the folder of its bound files and data, and the
// confirmation names it.
func TestLocalStackDeleteNamesTheDataFolderThatStays(t *testing.T) {
	t.Parallel()
	r, _ := newLocalDeployRig(t)
	recipes := testutil.Recipes(t, "")
	r.handler.Recipes = recipes
	r.handler.LocalData = "/srv/brine/local-agent/stacks"
	body := r.do("GET", "/stacks/local/web", r.session, nil).Body.String()
	if !strings.Contains(body, `The folder /srv/brine/local-agent/stacks/web, with its bound files and the data its containers wrote, stays on Brine's own host.`) {
		i := strings.Index(body, "Delete stack")
		t.Fatalf("no mention of the data folder in: %s", body[max(0, i-40):min(len(body), i+500)])
	}
}
