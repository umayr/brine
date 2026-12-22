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
	"github.com/umayr/brine/internal/secretbroker"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
)

// localDir is Brine's own agent and nothing else: no host is paired.
type localDir struct {
	host  *deployHost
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
// localService is the deploy service of a Brine whose process quarantine has
// no record, as on most machines; production wires the real check.
func localService(dir hostdeploy.Directory, st *hostdeploy.Store, secrets *secretfiles.Manager) *hostdeploy.Service {
	svc := hostdeploy.New(dir, st, secrets)
	svc.Quarantine = func(string) error { return nil }
	return svc
}

func newLocalDeployRig(t *testing.T) (*deployRig, *localDir) {
	t.Helper()
	r := newDeployRig(t)
	r.handler.hosts = nil // no paired hosts: --agents-enabled is off
	dir := &localDir{host: r.host}
	r.svc = localService(dir, hostdeploy.NewStore(t.TempDir()), nil)
	r.handler.EnableHostDeploys(r.svc)
	r.handler.EnableLocalDeploys()
	return r, dir
}

// A local stack plans, applies and reads its status through Brine's own agent,
// with the review host stacks use, and nothing asks a paired host.
func TestLocalStackDeploysThroughBrinesOwnAgent(t *testing.T) {
	r, dir := newLocalDeployRig(t)
	w := r.post("/web/stacks/web/host/plan", nil)
	review := w.Body.String()
	if w.Code != 200 || !strings.Contains(review, "Apply to this machine") || strings.Contains(review, "Not deployed by Brine") {
		t.Fatalf("plan: %d %s", w.Code, review)
	}
	id := requestID(t, review)
	w = r.post("/web/stacks/web/host/apply", url.Values{"request": {id}})
	if w.Code != 200 || w.Header().Get("X-Brine-Host-Apply") != "sent" || r.host.applies != 1 {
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
	r.host.status = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: "succeeded"}}}
	if w = r.do("GET", "/web/stacks/web/host/status?request="+id, r.session, nil); w.Code != 200 || !strings.Contains(w.Body.String(), "Succeeded") {
		t.Fatalf("status: %d %s", w.Code, w.Body.String())
	}
	if w = r.do("GET", "/web/stacks/web/host/history", r.session, nil); w.Code != 200 || !strings.Contains(w.Body.String(), "Requests to this machine") {
		t.Fatalf("history: %d %s", w.Code, w.Body.String())
	}
	// Moving between targets needs paired hosts.
	if w = r.post("/web/stacks/web/host", url.Values{"host": {"h1"}}); w.Code != 404 {
		t.Fatalf("set target without hosts: %d", w.Code)
	}
}

// The stack page offers the reviewed Plan, Stop and Down for a local stack, and
// only what the agent lists beyond them; delete stays on the dill program.
func TestLocalStackPageReviewsDeploysAndKeepsTheOtherActions(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	r.host.actions = []string{"up", "stop", "down"}
	body := r.do("GET", "/stacks/web", r.session, nil).Body.String()
	for _, unlisted := range []string{"runAction('start'", "runAction('restart'", "runAction('teardown'", `id="host-start-button"`, `id="host-restart-button"`, `id="host-teardown-button"`} {
		if strings.Contains(body, unlisted) {
			t.Errorf("page offers %s although the agent does not list it", unlisted)
		}
	}
	for _, want := range []string{`id="host-plan-button"`, `id="host-stop-button"`, `id="host-down-button"`, `id="stack-delete-button"`, "Deploys through Brine's own agent", "/static/host-deploy.js", `id="stack-host-history"`} {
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
	if !strings.Contains(list, "Deploys through Brine's own agent") || strings.Contains(list, `data-stack-action="deploy"`) {
		t.Errorf("stack list: %s", list)
	}
}

// With local deploys off nothing deploys a local stack: Plan and Delete are
// disabled with the reason, no other runner is offered, and the host routes say
// so without reaching any agent.
func TestLocalStackWithoutLocalDeploysCannotDeploy(t *testing.T) {
	r := newDeployRig(t)
	body := r.do("GET", "/stacks/web", r.session, nil).Body.String()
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
	if w := r.post("/web/stacks/web/host/plan", nil); !strings.Contains(w.Body.String(), "This stack deploys locally") || len(r.host.planReqs) != 0 {
		t.Fatalf("plan: %d %s", w.Code, w.Body.String())
	}
	r.handler.hosts = nil
	if w := r.post("/web/stacks/web/host/plan", nil); w.Code != 404 {
		t.Fatalf("plan with hosts and local deploys off: %d", w.Code)
	}
}

// A local stack already on the engine, deployed by the dill program with no
// attempt history, is Brine's own: its first plan through the agent is not a
// take-over, and the automation the API's up and down use runs both without a
// person, as the dill program did.
func TestExistingLocalStackDeploysAndGoesDownWithoutHistory(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	r.host.verb = "recreate"
	r.host.actions = []string{"up", "stop", "down"}
	r.host.existing = []*agentapi.Container{{Stack: "web"}}
	r.host.status = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: "succeeded"}}}
	w := r.post("/web/stacks/web/host/plan", nil)
	if body := w.Body.String(); strings.Contains(body, `name="take_over"`) || strings.Contains(body, "Not deployed by Brine") {
		t.Fatalf("plan: %s", body)
	}
	for _, action := range []string{hostdeploy.ActionUp, hostdeploy.ActionDown} {
		out, err := r.handler.AutomateHostDeploy(context.Background(), "web", "token", action, "", true, nil)
		if err != nil || out.Record == nil || out.Record.TakeOver || out.Record.NotDeployedByBrine {
			t.Fatalf("%s: %+v %v", action, out.Record, err)
		}
	}
	if r.host.applies != 2 {
		t.Fatalf("applies: %d", r.host.applies)
	}
	// The broker and secret labels are still refused on a local stack.
	r.host.existing = []*agentapi.Container{{Stack: "web", Labels: map[string]string{"dill.broker-handle": "x"}}}
	if _, err := r.handler.AutomateHostDeploy(context.Background(), "web", "token", hostdeploy.ActionUp, "", true, nil); !errors.Is(err, hostdeploy.ErrTakeOverLabel) {
		t.Fatalf("broker label: %v", err)
	}
}

// A local stack the retired broker still protects keeps its reason: the agent's
// Plan, Stop and Down are disabled with it, as Deploy is on the dill program.
func TestBrokerProtectedLocalStackRefusesTheAgentsActions(t *testing.T) {
	rig := newMigrationRig(t, true, secretbroker.ProviderVault)
	host := &deployHost{actions: []string{"up", "stop", "down"}}
	rig.h.EnableHostDeploys(localService(&localDir{host: host}, hostdeploy.NewStore(t.TempDir()), nil))
	rig.h.EnableLocalDeploys()
	body := rig.do("GET", "/stacks/demo", nil, true).Body.String()
	for _, id := range []string{"host-plan-button", "host-stop-button", "host-down-button"} {
		i := strings.Index(body, `id="`+id+`"`)
		if i < 0 {
			t.Fatalf("%s missing", id)
		}
		tag := body[i : i+strings.Index(body[i:], ">")]
		if !strings.Contains(tag, `disabled aria-describedby="deploy-disabled-reason"`) {
			t.Errorf("%s not disabled with the reason: %s", id, tag)
		}
	}
	if !strings.Contains(body, "Plan, Start, Stop, Restart, Down, Teardown and Delete are unavailable: Migrate off the retired secret broker first") || !strings.Contains(body, "Deploys through Brine's own agent") {
		t.Fatalf("notes: %s", body)
	}
}

// The stack's status line names the newer of a failed deploy through Brine's
// own agent and an older one.
func TestLocalStackStatusLineNamesTheNewerFailure(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	// Both are later than the stack was made; earlier ones would be another
	// stack's.
	rec := hostRecord(hostdeploy.LocalHost, "up", "failed", "workspace", "", -2*time.Minute, "")
	rec.Stack = "web"
	if err := r.svc.Store.Save(rec); err != nil {
		t.Fatal(err)
	}
	page := r.do("GET", "/stacks/web", r.session, nil).Body.String()
	if !strings.Contains(page, "<span>last up</span>") || !strings.Contains(page, `href="/stacks/web?tab=history">History</a>`) || !strings.Contains(page, "failed") {
		t.Fatalf("the agent's failed deploy is not on the status line: %s", page)
	}
	older := hostRecord(hostdeploy.LocalHost, "restart", "failed", "workspace", "", -time.Minute, "")
	older.Stack = "web"
	if err := r.svc.Store.Save(older); err != nil {
		t.Fatal(err)
	}
	if page = r.do("GET", "/stacks/web", r.session, nil).Body.String(); !strings.Contains(page, "<span>last up</span>") {
		t.Fatal("an older failed request hid the agent's newer failure")
	}
	newer := hostRecord(hostdeploy.LocalHost, "restart", "failed", "workspace", "", -3*time.Minute, "")
	newer.Stack = "web"
	if err := r.svc.Store.Save(newer); err != nil {
		t.Fatal(err)
	}
	page = r.do("GET", "/stacks/web", r.session, nil).Body.String()
	if !strings.Contains(page, "<span>last restart</span>") || !strings.Contains(page, `href="/stacks/web?tab=history">History</a>`) {
		t.Fatalf("the newer failed request is not on the status line: %s", page)
	}
}

// A stack whose entrypoint is gone from its files is refused before anything
// is uploaded, with the reason, rather than sending an empty project.
func TestPlanWithoutTheEntrypointSendsNothing(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	stack, err := r.store.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(stack.PklPath); err != nil {
		t.Fatal(err)
	}
	w := r.post("/web/stacks/web/host/plan", nil)
	body := w.Body.String()
	if !strings.Contains(body, "The source cannot be read") || !strings.Contains(body, "its entrypoint "+stack.EffectiveEntrypoint()+" is not among the stack&#39;s files. Nothing was sent.") {
		t.Fatalf("plan: %d %s", w.Code, body)
	}
	if r.host.uploads != 0 || len(r.host.planReqs) != 0 {
		t.Fatalf("uploads %d, plans %d", r.host.uploads, len(r.host.planReqs))
	}
}

// A container's own page has Start off while the container runs, with the
// reason, and each action's state answer carries whether it runs now, so Start
// follows it without a reload.
func TestContainerPageStartIsOffWhileItRuns(t *testing.T) {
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

// A process quarantine record the dill program left before the upgrade refuses
// a local stack's Plan, for stop too, and an Apply reviewed before the record
// appeared, with the refusal's sentence and nothing sent; Git auto-deploy is
// refused the same way.
func TestProcessQuarantineRefusesLocalPlansAppliesAndGitAutoDeploy(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	quarantined := false
	r.svc.Quarantine = func(string) error {
		if quarantined {
			return errors.New("deployment quarantined")
		}
		return nil
	}
	reviewed := requestID(t, r.post("/web/stacks/web/host/plan", nil).Body.String())
	quarantined = true
	plans := len(r.host.planReqs)
	for _, action := range []string{"", "stop"} {
		form := url.Values{}
		if action != "" {
			form.Set("action", action)
		}
		if body := r.post("/web/stacks/web/host/plan", form).Body.String(); !strings.Contains(body, "A process quarantine record that the dill program left before the upgrade names this stack") || strings.Contains(body, "data-request=") {
			t.Fatalf("plan %q: %s", action, body)
		}
	}
	w := r.post("/web/stacks/web/host/apply", url.Values{"request": {reviewed}})
	if w.Header().Get("X-Brine-Host-Apply") == "sent" || !strings.Contains(w.Body.String(), "process quarantine") || r.host.applies != 0 {
		t.Fatalf("apply: %d %s (applies %d)", w.Code, w.Body.String(), r.host.applies)
	}
	if len(r.host.planReqs) != plans {
		t.Fatal("a refused plan reached the agent")
	}

	gitAutoDeployStack(t, r)
	if out, err := r.handler.AutoDeployGit(context.Background(), "g"); !errors.Is(err, hostdeploy.ErrQuarantined) || out.Deploy.Sent || r.host.applies != 0 {
		t.Fatalf("git auto-deploy: %+v %v", out, err)
	}
}

// A local Plan whose secret gate cannot list the engine's containers before the
// deadline, such as on a frozen engine, says the host didn't answer in time,
// not that the containers cannot be listed, and is still refused. The bound is
// a package variable, so this test must not run in parallel.
func TestLocalPlanWhoseGateHangsEndsInTime(t *testing.T) {
	old := hostdeploy.PlanAnswerTimeout
	hostdeploy.PlanAnswerTimeout = 100 * time.Millisecond
	defer func() { hostdeploy.PlanAnswerTimeout = old }()
	r, _ := newLocalDeployRig(t)
	r.svc.LocalGate = func(ctx context.Context, _ string) error {
		<-ctx.Done()
		// The gate's own words for a listing that failed, as it gives them.
		return errors.New("its containers cannot be listed or inspected")
	}
	body := r.post("/web/stacks/web/host/plan", nil).Body.String()
	if !strings.Contains(body, "The host didn&#39;t answer in time") || !strings.Contains(body, "Nothing was planned; try again.") || strings.Contains(body, "data-request=") || strings.Contains(body, "cannot be listed") {
		t.Fatalf("plan: %s", body)
	}
	if len(r.host.planReqs) != 0 {
		t.Fatal("the agent was asked to plan")
	}
}

// Deleting a local stack leaves the folder of its bound files and data, and the
// confirmation names it.
func TestLocalStackDeleteNamesTheDataFolderThatStays(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	recipes, err := store.NewFSRecipeStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r.handler.recipes = recipes
	r.handler.SetLocalStackData("/srv/brine/local-agent/stacks")
	body := r.do("GET", "/stacks/web", r.session, nil).Body.String()
	// The text is in a JavaScript string, where the slashes are escaped.
	if !strings.Contains(body, `The folder \/srv\/brine\/local-agent\/stacks\/web, with its bound files and the data its containers wrote, stays on this machine.`) {
		i := strings.Index(body, "Delete stack")
		t.Fatalf("no mention of the data folder in: %s", body[max(0, i-40):min(len(body), i+500)])
	}
}
