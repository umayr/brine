package web

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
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
)

type fakeUp struct {
	grpc.ClientStream
	// hang, when set, is the call's context: the upload never finishes, as on a
	// slow link, until it ends.
	hang context.Context
	// refuse, when set, is the agent's answer to the upload.
	refuse error
	// sum is the SHA-256 the upload ended with, reported back as its digest
	// as the agent does.
	sum *[]byte
}

func (u fakeUp) Send(m *agentapi.UploadProjectRequest) error {
	if end := m.GetEnd(); end != nil && u.sum != nil {
		*u.sum = end.GetSha256()
	}
	return nil
}
func (u fakeUp) CloseAndRecv() (*agentapi.UploadProjectResponse, error) {
	if u.hang != nil {
		<-u.hang.Done()
		return nil, status.FromContextError(u.hang.Err()).Err()
	}
	if u.refuse != nil {
		return nil, u.refuse
	}
	digest := "0123456789abcdef"
	if u.sum != nil && len(*u.sum) > 0 {
		digest = hex.EncodeToString(*u.sum)
	}
	return &agentapi.UploadProjectResponse{SnapshotId: "snap", Digest: digest}, nil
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
	agentVersion  string
	uploadRefusal error
	// rootless is a rootless Podman engine.
	rootless bool
	actions  []string // what Describe lists; "up" only when empty
	planReqs []*agentapi.PlanRequest
	existing []*agentapi.Container
	status   *agentapi.RecordAnswer
	uploads  int
	applies  int
	applied  *agentapi.ApplyRequest // the last request Apply was sent
	verb     string
	// refusal, when set, is the host's answer to Plan.
	refusal *agentapi.Refusal
	// unevaluable refuses a plan that carries a recipe, as the host does when it
	// cannot evaluate the project; a plan without one, by labels, is answered.
	unevaluable bool
	// secrets answers SecretStatus.
	secrets *agentapi.SecretStatusResponse
	// grants answers SecretRequirements.
	grants []*agentapi.SecretGrant
	// folders are the folders a plan makes for the project's bind sources.
	folders []string
	// outcome is what Apply reports, "succeeded" when empty.
	outcome hostdeploy.Outcome
	// noResult ends Apply's stream without a result, as a host that is lost
	// part way does: the record is not final.
	noResult bool
	// applyErr, when set, is Apply's error, as a connection lost with the
	// request perhaps sent.
	applyErr error
	// hang, when set, never answers Plan, as a host whose engine froze;
	// hangUpload never finishes an upload; hangDescribe accepts the connection
	// and never answers Describe.
	hang, hangUpload, hangDescribe bool
	// onPlan and onApply, when set, run as the host is asked to plan and apply.
	onPlan, onApply func()
	// planErr, when set, is Plan's error, as gRPC returns an agent's.
	planErr error
	// answer, when it returns changes, is Plan's answer to that request.
	answer func(*agentapi.DeployRequest) []*agentapi.PlannedChange
	// pulled is every pull the agent was asked for; pullLines is what one
	// reports, a clean pull when nil.
	pulled    []*agentapi.PullImageRequest
	pullLines func(ref string) ([]string, error)
	// rollbackRefusal, when set, refuses a plan with rollback as unsupported,
	// with this detail.
	rollbackRefusal string
	// images and checks are what an up plan reports. noImages is an agent that
	// reports no image list; features are those it lists.
	images   []*agentapi.PlannedImage
	checks   *agentapi.PlanChecks
	noImages bool
	// pinned says the agent runs recorded images; snapshots are what it kept.
	pinned    bool
	snapshots []*agentapi.Snapshot
	features  []agentapi.Feature
	// resources are Apply's per-resource results; applyRefusal refuses Apply.
	resources    []*agentapi.ResourceResult
	applyRefusal *agentapi.Refusal
	// volumes are the host's volumes; volumesErr, when set, is the listing's error.
	volumes    []*agentapi.Volume
	volumesErr error
	// access answers CheckImageAccess by reference; an image not named is open.
	access  map[string]agentapi.ImageAccess
	checked []string
	// updateState, when set, answers every check for a newer image.
	updateState agentapi.UpdateState
	// newer are the later versions of the web service's tag.
	newer []*agentapi.NewerTag
	// also are those of the asked earlier tags that are still listed, and moved
	// the references whose tag no longer has the digest that was checked.
	// checksFile holds the update checks.
	also       []*agentapi.NewerTag
	moved      map[string]bool
	checksFile string
	// checkErr is a host that cannot be asked for a newer image.
	checkErr error
	// asked are the requests for later versions.
	asked []*agentapi.CheckImageVersionsRequest
	// saves and restoring say the agent reports snapshots and restore; saved is
	// its list of them, savedErr the listing's error, steps a plan's saved data
	// and dataUnknown the services it reports as unknown.
	saves, restoring bool
	saved            []*agentapi.DataSnapshot
	savedErr         error
	steps            []*agentapi.PlannedSnapshot
	dataUnknown      []*agentapi.UnknownData
	// engineImages are the image IDs the host lists; nil is a listing that fails.
	engineImages []string
	// removal says the agent deletes expired snapshots, and removals what a plan
	// that asks for it lists: without it they all wait, as Dill reports them.
	removal  bool
	removals []*agentapi.PlannedRemoval
	// commands are a plan's; nil is an agent that does not report them.
	commands *agentapi.PlanCommands
	// deletes says the agent can delete a stack's volumes.
	deletes bool
	// reason, detail and resultChecks are what Apply's result says of its
	// outcome.
	reason, detail string
	resultChecks   []*agentapi.PlanCheck
}

func (d *deployHost) plannedRemovals(asked bool) []*agentapi.PlannedRemoval {
	if asked || !d.removal {
		return d.removals
	}
	var out []*agentapi.PlannedRemoval
	for _, r := range d.removals {
		out = append(out, &agentapi.PlannedRemoval{Service: r.GetService(), Waiting: r.GetWaiting() + uint32(len(r.GetSnapshots())), Why: r.GetWhy()})
	}
	return out
}

func (d *deployHost) ListImages(context.Context, *agentapi.ListImagesRequest, ...grpc.CallOption) (*agentapi.ListImagesResponse, error) {
	if d.engineImages == nil {
		return nil, errors.New("the images could not be listed")
	}
	out := &agentapi.ListImagesResponse{}
	for _, id := range d.engineImages {
		out.Images = append(out.Images, &agentapi.Image{Id: id})
	}
	return out, nil
}

func (d *deployHost) ListDataSnapshots(context.Context, *agentapi.ListDataSnapshotsRequest, ...grpc.CallOption) (*agentapi.ListDataSnapshotsResponse, error) {
	if d.savedErr != nil {
		return nil, d.savedErr
	}
	return &agentapi.ListDataSnapshotsResponse{Answer: &agentapi.ListDataSnapshotsResponse_Snapshots{Snapshots: &agentapi.DataSnapshots{Items: d.saved}}}, nil
}

func (d *deployHost) ListResources(context.Context, *agentapi.ListResourcesRequest, ...grpc.CallOption) (*agentapi.ListResourcesResponse, error) {
	if d.volumesErr != nil {
		return nil, d.volumesErr
	}
	return &agentapi.ListResourcesResponse{Volumes: &agentapi.Volumes{Items: d.volumes, StacksReported: true}}, nil
}

func (d *deployHost) CheckImageAccess(_ context.Context, r *agentapi.CheckImageAccessRequest, _ ...grpc.CallOption) (*agentapi.CheckImageAccessResponse, error) {
	d.checked = append(d.checked, r.GetReference())
	access, ok := d.access[r.GetReference()]
	if !ok {
		access = agentapi.ImageAccess_IMAGE_ACCESS_OPEN
	}
	return &agentapi.CheckImageAccessResponse{Access: access}, nil
}

func (d *deployHost) listed() []string {
	if len(d.actions) == 0 {
		return []string{"up"}
	}
	return d.actions
}

func (d *deployHost) Describe(ctx context.Context, _ *agentapi.DescribeRequest, _ ...grpc.CallOption) (*agentapi.DescribeResponse, error) {
	if d.hangDescribe {
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	engine := &agentapi.EngineInfo{Id: "docker:one"}
	if d.rootless {
		engine.Kind, engine.Rootless = agentapi.EngineKind_ENGINE_KIND_PODMAN, true
	}
	return &agentapi.DescribeResponse{Engine: engine, Features: d.features, AgentVersion: d.agentVersion,
		Deploy: &agentapi.DeployInfo{Api: hostdeploy.DeployAPI, Actions: d.listed(), PlanImages: !d.noImages, PinnedImages: d.pinned, Snapshots: d.saves, Restore: d.restoring, SnapshotRemoval: d.removal, DeleteVolumes: d.deletes}}, nil
}
func (d *deployHost) ListContainers(context.Context, *agentapi.ListContainersRequest, ...grpc.CallOption) (*agentapi.ListContainersResponse, error) {
	return &agentapi.ListContainersResponse{Containers: d.existing}, nil
}
func (d *deployHost) UploadProject(ctx context.Context, _ ...grpc.CallOption) (grpc.ClientStreamingClient[agentapi.UploadProjectRequest, agentapi.UploadProjectResponse], error) {
	d.uploads++
	if d.hangUpload {
		return fakeUp{hang: ctx}, nil
	}
	return fakeUp{sum: new([]byte), refuse: d.uploadRefusal}, nil
}
func (d *deployHost) Plan(ctx context.Context, in *agentapi.PlanRequest, _ ...grpc.CallOption) (*agentapi.PlanResponse, error) {
	d.planReqs = append(d.planReqs, in)
	if d.onPlan != nil {
		d.onPlan()
	}
	if d.hang {
		// As gRPC answers a call whose deadline passed while the host said nothing.
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	if d.planErr != nil {
		return nil, d.planErr
	}
	if d.refusal != nil {
		return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: d.refusal}}, nil
	}
	if in.GetRequest().GetRollback() && d.rollbackRefusal != "" {
		return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: &agentapi.Refusal{Reason: "unsupported", Detail: d.rollbackRefusal}}}, nil
	}
	if d.unevaluable && in.GetRequest().GetRecipe() != nil {
		return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: &agentapi.Refusal{Reason: "evaluation_failed"}}}, nil
	}
	verb := d.verb
	if verb == "" {
		verb = "create"
	}
	changes := []*agentapi.PlannedChange{{Verb: verb, Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app"}}}
	for _, f := range d.folders {
		changes = append(changes, &agentapi.PlannedChange{Verb: "create", Resource: &agentapi.DeployResource{Kind: "folder", Name: f, Service: "web"}})
	}
	if d.answer != nil {
		if set := d.answer(in.GetRequest()); set != nil {
			changes = set
		}
	}
	plan := &agentapi.DeployPlan{Digest: "d", Changes: changes, Snapshots: d.steps, DataUnknown: d.dataUnknown, Removals: d.plannedRemovals(in.GetRequest().GetRemoveSnapshots()), Commands: d.commands}
	if action := in.GetRequest().GetAction(); action == agentapi.DeployAction_DEPLOY_ACTION_UP || action == agentapi.DeployAction_DEPLOY_ACTION_UNSPECIFIED {
		plan.Checks = d.checks
		if !d.noImages {
			plan.Images = &agentapi.PlanImages{Items: d.images}
		}
	}
	if in.GetRequest().GetAction() == agentapi.DeployAction_DEPLOY_ACTION_JOB {
		plan.Checks = d.checks
	}
	return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Plan{Plan: plan}}, nil
}
func (d *deployHost) Apply(_ context.Context, in *agentapi.ApplyRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[agentapi.ApplyResponse], error) {
	d.applies++
	d.applied = in
	if d.onApply != nil {
		d.onApply()
	}
	if d.applyErr != nil {
		return nil, d.applyErr
	}
	outcome := d.outcome
	if outcome == "" {
		outcome = "succeeded"
	}
	msgs := []*agentapi.ApplyResponse{
		{Part: &agentapi.ApplyResponse_Event{Event: &agentapi.DeployEvent{Seq: 1, Kind: "resource_started", Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app"}, Verb: "create"}}},
		{Part: &agentapi.ApplyResponse_Result{Result: &agentapi.DeployResult{Outcome: string(outcome), Reason: d.reason, Detail: d.detail, Checks: d.resultChecks, Resources: d.resources}}},
	}
	if d.noResult {
		msgs = msgs[:1]
	}
	if d.applyRefusal != nil {
		msgs = []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Refusal{Refusal: d.applyRefusal}}}
	}
	return &fakeApply{msgs: msgs}, nil
}
func (d *deployHost) ListSnapshots(context.Context, *agentapi.ListSnapshotsRequest, ...grpc.CallOption) (*agentapi.ListSnapshotsResponse, error) {
	return &agentapi.ListSnapshotsResponse{Snapshots: d.snapshots}, nil
}
func (d *deployHost) SecretStatus(context.Context, *agentapi.SecretStatusRequest, ...grpc.CallOption) (*agentapi.SecretStatusResponse, error) {
	return d.secrets, nil
}
func (d *deployHost) SecretRequirements(context.Context, *agentapi.SecretRequirementsRequest, ...grpc.CallOption) (*agentapi.SecretRequirementsResponse, error) {
	return &agentapi.SecretRequirementsResponse{Answer: &agentapi.SecretRequirementsResponse_Grants{Grants: &agentapi.SecretGrants{Items: d.grants}}}, nil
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

// enableDeploys has h deploy through svc, with what h has now: its stacks, Git,
// agent and paired hosts, and Brine's own agent when local is set.
func enableDeploys(t testing.TB, h *Handler, svc *hostdeploy.Service, local bool, with ...func(*deploys.Deps)) {
	t.Helper()
	d := deploys.Deps{Stacks: h.store, Requests: svc, Hosts: &deploys.Hosts{}, Git: h.git, Repos: h.repos, Engine: h.engine, Timeout: h.deployTimeout}
	if h.agent != nil {
		d.Dill = h.agent.Dill()
	}
	if h.hosts != nil {
		d.Hosts.Paired = h.hosts.dir
	}
	if local {
		d.Hosts.Local = struct{ agentapi.HostServiceClient }{}
	}
	if d.Stacks == nil {
		d.Stacks, _ = store.NewFSStore(t.TempDir())
	}
	for _, set := range with {
		set(&d)
	}
	s, err := deploys.New(d)
	if err != nil {
		t.Fatal(err)
	}
	h.EnableDeploys(s)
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
	rig.handler.git = gitpkg.New()
	rig.handler.agent = agent.NewLocalAgent(local, nil)
	rig.handler.EnableHosts(dir, rig.lab.Manager())
	svc := hostdeploy.New(dir, hostdeploy.NewStore(t.TempDir()), nil)
	enableDeploys(t, rig.handler, svc, false)
	return &deployRig{hostsRig: rig, store: st, dir: dir, host: host, local: local, session: rig.session(), svc: svc}
}

// remake makes the rig's deploys again, once the test changed what the handler
// has.
func (r *deployRig) remake(t *testing.T, with ...func(*deploys.Deps)) {
	t.Helper()
	enableDeploys(t, r.handler, r.svc, r.handler.deploys.LocalRuns(), with...)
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
	if w.Code != 200 || w.Header().Get("X-Brine-Host-Apply") != "sent" || body != "Creating container web-app\n" {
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
	for _, path := range []string{"plan", "apply", "update-pull", "cancel", "acknowledge", "fence", "discard"} {
		if w := r.do("POST", "/web/stacks/web/host/"+path, hostsBearer(), url.Values{"action": {"down"}}); w.Code != 403 {
			t.Errorf("%s with a token: %d", path, w.Code)
		}
		if w := r.do("POST", "/web/stacks/web/host/"+path, nil, url.Values{"action": {"down"}}); w.Code != 401 && w.Code != 302 && w.Code != 403 {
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
	if !strings.Contains(w.Body.String(), "containers on synthetic") {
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

// Git auto-deploy runs for host stacks too, so it does not hold a stack on this
// machine; an unresolved request does.
func TestHostTargetKeepsAutoDeployAndRefusesAnUnresolvedRequest(t *testing.T) {
	r := newDeployRig(t)
	repo, _ := r.store.RepoDir("gitstack")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.CreateFromGit("gitstack", &store.GitSource{URL: "https://example.invalid/x.git", Branch: "main", AutoDeploy: true}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	if w := r.post("/web/stacks/gitstack/host", url.Values{"host": {"h1"}}); !strings.Contains(w.Body.String(), "Target changed") {
		t.Fatalf("auto-deploy: %s", w.Body.String())
	}
	if st, _ := r.store.Get("gitstack"); st.Host != "h1" || !st.Git.AutoDeploy {
		t.Fatalf("moved: %+v", st)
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

// A host stack's page offers Git auto-deploy, says where it deploys, and says it
// is on once it is.
func TestHostGitStackOffersAutoDeploy(t *testing.T) {
	r := newDeployRig(t)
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
	if w.Code != 200 || !strings.Contains(body, `name="git_auto_deploy"`) || strings.Contains(body, "git-auto-deploy-host-reason") || !strings.Contains(body, "Auto-deploy new commits") || !strings.Contains(body, "deploys each new commit once to") || strings.Contains(body, "auto-deploy on") {
		t.Fatalf("%d %s", w.Code, body)
	}
	st, _ := r.store.Get("g")
	src := *st.Git
	src.AutoDeploy = true
	if err := r.store.UpdateGitSource("g", &src); err != nil {
		t.Fatal(err)
	}
	if body = r.do("GET", "/stacks/g", r.session, nil).Body.String(); !strings.Contains(body, "auto-deploy on") || strings.Contains(body, "auto-deploy paused") || !strings.Contains(body, ">Poll interval<") {
		t.Fatalf("on: %s", body)
	}
}

// Without an agent to deploy through, a local stack's page keeps auto-deploy
// paused and says so.
func TestLocalGitStackShowsAutoDeployPausedWithoutBrinesOwnAgent(t *testing.T) {
	r := newDeployRig(t)
	repo, _ := r.store.RepoDir("g")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.CreateFromGit("g", &store.GitSource{URL: "https://example.invalid/r.git", Branch: "main", AutoDeploy: true}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	body := r.do("GET", "/stacks/g", r.session, nil).Body.String()
	if !strings.Contains(body, "auto-deploy paused") || strings.Contains(body, "auto-deploy on") || !strings.Contains(body, "Saved interval (polling paused)") || !strings.Contains(body, "Save auto-deploy preference (paused; deploy manually)") {
		t.Fatalf("%s", body)
	}
	if body = r.do("GET", "/web/stacks", r.session, nil).Body.String(); !strings.Contains(body, ">auto-deploy paused<") {
		t.Fatalf("inventory: %s", body)
	}
}

// Stop and down are planned on the host's own list of actions, reviewed like a
// deploy, and applied once.
func TestHostStackStopAndDownAreOfferedPlannedAndApplied(t *testing.T) {
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	page := func() string { return r.do("GET", "/stacks/web", r.session, nil).Body.String() }
	if body := page(); strings.Contains(body, `id="host-stop-button"`) || strings.Contains(body, `id="host-down-button"`) {
		t.Fatal("stop or down offered although the host lists only up")
	}
	if w := r.post("/web/stacks/web/host/plan", url.Values{"action": {"stop"}}); w.Code != 200 || !strings.Contains(w.Body.String(), "does not offer that") || len(r.host.planReqs) != 0 {
		t.Fatalf("stop on a host that lists only up: %d %s", w.Code, w.Body.String())
	}
	r.host.actions = []string{"up", "stop", "down"}
	body := page()
	if !strings.Contains(body, `id="host-stop-button"`) || !strings.Contains(body, `id="host-down-button"`) {
		t.Fatalf("stop and down missing although listed: %s", body)
	}
	w := r.post("/web/stacks/web/host/plan", url.Values{"action": {"down"}})
	review := w.Body.String()
	if w.Code != 200 || !strings.Contains(review, ">Down</h2>") || !strings.Contains(review, "Down on edge") || strings.Contains(review, `name="take_over"`) {
		t.Fatalf("down review: %d %s", w.Code, review)
	}
	if !strings.Contains(review, "Not deployed by Brine") || strings.Contains(review, `name="take_over"`) {
		t.Fatalf("a down of a stack Brine never deployed must say so and ask nothing: %s", review)
	}
	if got := r.host.planReqs[len(r.host.planReqs)-1].GetRequest().GetAction(); got != agentapi.DeployAction_DEPLOY_ACTION_DOWN {
		t.Fatalf("action sent: %v", got)
	}
	id := requestID(t, review)
	w = r.post("/web/stacks/web/host/apply", url.Values{"request": {id}})
	if w.Code != 200 || r.host.applies != 1 {
		t.Fatalf("apply: %d applies=%d %s", w.Code, r.host.applies, w.Body.String())
	}
	if w = r.post("/web/stacks/web/host/apply", url.Values{"request": {id}}); w.Code != 409 || r.host.applies != 1 {
		t.Fatalf("second apply: %d applies=%d", w.Code, r.host.applies)
	}
	if w = r.post("/web/stacks/web/host/plan", url.Values{"action": {"rm"}}); !strings.Contains(w.Body.String(), "not available") {
		t.Fatalf("an action nobody offers: %s", w.Body.String())
	}
}

// A network Dill kept on purpose is shown as kept, not as a failure.
func TestKeptResourceIsNotShownAsFailed(t *testing.T) {
	r := newDeployRig(t)
	rec := &hostdeploy.Record{Version: 1, RequestID: strings.Repeat("a", 32), Stack: "web", Host: "h1", State: hostdeploy.StateRecorded, Outcome: "succeeded", Action: "down"}
	res, _ := protojson.Marshal(&agentapi.DeployResult{Outcome: "succeeded", Resources: []*agentapi.ResourceResult{
		{Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app"}, Verb: "remove", State: "done"},
		{Resource: &agentapi.DeployResource{Kind: "network", Name: "web"}, Verb: "remove", State: "kept"},
	}})
	rec.Result = res
	v := r.handler.recordView(rec, nil, "")
	if len(v.Resources) != 2 || v.Resources[1].State != "kept" || v.Label != "Succeeded" || v.Action != "Down" {
		t.Fatalf("%+v", v)
	}
	w := httptest.NewRecorder()
	r.handler.renderPartial(w, httptest.NewRequest("GET", "/", nil), "host-record", v)
	if !strings.Contains(w.Body.String(), "Left in place on purpose, not a failure") {
		t.Fatalf("%s", w.Body.String())
	}
}

// A stop or down planned or applied from a browser session without its CSRF
// token is refused before the host hears of it.
func TestHostStopAndDownNeedTheCSRFToken(t *testing.T) {
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	r.host.actions = []string{"up", "stop", "down"}
	noToken := map[string]string{"Cookie": r.session["Cookie"]}
	for _, action := range []string{"stop", "down"} {
		if w := r.do("POST", "/web/stacks/web/host/plan", noToken, url.Values{"action": {action}}); w.Code != 403 {
			t.Errorf("%s without a CSRF token: %d", action, w.Code)
		}
	}
	if w := r.do("POST", "/web/stacks/web/host/apply", noToken, url.Values{"request": {strings.Repeat("a", 32)}}); w.Code != 403 {
		t.Errorf("apply without a CSRF token: %d", w.Code)
	}
	if len(r.host.planReqs) != 0 || r.host.applies != 0 {
		t.Fatalf("the host was reached: plans=%d applies=%d", len(r.host.planReqs), r.host.applies)
	}
}

// A bound config that is not in the project would become an empty folder on
// the host, which the engine then cannot mount as a file: the review says so
// before anything is applied, and leaves a folder for data alone.
func TestHostReviewWarnsOfAFolderNamedLikeAFile(t *testing.T) {
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	r.host.folders = []string{"nginx.conf", "data"}
	body := r.post("/web/stacks/web/host/plan", nil).Body.String()
	if !strings.Contains(body, "data-host-file-folders") || !strings.Contains(body, "nginx.conf</span>, so the host would make an empty folder") {
		t.Fatalf("no warning: %s", body)
	}
	if i := strings.Index(body, "data-host-file-folders"); strings.Contains(body[i:i+700], "<span class=\"stack-mono\">data</span>") {
		t.Fatalf("a folder for data was named: %s", body[i:i+700])
	}
	r.host.folders = []string{"data"}
	if body := r.post("/web/stacks/web/host/plan", nil).Body.String(); strings.Contains(body, "data-host-file-folders") {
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
		set        func(*deployHost)
	}{
		{"host never answers", "The host didn&#39;t answer in time", func(d *deployHost) { d.hang = true }},
		{"host never describes itself", "The host didn&#39;t answer in time", func(d *deployHost) { d.hangDescribe = true }},
		{"upload never finishes", "The upload to the host didn&#39;t finish in time", func(d *deployHost) { d.hangUpload = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDeployRig(t)
			if w := r.post("/web/stacks/web/host", url.Values{"host": {"h1"}}); w.Code != 200 {
				t.Fatalf("set target: %d %s", w.Code, w.Body.String())
			}
			tc.set(r.host)
			start := time.Now()
			w := r.post("/web/stacks/web/host/plan", nil)
			body := w.Body.String()
			if time.Since(start) > 5*time.Second {
				t.Fatalf("the plan took %s", time.Since(start))
			}
			if !strings.Contains(body, tc.want) || !strings.Contains(body, "Nothing was planned; try again.") || strings.Contains(body, "data-request=") || strings.Contains(body, "Apply to") {
				t.Fatalf("plan: %d %s", w.Code, body)
			}
			r.host.hang, r.host.hangUpload, r.host.hangDescribe = false, false, false
			if w := r.post("/web/stacks/web/host/plan", nil); !strings.Contains(w.Body.String(), "Apply to edge") {
				t.Fatalf("next plan: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

// A refused host says why where a plan or an action would say it is not
// connected, and that nothing was sent.
func TestARefusedHostIsNamedNotCalledDisconnected(t *testing.T) {
	h := &Handler{}
	n := h.hostMessage(&hosts.RefusedError{Reason: "Agent runs v0.9.0; upgrade the agent."})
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
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	dir := t.TempDir()
	r.svc.Store = hostdeploy.NewStore(dir)
	r.post("/web/stacks/web/host/apply", url.Values{"request": {requestID(t, r.post("/web/stacks/web/host/plan", nil).Body.String())}})
	bad := strings.Repeat("f", 32) + ".json"
	if err := os.WriteFile(filepath.Join(dir, "web", bad), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	body := r.do("GET", "/web/stacks/web/host/history", r.session, nil).Body.String()
	if !strings.Contains(body, filepath.Join("web", bad)) || !strings.Contains(body, "Succeeded") || strings.Contains(body, "No request has been sent") {
		t.Fatal(body)
	}
	if w := r.post("/web/stacks/web/host/plan", nil); strings.Contains(w.Body.String(), "data-request=") || r.host.applies != 1 {
		t.Fatal(w.Body.String())
	}
}

// A stack of a revoked host is not shown with the host's ID as its name.
func TestStackOfARemovedHostDoesNotShowItsID(t *testing.T) {
	r := deployedRig(t)
	const gone = "6907e24abab09f84"
	if err := r.store.SetHost("web", gone); err != nil {
		t.Fatal(err)
	}
	page := r.do("GET", "/stacks/web", r.session, nil).Body.String()
	for _, want := range []string{`<span>Target</span> <b>its removed host</b>`, "<span>has been removed</span>", "Nothing is sent to its removed host"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// The target choices and request paths may carry the ID; no words do.
	for _, shown := range []string{"Target</span> <b>" + gone, "Deploys to " + gone, "on " + gone} {
		if strings.Contains(page, shown) {
			t.Errorf("page says %q", shown)
		}
	}
}

// The review names the engine by its kind. The engine's ID and the upload's
// digest are kept as reported, under IDs.
func TestReviewKeepsIDsOutOfTheFacts(t *testing.T) {
	r := newDeployRig(t)
	if err := r.store.SetHost("web", "h1"); err != nil {
		t.Fatal(err)
	}
	body := r.post("/web/stacks/web/host/plan", nil).Body.String()
	facts, ids, ok := strings.Cut(body, "data-host-ids")
	if !ok || !strings.Contains(facts, `<span class="ui-meta-l">Engine</span>docker<`) || strings.Contains(facts, "docker:one") || strings.Contains(facts, ">Upload<") {
		t.Fatalf("facts: %s", body)
	}
	if ids, _, _ = strings.Cut(ids, "</details>"); !strings.Contains(ids, "docker:one") || !strings.Contains(ids, ">Upload<") {
		t.Fatalf("ids: %s", ids)
	}
}

// The review shows the commands a plan reports, folded and as text, and says of
// an agent that reports none that it does not, never that there are none.
func TestHostReviewShowsCommands(t *testing.T) {
	r := newDeployRig(t)
	r.post("/web/stacks/web/host", url.Values{"host": {"h1"}})
	review := func() string {
		t.Helper()
		w := r.post("/web/stacks/web/host/plan", nil)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
		return w.Body.String()
	}
	if body := review(); !strings.Contains(body, "data-host-commands-unreported") || strings.Contains(body, "data-host-commands>") {
		t.Fatalf("an older agent: %s", body)
	}
	r.host.commands = &agentapi.PlanCommands{LeftOut: 3, Items: []*agentapi.PlannedCommand{
		{Job: "backup", Name: "command", Before: "sh -c old", After: "sh -c echo one\necho <two>", Cut: true},
		{Service: "db", Name: "save", After: "tar one"},
		{Service: "db", Name: "remove", After: "rm one"},
	}}
	body := review()
	for _, want := range []string{"job backup", "snapshot of service db", "save, remove", "sh -c old", "sh -c echo one\necho &lt;two&gt;",
		"only the start of the command", "3 more commands are not shown", `<details class="ui-diff-commands">`} {
		if !strings.Contains(body, want) {
			t.Fatalf("review lacks %q: %s", want, body)
		}
	}
	if strings.Contains(body, "data-host-commands-unreported") || strings.Count(body, "data-host-commands>") != 2 {
		t.Fatal(body)
	}
}
