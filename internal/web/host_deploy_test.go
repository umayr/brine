package web

import (
	"context"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/updates"
	"github.com/umayr/brine/internal/webhooks"
)

type deployRig struct {
	*hostsRig
	store   *store.FSStore
	dir     *hosttest.DeployDir
	host    *hosttest.DeployHost
	local   *hosttest.Engine
	session map[string]string
	svc     *hostdeploy.Service
	// checksAt is where the checks for newer images are kept, once there are any.
	checksAt string
}

// enableDeploys has h send requests, with what h has now: its stacks, Git, agent
// and paired hosts, and Brine's own agent when local is set.
func enableDeploys(t testing.TB, h *Handler, requests hostdeploy.Deps, local bool, with ...func(*deploys.Deps)) *hostdeploy.Service {
	t.Helper()
	d := deploys.Deps{Stacks: h.Stacks, Dill: h.Agent.Dill(), Requests: requests, Hosts: &deploys.Hosts{}, Git: h.Git, Repos: h.Repos, Versions: h.Versions, Engine: h.Engine, Timeout: h.DeployTimeout, Webhooks: func() *webhooks.Service { return h.Webhooks }}
	d.Here = func(ctx context.Context) ([]engine.ContainerInfo, error) { return h.Agent.Engine().ListContainers(ctx) }
	if h.fleet != nil {
		d.Hosts.Paired = h.fleet.dir
	}
	if local {
		d.Hosts.Local = struct{ agentapi.HostServiceClient }{}
	}
	for _, set := range with {
		set(&d)
	}
	s, err := deploys.New(d)
	if err != nil {
		t.Fatal(err)
	}
	h.Deploys = s
	return s.Requests
}

func newDeployRig(t *testing.T) *deployRig {
	t.Helper()
	rig := newHostsRig(t, false)
	st := testutil.Stacks(t, "")
	testutil.Create(t, st, "web", "amends \"x\"\n")
	host := &hosttest.DeployHost{}
	dir := &hosttest.DeployDir{Host: host, Listed: []hosts.Host{{ID: "h1", Name: "edge", Connected: true}, {ID: "h2", Name: "spare", Connected: true}}}
	local := hosttest.NewEngine("local-engine")
	useStacks(t, rig.handler, st)
	rig.handler.Git = gitpkg.New()
	rig.handler.Agent = hosttest.Local(t, agent.NewLocalAgent(local, nil), rig.handler.Stacks, t.TempDir())
	rig.handler.fleet = rig.handler.hosts.newHostsAccess(dir, rig.lab.Manager())
	svc := enableDeploys(t, rig.handler, hosttest.Requests(dir, hostdeploy.NewStore(t.TempDir())), false)
	return &deployRig{hostsRig: rig, store: st, dir: dir, host: host, local: local, session: rig.session(), svc: svc}
}

// remake makes the rig's deploys again, once the test changed what the handler
// has.
func (r *deployRig) remake(t *testing.T, with ...func(*deploys.Deps)) {
	t.Helper()
	r.svc = enableDeploys(t, r.handler, r.svc.Deps, r.handler.Deploys.LocalRuns(), append(with, func(d *deploys.Deps) { d.Checks = r.checksAt })...)
}

// checks has newer images looked for, with the results kept in the file at path.
func (r *deployRig) checks(t *testing.T, path string) *updates.Checker {
	t.Helper()
	r.checksAt = path
	r.remake(t)
	return r.handler.Deploys.Updates()
}

// do asks for a stack's address on the host the stack is on, where a test
// writes it as of this machine.
func (r *deployRig) do(method, path string, header map[string]string, form url.Values) *httptest.ResponseRecorder {
	return r.hostsRig.do(method, r.onHost(path), header, form)
}

// onHost is path with the address each stack has on the host it is on now.
func (r *deployRig) onHost(path string) string {
	return localStackPath.ReplaceAllStringFunc(path, func(at string) string {
		name := at[strings.LastIndexByte(at, '/')+1:]
		if st, err := r.store.Get(store.StackID(name)); err == nil && st.Host != "" {
			return "/stacks/" + r.handler.addressName(st.Host) + "/" + name
		}
		return at
	})
}

var localStackPath = regexp.MustCompile(`/stacks/(local|synthetic)/[^/?]+`)

func (r *deployRig) post(path string, form url.Values) *httptest.ResponseRecorder {
	return r.do("POST", path, r.session, form)
}

func requestID(t *testing.T, body string) string {
	t.Helper()
	const mark = `data-request="`
	_, after, ok := strings.Cut(body, mark)
	if !ok {
		t.Fatalf("no review in: %s", body)
	}
	rest := after
	return rest[:strings.Index(rest, `"`)]
}

func TestHostStackPlansAppliesAndReadsStatus(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	if w := r.post("/web/stacks/local/web/host", url.Values{"host": {"h1"}}); w.Code != 200 || !strings.Contains(w.Body.String(), "Target changed") {
		t.Fatalf("set target: %d %s", w.Code, w.Body.String())
	}
	w := r.post("/web/stacks/local/web/host/plan", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Apply to edge") || strings.Contains(w.Body.String(), "Not deployed by Brine") {
		t.Fatalf("plan: %d %s", w.Code, w.Body.String())
	}
	id := requestID(t, w.Body.String())

	w = r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}})
	body := w.Body.String()
	if w.Code != 200 || w.Header().Get("X-Brine-Host-Apply") != "sent" || body != "Creating container web-app\n" {
		t.Fatalf("apply: %d %q", w.Code, body)
	}
	// The same request is not sent again.
	w = r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}})
	if w.Code != 409 || r.host.Applies != 1 {
		t.Fatalf("second apply: %d applies=%d", w.Code, r.host.Applies)
	}
	r.host.Answered = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: "succeeded"}}}
	w = r.do("GET", "/web/stacks/local/web/host/status?request="+id, r.session, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `data-level="done"`) || strings.Contains(w.Body.String(), "every 3s") {
		t.Fatalf("status: %d %s", w.Code, w.Body.String())
	}
}

func TestHostStackFirstDeployedOutsideBrineNamesWhatChanges(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.host.Verb = "recreate"
	r.store.SetHost("web", "h1")
	w := r.post("/web/stacks/local/web/host/plan", nil)
	body := w.Body.String()
	if !strings.Contains(body, "Not deployed by Brine") || !strings.Contains(body, "recreate") || !strings.Contains(body, `name="take_over"`) {
		t.Fatalf("plan: %s", body)
	}
	id := requestID(t, body)
	w = r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}})
	if w.Code != 409 || r.host.Applies != 0 || w.Header().Get("X-Brine-Plan") != "" { // it can be confirmed and sent
		t.Fatalf("apply without confirmation: %d applies=%d", w.Code, r.host.Applies)
	}
	w = r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}, "take_over": {"on"}})
	if w.Code != 200 || r.host.Applies != 1 {
		t.Fatalf("confirmed apply: %d applies=%d %s", w.Code, r.host.Applies, w.Body.String())
	}
}

func TestHostRoutesNeedTheOwnersBrowserSession(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	for _, path := range []string{"plan", "apply", "update-pull", "cancel", "acknowledge", "fence", "discard"} {
		if w := r.do("POST", "/web/stacks/local/web/host/"+path, hostsBearer(), url.Values{"action": {"down"}}); w.Code != 403 {
			t.Errorf("%s with a token: %d", path, w.Code)
		}
		if w := r.do("POST", "/web/stacks/local/web/host/"+path, nil, url.Values{"action": {"down"}}); w.Code != 401 && w.Code != 302 && w.Code != 403 {
			t.Errorf("%s anonymously: %d", path, w.Code)
		}
	}
	if w := r.do("GET", "/web/stacks/local/web/host/history", hostsBearer(), nil); w.Code != 200 {
		t.Errorf("history with the owner's token: %d", w.Code)
	}
}

func TestHostTargetIsRefusedWhileContainersAreThere(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	local := hosttest.NewEngine("local-engine", engine.ContainerInfo{Name: "web-app", State: "running", Stack: "web"})
	r.handler.Agent = hosttest.Local(t, agent.NewLocalAgent(local, nil), r.handler.Stacks, t.TempDir())
	w := r.post("/web/stacks/local/web/host", url.Values{"host": {"h1"}})
	if !strings.Contains(w.Body.String(), "containers on synthetic") {
		t.Fatalf("local containers: %s", w.Body.String())
	}
	if st, _ := r.store.Get("web"); st.Host != "" {
		t.Fatal("the target changed")
	}
	r.handler.Agent = hosttest.Local(t, agent.NewLocalAgent(hosttest.NewEngine("local-engine"), nil), r.handler.Stacks, t.TempDir())
	if w := r.post("/web/stacks/local/web/host", url.Values{"host": {"h1"}}); !strings.Contains(w.Body.String(), "Target changed") {
		t.Fatalf("no containers: %s", w.Body.String())
	}
	r.host.Existing = []*agentapi.Container{{Stack: "web"}}
	w = r.post("/web/stacks/local/web/host", url.Values{"host": {""}})
	if !strings.Contains(w.Body.String(), "containers on its host") {
		t.Fatalf("host containers: %s", w.Body.String())
	}
	if st, _ := r.store.Get("web"); st.Host != "h1" {
		t.Fatal("the target changed")
	}
	r.host.Existing = nil
	if w := r.post("/web/stacks/local/web/host", url.Values{"host": {"nope"}}); !strings.Contains(w.Body.String(), "not paired") {
		t.Fatalf("unknown host: %s", w.Body.String())
	}
}

// Git auto-deploy runs for host stacks too, so it does not hold a stack on this
// machine; an unresolved request does.
func TestHostTargetKeepsAutoDeployAndRefusesAnUnresolvedRequest(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	repo, _ := r.store.RepoDir("gitstack")
	testutil.Write(t, filepath.Join(repo, "compose.pkl"), "x\n")
	if _, err := r.store.CreateFromGit("gitstack", "", "gitstack", &store.GitSource{URL: "https://example.invalid/x.git", Branch: "main", AutoDeploy: true}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	if w := r.post("/web/stacks/local/gitstack/host", url.Values{"host": {"h1"}}); !strings.Contains(w.Body.String(), "Target changed") {
		t.Fatalf("auto-deploy: %s", w.Body.String())
	}
	if st, _ := r.store.Get("gitstack"); st.Host != "h1" || !st.Git.AutoDeploy {
		t.Fatalf("moved: %+v", st)
	}
	testutil.OK(t, r.store.SetHost("web", "h1"))
	w := r.post("/web/stacks/local/web/host/plan", nil)
	id := requestID(t, w.Body.String())
	r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}})
	// Dill says unknown: the stack is blocked, and cannot move.
	r.host.Answered = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: "unknown", Reason: "engine_lost"}}}
	r.do("GET", "/web/stacks/local/web/host/status?request="+id, r.session, nil)
	w = r.post("/web/stacks/local/web/host", url.Values{"host": {""}})
	if !strings.Contains(w.Body.String(), "not resolved") {
		t.Fatalf("unresolved: %s", w.Body.String())
	}
	w = r.post("/web/stacks/local/web/host/plan", nil)
	if !strings.Contains(w.Body.String(), "not resolved") && !strings.Contains(w.Body.String(), "no final answer") {
		t.Fatalf("plan while blocked: %s", w.Body.String())
	}
}

func TestHostRoutesAreOffWithoutHostDeploys(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, true)
	s := rig.session()
	if w := rig.do("POST", "/web/stacks/local/web/host/plan", s, nil); w.Code != 404 {
		t.Fatalf("plan: %d", w.Code)
	}
}

// A host stack's containers are on its host: the tab reads them there, links to
// the host's pages, and never asks this machine's Dill or engine.
func TestHostStackContainersComeFromItsHost(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	r.host.Existing = []*agentapi.Container{{Id: strings.Repeat("a", 64), Name: "web-app", Image: "nginx:1", State: "running", Status: "Up 1 hour", Stack: "web"}}
	r.local.Down = true // reading this machine's engine would fail
	w := r.do("GET", "/web/stacks/local/web/containers", r.session, nil)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "/hosts/h1/containers/"+strings.Repeat("a", 64)) || !strings.Contains(body, "/web/hosts/h1/containers/") || strings.Contains(body, `href="/containers/`) {
		t.Fatalf("containers: %d %s", w.Code, body)
	}
	// A host that is gone is not known, not empty.
	r.svc.Dir.(*hosttest.DeployDir).Listed = nil
	w = r.do("GET", "/web/stacks/local/web/containers", r.session, nil)
	if body = w.Body.String(); !strings.Contains(body, "has been removed") || !strings.Contains(body, "ui-alert-unknown") || strings.Contains(body, ">No containers<") {
		t.Fatalf("unreadable host: %s", body)
	}
}

// A review that something else replaced is refused in plain words, and sends nothing.
func TestHostApplyOfAReplacedReviewSaysSo(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	first := requestID(t, r.post("/web/stacks/local/web/host/plan", nil).Body.String())
	r.post("/web/stacks/local/web/host/plan", nil)
	w := r.post("/web/stacks/local/web/host/apply", url.Values{"request": {first}})
	if w.Code != 409 || r.host.Applies != 0 || !strings.Contains(w.Body.String(), "The review changed") || w.Header().Get("X-Brine-Plan") != "out-of-date" {
		t.Fatalf("%d applies=%d %s", w.Code, r.host.Applies, w.Body.String())
	}
}

// A host stack's page offers Git auto-deploy, says where it deploys, and says it
// is on once it is.
func TestHostGitStackOffersAutoDeploy(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	repo, _ := r.store.RepoDir("g")
	testutil.Write(t, filepath.Join(repo, "compose.pkl"), "x\n")
	if _, err := r.store.CreateFromGit("g", "", "g", &store.GitSource{URL: "https://example.invalid/r.git", Branch: "main"}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	testutil.OK(t, r.store.SetHost("g", "h1"))
	w := r.do("GET", "/stacks/local/g", r.session, nil)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, `name="git_auto_deploy"`) || strings.Contains(body, "git-auto-deploy-host-reason") || !strings.Contains(body, "Auto-deploy new commits") || !strings.Contains(body, "deploys each new commit once to") || strings.Contains(body, "auto-deploy on") {
		t.Fatalf("%d %s", w.Code, body)
	}
	st, _ := r.store.Get("g")
	src := *st.Git
	src.AutoDeploy = true
	testutil.OK(t, r.store.UpdateGitSource("g", &src))
	if body = r.do("GET", "/stacks/local/g", r.session, nil).Body.String(); !strings.Contains(body, "auto-deploy on") || strings.Contains(body, "auto-deploy paused") || !strings.Contains(body, ">Poll interval<") {
		t.Fatalf("on: %s", body)
	}
}

// Without an agent to deploy through, a local stack's page keeps auto-deploy
// paused and says so.
func TestLocalGitStackShowsAutoDeployPausedWithoutBrinesOwnAgent(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	repo, _ := r.store.RepoDir("g")
	testutil.Write(t, filepath.Join(repo, "compose.pkl"), "x\n")
	if _, err := r.store.CreateFromGit("g", "", "g", &store.GitSource{URL: "https://example.invalid/r.git", Branch: "main", AutoDeploy: true}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	body := r.do("GET", "/stacks/local/g", r.session, nil).Body.String()
	if !strings.Contains(body, "auto-deploy paused") || strings.Contains(body, "auto-deploy on") || !strings.Contains(body, "Saved interval (polling paused)") || !strings.Contains(body, "Save auto-deploy preference (paused; deploy manually)") {
		t.Fatalf("%s", body)
	}
	if body = r.do("GET", "/web/stacks", r.session, nil).Body.String(); !strings.Contains(body, ">auto-deploy paused<") {
		t.Fatalf("inventory: %s", body)
	}
}

// Stop and down are reviewed like a deploy, and applied once.
func TestHostStackStopAndDownAreOfferedPlannedAndApplied(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	page := func() string { return r.do("GET", "/stacks/local/web", r.session, nil).Body.String() }
	body := page()
	if !strings.Contains(body, `id="host-stop-button"`) || !strings.Contains(body, `id="host-down-button"`) {
		t.Fatalf("stop and down missing although listed: %s", body)
	}
	w := r.post("/web/stacks/local/web/host/plan", url.Values{"action": {"down"}})
	review := w.Body.String()
	if w.Code != 200 || !strings.Contains(review, ">Down</h2>") || !strings.Contains(review, "Down on edge") || strings.Contains(review, `name="take_over"`) {
		t.Fatalf("down review: %d %s", w.Code, review)
	}
	if !strings.Contains(review, "Not deployed by Brine") || strings.Contains(review, `name="take_over"`) {
		t.Fatalf("a down of a stack Brine never deployed must say so and ask nothing: %s", review)
	}
	if got := r.host.PlanReqs[len(r.host.PlanReqs)-1].GetRequest().GetAction(); got != agentapi.DeployAction_DEPLOY_ACTION_DOWN {
		t.Fatalf("action sent: %v", got)
	}
	id := requestID(t, review)
	w = r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}})
	if w.Code != 200 || r.host.Applies != 1 {
		t.Fatalf("apply: %d applies=%d %s", w.Code, r.host.Applies, w.Body.String())
	}
	if w = r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}}); w.Code != 409 || r.host.Applies != 1 {
		t.Fatalf("second apply: %d applies=%d", w.Code, r.host.Applies)
	}
	if w = r.post("/web/stacks/local/web/host/plan", url.Values{"action": {"rm"}}); !strings.Contains(w.Body.String(), "not available") {
		t.Fatalf("an action nobody offers: %s", w.Body.String())
	}
}

// A network Dill kept on purpose is shown as kept, not as a failure.
func TestKeptResourceIsNotShownAsFailed(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	rec := &hostdeploy.Record{Version: 1, RequestID: strings.Repeat("a", 32), Stack: "web", StackID: "web", Host: "h1", State: hostdeploy.StateRecorded, Outcome: "succeeded", Action: "down"}
	res, _ := protojson.Marshal(&agentapi.DeployResult{Outcome: "succeeded", Resources: []*agentapi.ResourceResult{
		{Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app"}, Verb: "remove", State: "done"},
		{Resource: &agentapi.DeployResource{Kind: "network", Name: "web"}, Verb: "remove", State: "kept"},
	}})
	rec.Result = res
	v := r.handler.deploys.recordView(rec, nil)
	if len(v.Resources) != 2 || v.Resources[1].State != "kept" || v.Level != "done" || v.Words != "Taken down" {
		t.Fatalf("%+v", v)
	}
	w := httptest.NewRecorder()
	r.handler.render(w, "host-record", v)
	if !strings.Contains(w.Body.String(), "Left in place on purpose, not a failure") {
		t.Fatalf("%s", w.Body.String())
	}
}

// A stop or down planned or applied from a browser session without its CSRF
// token is refused before the host hears of it.
func TestHostStopAndDownNeedTheCSRFToken(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	noToken := map[string]string{"Cookie": r.session["Cookie"]}
	for _, action := range []string{"stop", "down"} {
		if w := r.do("POST", "/web/stacks/local/web/host/plan", noToken, url.Values{"action": {action}}); w.Code != 403 {
			t.Errorf("%s without a CSRF token: %d", action, w.Code)
		}
	}
	if w := r.do("POST", "/web/stacks/local/web/host/apply", noToken, url.Values{"request": {strings.Repeat("a", 32)}}); w.Code != 403 {
		t.Errorf("apply without a CSRF token: %d", w.Code)
	}
	if len(r.host.PlanReqs) != 0 || r.host.Applies != 0 {
		t.Fatalf("the host was reached: plans=%d applies=%d", len(r.host.PlanReqs), r.host.Applies)
	}
}

// A bound config that is not in the project would become an empty folder on
// the host, which the engine then cannot mount as a file: the review says so
// before anything is applied, and leaves a folder for data alone.
func TestHostReviewWarnsOfAFolderNamedLikeAFile(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	r.host.Folders = []string{"nginx.conf", "data"}
	body := r.post("/web/stacks/local/web/host/plan", nil).Body.String()
	if !strings.Contains(body, "data-host-file-folders") || !strings.Contains(body, "nginx.conf</span>, so the host would make an empty folder") {
		t.Fatalf("no warning: %s", body)
	}
	if i := strings.Index(body, "data-host-file-folders"); strings.Contains(body[i:i+700], "<span class=\"stack-mono\">data</span>") {
		t.Fatalf("a folder for data was named: %s", body[i:i+700])
	}
	r.host.Folders = []string{"data"}
	if body := r.post("/web/stacks/local/web/host/plan", nil).Body.String(); strings.Contains(body, "data-host-file-folders") {
		t.Fatalf("a folder for data was warned about: %s", body)
	}
}

// A Plan that runs out of time says in which phase, stores no review, and
// leaves the stack free for the next Plan. The bounds are package variables, so
// these tests must not run in parallel.
func TestHostPlanThatRunsOutOfTimeSaysWhere(t *testing.T) {
	oldAnswer, oldUpload := hostdeploy.PlanAnswerTimeout, hostdeploy.PlanUploadTimeout
	hostdeploy.PlanAnswerTimeout, hostdeploy.PlanUploadTimeout = 100*time.Millisecond, 300*time.Millisecond
	defer func() { hostdeploy.PlanAnswerTimeout, hostdeploy.PlanUploadTimeout = oldAnswer, oldUpload }()
	for _, tc := range []struct {
		name, want string
		set        func(*hosttest.DeployHost)
	}{
		{"host never answers", "The host didn&#39;t answer in time", func(d *hosttest.DeployHost) { d.Hang = true }},
		{"host never describes itself", "The host didn&#39;t answer in time", func(d *hosttest.DeployHost) { d.HangDescribe = true }},
		{"upload never finishes", "The upload to the host didn&#39;t finish in time", func(d *hosttest.DeployHost) { d.HangUpload = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDeployRig(t)
			if w := r.post("/web/stacks/local/web/host", url.Values{"host": {"h1"}}); w.Code != 200 {
				t.Fatalf("set target: %d %s", w.Code, w.Body.String())
			}
			tc.set(r.host)
			start := time.Now()
			w := r.post("/web/stacks/local/web/host/plan", nil)
			body := w.Body.String()
			if time.Since(start) > 5*time.Second {
				t.Fatalf("the plan took %s", time.Since(start))
			}
			if !strings.Contains(body, tc.want) || !strings.Contains(body, "Nothing was planned; try again.") || strings.Contains(body, "data-request=") || strings.Contains(body, "Apply to") {
				t.Fatalf("plan: %d %s", w.Code, body)
			}
			r.host.Hang, r.host.HangUpload, r.host.HangDescribe = false, false, false
			if w := r.post("/web/stacks/local/web/host/plan", nil); !strings.Contains(w.Body.String(), "Apply to edge") {
				t.Fatalf("next plan: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

// A refused host says why where a plan or an action would say it is not
// connected, and that nothing was sent.
func TestARefusedHostIsNamedNotCalledDisconnected(t *testing.T) {
	t.Parallel()
	h := newHandler(t, Deps{})
	n := h.hostMessage(context.Background(), &hosts.RefusedError{Reason: "Agent runs v0.9.0; upgrade the agent."})
	if n.Title != "Host refused" || !strings.Contains(n.Text, "upgrade the agent") || !strings.Contains(n.Text, "Nothing was sent") || strings.Contains(n.Text, "not connected") {
		t.Fatalf("%+v", n)
	}
	if got := hostDownText(hosts.Host{Name: "edge", Refused: "r."}); got != "edge was refused: r." {
		t.Fatal(got)
	}
	if got := hostDownText(hosts.Host{Name: "edge"}); got != "edge is disconnected." {
		t.Fatal(got)
	}
}

// One record that cannot be read is named beside the others, and still blocks a
// deploy.
func TestHostHistoryNamesAnUnreadableRecord(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	dir := t.TempDir()
	r.svc.Store = hostdeploy.NewStore(dir)
	r.post("/web/stacks/local/web/host/apply", url.Values{"request": {requestID(t, r.post("/web/stacks/local/web/host/plan", nil).Body.String())}})
	bad := strings.Repeat("f", 32) + ".json"
	testutil.Write(t, filepath.Join(dir, "web", bad), "{")
	body := r.do("GET", "/web/stacks/local/web/host/history", r.session, nil).Body.String()
	if !strings.Contains(body, filepath.Join("web", bad)) || !strings.Contains(body, "<b data-host-outcome>Deployed</b>") || strings.Contains(body, "No request has been sent") {
		t.Fatal(body)
	}
	if w := r.post("/web/stacks/local/web/host/plan", nil); strings.Contains(w.Body.String(), "data-request=") || r.host.Applies != 1 {
		t.Fatal(w.Body.String())
	}
}

// Every choice of a review has a field in the form that plans again: one without is dropped when it is ticked.
func TestPlanningAgainSendsEveryChoice(t *testing.T) {
	t.Parallel()
	page := deployedRig(t)
	body := page.do("GET", "/stacks/local/web", page.session, nil).Body.String()
	_, form, _ := strings.Cut(body, `id="host-replan-form"`)
	form, _, _ = strings.Cut(form, "</form>")
	review := hostReviewData{Pulled: true, DeletesData: true}
	review.Deploys = true
	for name := range review.Choices() {
		if !strings.Contains(form, `name="`+name+`"`) {
			t.Errorf("the form that plans again has no field %q", name)
		}
	}
}

// A stack of a revoked host is not shown with the host's ID as its name.
func TestStackOfARemovedHostDoesNotShowItsID(t *testing.T) {
	t.Parallel()
	r := deployedRig(t)
	const gone = "6907e24abab09f84"
	testutil.OK(t, r.store.SetHost("web", gone))
	page := r.do("GET", "/stacks/local/web", r.session, nil).Body.String()
	for _, want := range []string{`">its removed host</a>`, "<span>has been removed</span>", "Nothing is sent to its removed host"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// The target choices and request paths may carry the ID; no words do.
	for _, shown := range []string{">" + gone, "Deploys to " + gone, "on " + gone} {
		if strings.Contains(page, shown) {
			t.Errorf("page says %q", shown)
		}
	}
}

// The review names the engine by its kind. The engine's ID and the upload's
// digest are kept as reported, under Details.
func TestReviewKeepsIDsOutOfTheFacts(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	testutil.OK(t, r.store.SetHost("web", "h1"))
	body := r.post("/web/stacks/local/web/host/plan", nil).Body.String()
	shown, details, ok := strings.Cut(body, "data-plan-details hidden>")
	if !ok || strings.Contains(shown, "docker:one") || strings.Contains(shown, ">Upload<") {
		t.Fatalf("shown: %s", body)
	}
	for _, want := range []string{"<dt>Engine</dt><dd>docker</dd>", "docker:one", "<dt>Upload</dt>"} {
		if !strings.Contains(details, want) {
			t.Errorf("details lack %q: %s", want, details)
		}
	}
}

// The review shows the commands a plan reports, folded and as text.
func TestHostReviewShowsCommands(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.post("/web/stacks/local/web/host", url.Values{"host": {"h1"}})
	review := func() string {
		t.Helper()
		w := r.post("/web/stacks/local/web/host/plan", nil)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
		return w.Body.String()
	}
	r.host.Commands = &agentapi.PlanCommands{LeftOut: 3, Items: []*agentapi.PlannedCommand{
		{Job: "backup", Name: "command", Before: "sh -c old", After: "sh -c echo one\necho <two>", Cut: true},
		{Service: "db", Name: "save", After: "tar one"},
		{Service: "db", Name: "remove", After: "rm one"},
	}}
	body := review()
	for _, want := range []string{"job backup", "snapshot of service db", "save, remove", "sh -c old", "sh -c echo one\necho &lt;two&gt;",
		"only the start of the command", "3 more commands are not shown", `class="ui-diff-commands" id="plan-`} {
		if !strings.Contains(body, want) {
			t.Fatalf("review lacks %q: %s", want, body)
		}
	}
	if strings.Count(body, "data-host-commands>") != 2 {
		t.Fatal(body)
	}
}
