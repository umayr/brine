package web

import (
	"context"
	"io"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
)

type fakeUp struct {
	grpc.ClientStream
}

func (fakeUp) Send(*agentapi.UploadProjectRequest) error { return nil }
func (fakeUp) CloseAndRecv() (*agentapi.UploadProjectResponse, error) {
	return &agentapi.UploadProjectResponse{SnapshotId: "snap", Digest: "0123456789abcdef"}, nil
}

type fakeApply struct {
	grpc.ClientStream
	msgs []*agentapi.ApplyResponse
}

func (a *fakeApply) Recv() (*agentapi.ApplyResponse, error) {
	if len(a.msgs) == 0 {
		return nil, io.EOF
	}
	m := a.msgs[0]
	a.msgs = a.msgs[1:]
	return m, nil
}

// deployHost is a host agent as far as deploying goes.
type deployHost struct {
	agentapi.HostServiceClient
	existing []*agentapi.Container
	status   *agentapi.RecordAnswer
	applies  int
	verb     string
	// refusal, when set, is the host's answer to Plan.
	refusal *agentapi.Refusal
	// secrets answers SecretStatus.
	secrets *agentapi.SecretStatusResponse
}

func (d *deployHost) Describe(context.Context, *agentapi.DescribeRequest, ...grpc.CallOption) (*agentapi.DescribeResponse, error) {
	return &agentapi.DescribeResponse{Engine: &agentapi.EngineInfo{Id: "docker:one"}, Deploy: &agentapi.DeployInfo{Api: hostdeploy.DeployAPI, Actions: []string{"up"}}}, nil
}
func (d *deployHost) ListContainers(context.Context, *agentapi.ListContainersRequest, ...grpc.CallOption) (*agentapi.ListContainersResponse, error) {
	return &agentapi.ListContainersResponse{Containers: d.existing}, nil
}
func (d *deployHost) UploadProject(context.Context, ...grpc.CallOption) (grpc.ClientStreamingClient[agentapi.UploadProjectRequest, agentapi.UploadProjectResponse], error) {
	return fakeUp{}, nil
}
func (d *deployHost) Plan(context.Context, *agentapi.PlanRequest, ...grpc.CallOption) (*agentapi.PlanResponse, error) {
	if d.refusal != nil {
		return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: d.refusal}}, nil
	}
	verb := d.verb
	if verb == "" {
		verb = "create"
	}
	return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Plan{Plan: &agentapi.DeployPlan{Digest: "d", Changes: []*agentapi.PlannedChange{
		{Verb: verb, Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app"}},
	}}}}, nil
}
func (d *deployHost) Apply(context.Context, *agentapi.ApplyRequest, ...grpc.CallOption) (grpc.ServerStreamingClient[agentapi.ApplyResponse], error) {
	d.applies++
	return &fakeApply{msgs: []*agentapi.ApplyResponse{
		{Part: &agentapi.ApplyResponse_Event{Event: &agentapi.DeployEvent{Seq: 1, Kind: "resource_started", Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app"}, Verb: "create"}}},
		{Part: &agentapi.ApplyResponse_Result{Result: &agentapi.DeployResult{Outcome: "succeeded"}}},
	}}, nil
}
func (d *deployHost) SecretStatus(context.Context, *agentapi.SecretStatusRequest, ...grpc.CallOption) (*agentapi.SecretStatusResponse, error) {
	return d.secrets, nil
}
func (d *deployHost) Status(context.Context, *agentapi.StatusRequest, ...grpc.CallOption) (*agentapi.StatusResponse, error) {
	return &agentapi.StatusResponse{Answer: d.status}, nil
}

type deployDir struct {
	host   *deployHost
	listed []hosts.Host
}

func (d *deployDir) List() []hosts.Host { return d.listed }
func (d *deployDir) Get(id string) (hosts.Host, bool) {
	for _, h := range d.listed {
		if h.ID == id {
			return h, true
		}
	}
	return hosts.Host{}, false
}
func (d *deployDir) Client(id string) (agentapi.HostServiceClient, error) {
	if _, ok := d.Get(id); !ok {
		return nil, hosts.ErrNotFound
	}
	return d.host, nil
}

type deployRig struct {
	*hostsRig
	store   *store.FSStore
	dir     *deployDir
	host    *deployHost
	local   *hosttest.Engine
	session map[string]string
	svc     *hostdeploy.Service
}

func newDeployRig(t *testing.T) *deployRig {
	t.Helper()
	rig := newHostsRig(t, false)
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("web", "amends \"x\"\n"); err != nil {
		t.Fatal(err)
	}
	host := &deployHost{}
	dir := &deployDir{host: host, listed: []hosts.Host{{ID: "h1", Name: "edge", Connected: true}, {ID: "h2", Name: "spare", Connected: true}}}
	local := hosttest.NewEngine("local-engine")
	rig.handler.store = st
	rig.handler.agent = agent.NewLocalAgent(local, nil)
	rig.handler.EnableHosts(dir, rig.lab.Manager())
	svc := hostdeploy.New(dir, hostdeploy.NewStore(t.TempDir()), nil)
	rig.handler.EnableHostDeploys(svc)
	return &deployRig{hostsRig: rig, store: st, dir: dir, host: host, local: local, session: rig.session(), svc: svc}
}

func (r *deployRig) post(path string, form url.Values) *httptest.ResponseRecorder {
	return r.do("POST", path, r.session, form)
}

func requestID(t *testing.T, body string) string {
	t.Helper()
	const mark = `data-request="`
	i := strings.Index(body, mark)
	if i < 0 {
		t.Fatalf("no review in: %s", body)
	}
	rest := body[i+len(mark):]
	return rest[:strings.Index(rest, `"`)]
}

func TestHostStackPlansAppliesAndReadsStatus(t *testing.T) {
	r := newDeployRig(t)
	if w := r.post("/web/stacks/web/host", url.Values{"host": {"h1"}}); w.Code != 200 || !strings.Contains(w.Body.String(), "Target changed") {
		t.Fatalf("set target: %d %s", w.Code, w.Body.String())
	}
	w := r.post("/web/stacks/web/host/plan", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Apply to edge") || strings.Contains(w.Body.String(), "Not deployed by Brine") {
		t.Fatalf("plan: %d %s", w.Code, w.Body.String())
	}
	id := requestID(t, w.Body.String())

	w = r.post("/web/stacks/web/host/apply", url.Values{"request": {id}})
	body := w.Body.String()
	if w.Code != 200 || w.Header().Get("X-Brine-Host-Apply") != "sent" || !strings.Contains(body, "resource_started container/web-app") || !strings.Contains(body, "[brine] result outcome=succeeded") {
		t.Fatalf("apply: %d %q", w.Code, body)
	}
	// The same request is not sent again.
	w = r.post("/web/stacks/web/host/apply", url.Values{"request": {id}})
	if w.Code != 409 || r.host.applies != 1 {
		t.Fatalf("second apply: %d applies=%d", w.Code, r.host.applies)
	}
	r.host.status = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: "succeeded"}}}
	w = r.do("GET", "/web/stacks/web/host/status?request="+id, r.session, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Succeeded") || strings.Contains(w.Body.String(), "hx-trigger") {
		t.Fatalf("status: %d %s", w.Code, w.Body.String())
	}
}

func TestHostStackFirstDeployedOutsideBrineNamesWhatChanges(t *testing.T) {
	r := newDeployRig(t)
	r.host.verb = "recreate"
	r.store.SetHost("web", "h1")
	w := r.post("/web/stacks/web/host/plan", nil)
	body := w.Body.String()
	if !strings.Contains(body, "Not deployed by Brine") || !strings.Contains(body, "recreate") || !strings.Contains(body, `name="take_over"`) {
		t.Fatalf("plan: %s", body)
	}
	id := requestID(t, body)
	w = r.post("/web/stacks/web/host/apply", url.Values{"request": {id}})
	if w.Code != 409 || r.host.applies != 0 {
		t.Fatalf("apply without confirmation: %d applies=%d", w.Code, r.host.applies)
	}
	w = r.post("/web/stacks/web/host/apply", url.Values{"request": {id}, "take_over": {"on"}})
	if w.Code != 200 || r.host.applies != 1 {
		t.Fatalf("confirmed apply: %d applies=%d %s", w.Code, r.host.applies, w.Body.String())
	}
}

func TestHostRoutesNeedTheOwnersBrowserSession(t *testing.T) {
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	for _, path := range []string{"plan", "apply", "cancel", "acknowledge", "fence", "discard"} {
		if w := r.do("POST", "/web/stacks/web/host/"+path, hostsBearer(), nil); w.Code != 403 {
			t.Errorf("%s with a token: %d", path, w.Code)
		}
		if w := r.do("POST", "/web/stacks/web/host/"+path, nil, nil); w.Code != 401 && w.Code != 302 && w.Code != 403 {
			t.Errorf("%s anonymously: %d", path, w.Code)
		}
	}
	if w := r.do("GET", "/web/stacks/web/host/history", hostsBearer(), nil); w.Code != 200 {
		t.Errorf("history with the owner's token: %d", w.Code)
	}
}

func TestHostTargetIsRefusedWhileContainersAreThere(t *testing.T) {
	r := newDeployRig(t)
	local := hosttest.NewEngine("local-engine", engine.ContainerInfo{Name: "web-app", State: "running", Stack: "web"})
	r.handler.agent = agent.NewLocalAgent(local, nil)
	w := r.post("/web/stacks/web/host", url.Values{"host": {"h1"}})
	if !strings.Contains(w.Body.String(), "containers on this machine") {
		t.Fatalf("local containers: %s", w.Body.String())
	}
	if st, _ := r.store.Get("web"); st.Host != "" {
		t.Fatal("the target changed")
	}
	r.handler.agent = agent.NewLocalAgent(hosttest.NewEngine("local-engine"), nil)
	if w := r.post("/web/stacks/web/host", url.Values{"host": {"h1"}}); !strings.Contains(w.Body.String(), "Target changed") {
		t.Fatalf("no containers: %s", w.Body.String())
	}
	r.host.existing = []*agentapi.Container{{Stack: "web"}}
	w = r.post("/web/stacks/web/host", url.Values{"host": {""}})
	if !strings.Contains(w.Body.String(), "containers on its host") {
		t.Fatalf("host containers: %s", w.Body.String())
	}
	if st, _ := r.store.Get("web"); st.Host != "h1" {
		t.Fatal("the target changed")
	}
	r.host.existing = nil
	if w := r.post("/web/stacks/web/host", url.Values{"host": {"nope"}}); !strings.Contains(w.Body.String(), "not paired") {
		t.Fatalf("unknown host: %s", w.Body.String())
	}
}

func TestHostTargetRefusedWithAutoDeployOrUnresolvedRequest(t *testing.T) {
	r := newDeployRig(t)
	if _, err := r.store.CreateFromGit("gitstack", &store.GitSource{URL: "https://example.invalid/x.git", Branch: "main", AutoDeploy: true}, "compose.pkl"); err == nil {
		w := r.post("/web/stacks/gitstack/host", url.Values{"host": {"h1"}})
		if !strings.Contains(w.Body.String(), "auto-deploy") {
			t.Fatalf("auto-deploy: %s", w.Body.String())
		}
	}
	if err := r.store.SetHost("web", "h1"); err != nil {
		t.Fatal(err)
	}
	w := r.post("/web/stacks/web/host/plan", nil)
	id := requestID(t, w.Body.String())
	r.post("/web/stacks/web/host/apply", url.Values{"request": {id}})
	// Dill says unknown: the stack is blocked, and cannot move.
	r.host.status = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: "unknown", Reason: "engine_lost"}}}
	r.do("GET", "/web/stacks/web/host/status?request="+id, r.session, nil)
	w = r.post("/web/stacks/web/host", url.Values{"host": {""}})
	if !strings.Contains(w.Body.String(), "not resolved") {
		t.Fatalf("unresolved: %s", w.Body.String())
	}
	w = r.post("/web/stacks/web/host/plan", nil)
	if !strings.Contains(w.Body.String(), "not resolved") && !strings.Contains(w.Body.String(), "no final answer") {
		t.Fatalf("plan while blocked: %s", w.Body.String())
	}
}

func TestHostRoutesAreOffWithoutHostDeploys(t *testing.T) {
	rig := newHostsRig(t, true)
	s := rig.session()
	if w := rig.do("POST", "/web/stacks/web/host/plan", s, nil); w.Code != 404 {
		t.Fatalf("plan: %d", w.Code)
	}
}

// A host stack's containers are on its host: the tab reads them there, links to
// the host's pages, and never asks this machine's Dill or engine.
func TestHostStackContainersComeFromItsHost(t *testing.T) {
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	r.host.existing = []*agentapi.Container{{Id: strings.Repeat("a", 64), Name: "web-app", Image: "nginx:1", State: "running", Status: "Up 1 hour", Stack: "web"}}
	r.local.Down = true // reading this machine's engine would fail
	w := r.do("GET", "/web/stacks/web/containers", r.session, nil)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "/hosts/h1/containers/"+strings.Repeat("a", 64)) || !strings.Contains(body, "/web/hosts/h1/containers/") || strings.Contains(body, `href="/containers/`) {
		t.Fatalf("containers: %d %s", w.Code, body)
	}
	// A host that cannot be read is unavailable, not empty.
	r.svc.Dir.(*deployDir).listed = nil
	w = r.do("GET", "/web/stacks/web/containers", r.session, nil)
	if !strings.Contains(w.Body.String(), "could not be read") {
		t.Fatalf("unreadable host: %s", w.Body.String())
	}
}

// A review that something else replaced is refused in plain words, and sends nothing.
func TestHostApplyOfAReplacedReviewSaysSo(t *testing.T) {
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	first := requestID(t, r.post("/web/stacks/web/host/plan", nil).Body.String())
	r.post("/web/stacks/web/host/plan", nil)
	w := r.post("/web/stacks/web/host/apply", url.Values{"request": {first}})
	if w.Code != 409 || r.host.applies != 0 || !strings.Contains(w.Body.String(), "The review changed") {
		t.Fatalf("%d applies=%d %s", w.Code, r.host.applies, w.Body.String())
	}
}

// Git auto-deploy is paused, so a host stack's page offers it disabled, with why.
func TestHostGitStackShowsAutoDeployDisabledWithItsReason(t *testing.T) {
	r := newDeployRig(t)
	r.handler.git = gitpkg.New()
	repo, _ := r.store.RepoDir("g")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.CreateFromGit("g", &store.GitSource{URL: "https://example.invalid/r.git", Branch: "main"}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	if err := r.store.SetHost("g", "h1"); err != nil {
		t.Fatal(err)
	}
	w := r.do("GET", "/stacks/g", r.session, nil)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, `name="git_auto_deploy"`) || !strings.Contains(body, "disabled aria-describedby=\"git-auto-deploy-host-reason\"") || !strings.Contains(body, "Git auto-deploy is paused; use a webhook or a schedule.") {
		t.Fatalf("%d %s", w.Code, body)
	}
}
