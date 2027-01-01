package hosttest

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"slices"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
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

// DeployHost is a host agent as far as deploying goes.
type DeployHost struct {
	agentapi.HostServiceClient
	// Kept are the containers a take-over left stopped, and KeptErr why they
	// cannot be listed.
	Kept    []*agentapi.KeptContainer
	KeptErr error
	// Held are what a plan says holds the stack's services.
	Held          []*agentapi.HeldContainer
	UploadRefusal error
	// rootless is a rootless Podman engine.
	Rootless bool
	PlanReqs []*agentapi.PlanRequest
	Existing []*agentapi.Container
	Answered *agentapi.RecordAnswer
	Uploads  int
	Applies  int
	Applied  *agentapi.ApplyRequest // the last request Apply was sent
	Verb     string
	// refusal, when set, is the host's answer to Plan.
	Refusal *agentapi.Refusal
	// unevaluable refuses a plan that carries a recipe, as the host does when it
	// cannot evaluate the project; a plan without one, by labels, is answered.
	Unevaluable bool
	// secrets answers SecretStatus.
	Secrets *agentapi.SecretStatusResponse
	// grants answers SecretRequirements.
	Grants []*agentapi.SecretGrant
	// folders are the folders a plan makes for the project's bind sources.
	Folders []string
	// outcome is what Apply reports, "succeeded" when empty.
	Outcome hostdeploy.Outcome
	// noResult ends Apply's stream without a result, as a host that is lost
	// part way does: the record is not final.
	NoResult bool
	// applyErr, when set, is Apply's error, as a connection lost with the
	// request perhaps sent.
	ApplyErr error
	// hang, when set, never answers Plan, as a host whose engine froze;
	// HangUpload never finishes an upload; HangDescribe accepts the connection
	// and never answers Describe.
	Hang, HangUpload, HangDescribe bool
	// OnPlan and OnApply, when set, run as the host is asked to plan and apply.
	OnPlan, OnApply func()
	// OnStarted, when set, runs once a job that Apply starts has its run.
	OnStarted func()
	// planErr, when set, is Plan's error, as gRPC returns an agent's.
	PlanErr error
	// answer, when it returns changes, is Plan's answer to that request.
	Answer func(*agentapi.DeployRequest) []*agentapi.PlannedChange
	// pulled is every pull the agent was asked for; PullLines is what one
	// reports, a clean pull when nil.
	Pulled    []*agentapi.PullImageRequest
	PullLines func(ref string) ([]string, error)
	// rollbackRefusal, when set, refuses a plan with rollback as unsupported,
	// with this detail.
	RollbackRefusal string
	// images and checks are what an up plan reports, and features what Describe
	// lists.
	Images   []*agentapi.PlannedImage
	Checks   *agentapi.PlanChecks
	Features []agentapi.Feature
	// readOnly is an agent without deploy access.
	ReadOnly bool
	// snapshots are the projects it kept.
	Snapshots []*agentapi.Snapshot
	// resources are Apply's per-resource results; ApplyRefusal refuses Apply.
	Resources []*agentapi.ResourceResult
	// Did are those of Apply's result, and Failed what the host kept of the
	// containers that failed; OutputErr, when set, is the error of asking for it,
	// and OutputReads how often it was asked.
	Did         []*agentapi.DeployStep
	Failed      []*agentapi.FailedOutput
	OutputErr   error
	OutputReads int
	// StatusErr is a host that cannot be asked about a request.
	StatusErr    error
	ApplyRefusal *agentapi.Refusal
	// volumes are the host's volumes; VolumesErr, when set, is the listing's error.
	Volumes    []*agentapi.Volume
	VolumesErr error
	// checked are the references asked about for a newer image.
	Checked []string
	// updateState, when set, answers every check for a newer image.
	UpdateState agentapi.UpdateState
	// newer are the later versions of the web service's tag.
	Newer []*agentapi.NewerTag
	// also are those of the asked earlier tags that are still listed, and moved
	// the references whose tag no longer has the digest that was checked.
	Also  []*agentapi.NewerTag
	Moved map[string]bool
	// checkErr is a host that cannot be asked for a newer image.
	CheckErr error
	// asked are the requests for later versions.
	Asked []*agentapi.CheckImageVersionsRequest
	// saved is the host's list of data snapshots, SavedErr the listing's error,
	// steps a plan's saved data and DataUnknown the services it reports as
	// unknown.
	Saved       []*agentapi.DataSnapshot
	SavedErr    error
	Steps       []*agentapi.PlannedSnapshot
	DataUnknown []*agentapi.UnknownData
	// engineImages are the image IDs the host lists; nil is a listing that fails.
	EngineImages []string
	// EngineTags are their names, by ID.
	EngineTags map[string][]string
	// removals are the expired snapshots a plan that asks for it deletes. In any
	// other they all wait, as Dill reports them.
	Removals []*agentapi.PlannedRemoval
	// commands are a plan's.
	Commands *agentapi.PlanCommands
	// reason, detail and ResultChecks are what Apply's result says of its
	// outcome.
	Reason, Detail string
	ResultChecks   []*agentapi.PlanCheck
	// NotNow are the services that result says said not now.
	NotNow []*agentapi.NotNow
	// Hooks are every plan's.
	Hooks []*agentapi.PlannedHook
	// Jobs is the host's list of jobs, Runs their runs and Log what ReadJobLog
	// answers; a nil Log is no log. JobsRefusal and JobsErr answer every call
	// about jobs, and Stopped is every stop asked for.
	Jobs *agentapi.Jobs
	Runs []*agentapi.JobRun
	// Now, when set, is the host's clock, which says when a started run was asked
	// for.
	Now func() time.Time
	// PlanRuns are the runs a plan says it is in the way of, and JobCalls how
	// often the list of jobs was asked for.
	PlanRuns []*agentapi.PlannedRun
	// PlanJobs are the jobs a plan says it changes.
	PlanJobs []*agentapi.PlannedJob
	// PlanSaveSchedules are the save schedules a plan says it changes.
	PlanSaveSchedules []*agentapi.PlannedSaveSchedule
	JobCalls          atomic.Int32
	Log               *agentapi.JobLog
	JobsRefusal       *agentapi.Refusal
	JobsErr           error
	Stopped           []*agentapi.StopJobRunRequest
}

func (d *DeployHost) plannedRemovals(asked bool) []*agentapi.PlannedRemoval {
	if asked {
		return d.Removals
	}
	var out []*agentapi.PlannedRemoval
	for _, r := range d.Removals {
		out = append(out, &agentapi.PlannedRemoval{Service: r.GetService(), Waiting: r.GetWaiting() + uint32(len(r.GetSnapshots())), Why: r.GetWhy()})
	}
	return out
}

func (d *DeployHost) ListImages(context.Context, *agentapi.ListImagesRequest, ...grpc.CallOption) (*agentapi.ListImagesResponse, error) {
	if d.EngineImages == nil {
		return nil, errors.New("the images could not be listed")
	}
	out := &agentapi.ListImagesResponse{}
	for _, id := range d.EngineImages {
		out.Images = append(out.Images, &agentapi.Image{Id: id, Tags: d.EngineTags[id]})
	}
	return out, nil
}

func (d *DeployHost) ListDataSnapshots(context.Context, *agentapi.ListDataSnapshotsRequest, ...grpc.CallOption) (*agentapi.ListDataSnapshotsResponse, error) {
	if d.SavedErr != nil {
		return nil, d.SavedErr
	}
	return &agentapi.ListDataSnapshotsResponse{Answer: &agentapi.ListDataSnapshotsResponse_Snapshots{Snapshots: &agentapi.DataSnapshots{Items: d.Saved}}}, nil
}

func (d *DeployHost) KeptContainers(context.Context, *agentapi.KeptContainersRequest, ...grpc.CallOption) (*agentapi.KeptContainersResponse, error) {
	if d.KeptErr != nil {
		return nil, d.KeptErr
	}
	return &agentapi.KeptContainersResponse{Answer: &agentapi.KeptContainersResponse_Kept{Kept: &agentapi.KeptContainers{Items: d.Kept}}}, nil
}

func (d *DeployHost) RemoveKeptContainers(_ context.Context, in *agentapi.RemoveKeptContainersRequest, _ ...grpc.CallOption) (*agentapi.RemoveKeptContainersResponse, error) {
	out := &agentapi.RemoveKeptContainersResponse{}
	d.Kept = slices.DeleteFunc(d.Kept, func(k *agentapi.KeptContainer) bool {
		if !slices.Contains(in.GetIds(), k.GetId()) {
			return false
		}
		out.Removed = append(out.Removed, k.GetName())
		return true
	})
	return out, nil
}

func (d *DeployHost) ListResources(context.Context, *agentapi.ListResourcesRequest, ...grpc.CallOption) (*agentapi.ListResourcesResponse, error) {
	if d.VolumesErr != nil {
		return nil, d.VolumesErr
	}
	return &agentapi.ListResourcesResponse{Volumes: &agentapi.Volumes{Items: d.Volumes}}, nil
}

func (d *DeployHost) Describe(ctx context.Context, _ *agentapi.DescribeRequest, _ ...grpc.CallOption) (*agentapi.DescribeResponse, error) {
	if d.HangDescribe {
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	engine := &agentapi.EngineInfo{Id: "docker:one"}
	if d.Rootless {
		engine.Kind, engine.Rootless = agentapi.EngineKind_ENGINE_KIND_PODMAN, true
	}
	if d.ReadOnly {
		return &agentapi.DescribeResponse{Engine: engine, Access: agentapi.Access_ACCESS_READ_ONLY}, nil
	}
	return &agentapi.DescribeResponse{Engine: engine, Access: agentapi.Access_ACCESS_DEPLOY, Features: d.Features, Deploy: &agentapi.DeployInfo{}}, nil
}

func (d *DeployHost) ListContainers(context.Context, *agentapi.ListContainersRequest, ...grpc.CallOption) (*agentapi.ListContainersResponse, error) {
	return &agentapi.ListContainersResponse{Containers: d.Existing}, nil
}

func (d *DeployHost) UploadProject(ctx context.Context, _ ...grpc.CallOption) (grpc.ClientStreamingClient[agentapi.UploadProjectRequest, agentapi.UploadProjectResponse], error) {
	d.Uploads++
	if d.HangUpload {
		return fakeUp{hang: ctx}, nil
	}
	return fakeUp{sum: new([]byte), refuse: d.UploadRefusal}, nil
}

func (d *DeployHost) Plan(ctx context.Context, in *agentapi.PlanRequest, _ ...grpc.CallOption) (*agentapi.PlanResponse, error) {
	d.PlanReqs = append(d.PlanReqs, in)
	if d.OnPlan != nil {
		d.OnPlan()
	}
	if d.Hang {
		// As gRPC answers a call whose deadline passed while the host said nothing.
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	if d.PlanErr != nil {
		return nil, d.PlanErr
	}
	if d.Refusal != nil {
		return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: d.Refusal}}, nil
	}
	if in.GetRequest().GetRollback() && d.RollbackRefusal != "" {
		return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: &agentapi.Refusal{Reason: "unsupported", Detail: d.RollbackRefusal}}}, nil
	}
	if d.Unevaluable && in.GetRequest().GetRecipe() != nil {
		return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: &agentapi.Refusal{Reason: "evaluation_failed"}}}, nil
	}
	verb := d.Verb
	if verb == "" {
		verb = "create"
	}
	changes := []*agentapi.PlannedChange{{Verb: verb, Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app"}}}
	for _, f := range d.Folders {
		changes = append(changes, &agentapi.PlannedChange{Verb: "create", Resource: &agentapi.DeployResource{Kind: "folder", Name: f, Service: "web"}})
	}
	if d.Answer != nil {
		if set := d.Answer(in.GetRequest()); set != nil {
			changes = set
		}
	}
	plan := &agentapi.DeployPlan{Digest: "d", Changes: changes, Snapshots: d.Steps, DataUnknown: d.DataUnknown, Removals: d.plannedRemovals(in.GetRequest().GetRemoveSnapshots()), Commands: d.Commands, Held: d.Held, Runs: d.PlanRuns, Jobs: d.PlanJobs, SaveSchedules: d.PlanSaveSchedules, Hooks: d.Hooks}
	if action := in.GetRequest().GetAction(); action == agentapi.DeployAction_DEPLOY_ACTION_UP || action == agentapi.DeployAction_DEPLOY_ACTION_UNSPECIFIED {
		plan.Checks = d.Checks
		plan.Images = &agentapi.PlanImages{Items: d.Images}
	}
	if a := in.GetRequest().GetAction(); a == agentapi.DeployAction_DEPLOY_ACTION_JOB || a == agentapi.DeployAction_DEPLOY_ACTION_JOB_START {
		plan.Checks = d.Checks
	}
	return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Plan{Plan: plan}}, nil
}

func (d *DeployHost) Apply(_ context.Context, in *agentapi.ApplyRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[agentapi.ApplyResponse], error) {
	d.Applies++
	d.Applied = in
	if d.OnApply != nil {
		d.OnApply()
	}
	if d.ApplyErr != nil {
		return nil, d.ApplyErr
	}
	outcome := d.Outcome
	if outcome == "" {
		outcome = "succeeded"
	}
	if req := in.GetRequest(); req.GetAction() == agentapi.DeployAction_DEPLOY_ACTION_JOB_START && outcome == "succeeded" && !d.NoResult && d.ApplyRefusal == nil {
		d.started(in)
		if d.OnStarted != nil {
			d.OnStarted()
		}
	}
	msgs := []*agentapi.ApplyResponse{
		{Part: &agentapi.ApplyResponse_Event{Event: &agentapi.DeployEvent{Seq: 1, Kind: "resource_started", Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app"}, Verb: "create"}}},
		{Part: &agentapi.ApplyResponse_Result{Result: &agentapi.DeployResult{Outcome: string(outcome), Reason: d.Reason, Detail: d.Detail, Checks: d.ResultChecks, Resources: d.Resources, Steps: d.Did, NotNow: d.NotNow}}},
	}
	if d.NoResult {
		msgs = msgs[:1]
	}
	if d.ApplyRefusal != nil {
		msgs = []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Refusal{Refusal: d.ApplyRefusal}}}
	}
	return &fakeApply{msgs: msgs}, nil
}

func (d *DeployHost) ListSnapshots(context.Context, *agentapi.ListSnapshotsRequest, ...grpc.CallOption) (*agentapi.ListSnapshotsResponse, error) {
	return &agentapi.ListSnapshotsResponse{Snapshots: d.Snapshots}, nil
}

func (d *DeployHost) SecretStatus(context.Context, *agentapi.SecretStatusRequest, ...grpc.CallOption) (*agentapi.SecretStatusResponse, error) {
	return d.Secrets, nil
}

func (d *DeployHost) SecretRequirements(context.Context, *agentapi.SecretRequirementsRequest, ...grpc.CallOption) (*agentapi.SecretRequirementsResponse, error) {
	return &agentapi.SecretRequirementsResponse{Answer: &agentapi.SecretRequirementsResponse_Grants{Grants: &agentapi.SecretGrants{Items: d.Grants}}}, nil
}

func (d *DeployHost) Status(context.Context, *agentapi.StatusRequest, ...grpc.CallOption) (*agentapi.StatusResponse, error) {
	return &agentapi.StatusResponse{Answer: d.Answered}, d.StatusErr
}

type DeployDir struct {
	Host   *DeployHost
	Listed []hosts.Host
}

// List is a copy, as a directory's is.
func (d *DeployDir) List() []hosts.Host { return slices.Clone(d.Listed) }

func (d *DeployDir) Get(id string) (hosts.Host, bool) {
	for _, h := range d.Listed {
		if h.ID == id {
			return h, true
		}
	}
	return hosts.Host{}, false
}

func (d *DeployDir) Client(id string) (agentapi.HostServiceClient, error) {
	if _, ok := d.Get(id); !ok {
		return nil, hosts.ErrNotFound
	}
	return d.Host, nil
}

type fakePull struct {
	grpc.ClientStream
	lines []string
	end   error
}

func (p *fakePull) Header() (metadata.MD, error) { return metadata.MD{}, nil }

func (p *fakePull) Recv() (*agentapi.PullImageResponse, error) {
	if len(p.lines) == 0 {
		if p.end != nil {
			return nil, p.end
		}
		return nil, io.EOF
	}
	line := p.lines[0]
	p.lines = p.lines[1:]
	return &agentapi.PullImageResponse{Progress: []byte(line + "\n")}, nil
}

func (d *DeployHost) PullImage(_ context.Context, in *agentapi.PullImageRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[agentapi.PullImageResponse], error) {
	d.Pulled = append(d.Pulled, proto.Clone(in).(*agentapi.PullImageRequest))
	lines, end := []string{`{"status":"Pulling from synthetic"}`, `{"status":"Pull complete","id":"0123456789ab"}`}, error(nil)
	if d.PullLines != nil {
		lines, end = d.PullLines(in.GetReference())
	}
	return &fakePull{lines: lines, end: end}, nil
}

func PullChange(ref, service string) *agentapi.PlannedChange {
	return &agentapi.PlannedChange{Verb: "pull", Resource: &agentapi.DeployResource{Kind: "image", Name: ref}, Services: []string{service}}
}

func Unchanged() *agentapi.PlannedChange {
	return &agentapi.PlannedChange{Verb: "none", Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app"}}
}

func NewImage() *agentapi.PlannedChange {
	return &agentapi.PlannedChange{Verb: "recreate", Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app", Service: "web"},
		Fields: []*agentapi.PlannedField{{Name: "image_id", Before: "111111111111", After: "222222222222"}}}
}

func PlannedImage(ref, service string) *agentapi.PlannedImage {
	return &agentapi.PlannedImage{Reference: ref, Pull: "missing", Services: []string{service}}
}

// FailedOutput answers what the containers that failed last wrote.
func (d *DeployHost) FailedOutput(context.Context, *agentapi.FailedOutputRequest, ...grpc.CallOption) (*agentapi.FailedOutputResponse, error) {
	d.OutputReads++
	return &agentapi.FailedOutputResponse{Outputs: d.Failed}, d.OutputErr
}

// FailedStep is the step of a container that ended with exitCode when it was
// to run.
func FailedStep(kind, resource, name string, exitCode int32) *agentapi.DeployStep {
	now := timestamppb.Now()
	return &agentapi.DeployStep{Kind: kind, Resource: &agentapi.DeployResource{Kind: resource, Name: name}, State: "failed", Start: now, End: now,
		Cause: "exited", ExitCode: &exitCode}
}

// Acknowledge answers that the unknown request has been inspected.
func (d *DeployHost) Acknowledge(context.Context, *agentapi.AcknowledgeRequest, ...grpc.CallOption) (*agentapi.AcknowledgeResponse, error) {
	return &agentapi.AcknowledgeResponse{Answer: &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{
		Outcome: string(hostdeploy.OutcomeUnknown), Acknowledged: true, Resources: d.Resources}}}}, nil
}

func (d *DeployHost) CheckImageUpdate(_ context.Context, r *agentapi.CheckImageUpdateRequest, _ ...grpc.CallOption) (*agentapi.CheckImageUpdateResponse, error) {
	d.Checked = append(d.Checked, r.GetService()+" "+r.GetReference())
	if d.CheckErr != nil {
		return nil, d.CheckErr
	}
	// What is asked just before a rule's update.
	if r.GetKnownDigest() != "" && !d.Moved[r.GetReference()] && d.Moved != nil {
		return &agentapi.CheckImageUpdateResponse{State: agentapi.UpdateState_UPDATE_STATE_UNCHANGED, Digest: r.GetKnownDigest(), ImageId: r.GetKnownImageId()}, nil
	}
	if d.UpdateState != 0 {
		return &agentapi.CheckImageUpdateResponse{State: d.UpdateState, Digest: "sha256:newer", ImageId: "sha256:run"}, nil
	}
	if r.GetService() == "db" {
		return &agentapi.CheckImageUpdateResponse{State: agentapi.UpdateState_UPDATE_STATE_CANNOT_TELL, Reason: agentapi.UpdateReason_UPDATE_REASON_LOGIN_REQUIRED}, nil
	}
	return &agentapi.CheckImageUpdateResponse{State: agentapi.UpdateState_UPDATE_STATE_AVAILABLE, Digest: "sha256:newer", ImageId: "sha256:run"}, nil
}

func (d *DeployHost) CheckImageVersions(_ context.Context, r *agentapi.CheckImageVersionsRequest, _ ...grpc.CallOption) (*agentapi.CheckImageVersionsResponse, error) {
	d.Asked = append(d.Asked, r)
	if d.Newer == nil || r.GetService() != "web" {
		return &agentapi.CheckImageVersionsResponse{State: agentapi.UpdateState_UPDATE_STATE_CURRENT}, nil
	}
	return &agentapi.CheckImageVersionsResponse{State: agentapi.UpdateState_UPDATE_STATE_AVAILABLE, Newer: d.Newer, Also: d.Also,
		Source: "https://github.com/acme/app.git"}, nil
}

// The images of the stack a deploying host runs, and a later version of the
// first.
const (
	WebImage   = "registry.example.com/team/web:1"
	DBImage    = "postgres:17"
	LaterImage = "registry.example.com/team/web:9.9"
)

// RunsTwoImages has the host plan a stack of WebImage and DBImage, which it
// pulls for a plan that pulls, and answers with after once they are.
func (d *DeployHost) RunsTwoImages(after *agentapi.PlannedChange) {
	d.Images = []*agentapi.PlannedImage{PlannedImage(WebImage, "web"), PlannedImage(DBImage, "db")}
	d.Answer = func(req *agentapi.DeployRequest) []*agentapi.PlannedChange {
		if req.GetPull() == agentapi.PullPolicy_PULL_POLICY_ALWAYS {
			return []*agentapi.PlannedChange{Unchanged(), PullChange(WebImage, "web"), PullChange(DBImage, "db")}
		}
		return []*agentapi.PlannedChange{after}
	}
}

// OffersLater has the host report LaterImage as newer. It plans the stack as
// base until an image is pulled, and then as after.
func (d *DeployHost) OffersLater() (base, after *[]*agentapi.PlannedChange) {
	d.RunsTwoImages(Unchanged())
	d.Newer = []*agentapi.NewerTag{{Step: "minor", Tag: "9.9", Digest: "sha256:next"}}
	base, after = &[]*agentapi.PlannedChange{Unchanged()}, &[]*agentapi.PlannedChange{Unchanged(), Retagged("web")}
	d.Answer = func(req *agentapi.DeployRequest) []*agentapi.PlannedChange {
		if req.GetPull() == agentapi.PullPolicy_PULL_POLICY_NEVER {
			return *after
		}
		return *base
	}
	d.Existing = []*agentapi.Container{{Id: "web", Name: "web-web", Stack: "web", State: "running", Status: "Up 1 hour"}}
	return base, after
}

// Retagged is what a plan says of a service whose image has another tag.
func Retagged(service string, more ...string) *agentapi.PlannedChange {
	c := &agentapi.PlannedChange{Verb: "recreate", Resource: &agentapi.DeployResource{Kind: "container", Name: service + "-app", Service: service},
		Fields: []*agentapi.PlannedField{{Name: "config_hash", Before: "a", After: "b"}, {Name: "image", Before: WebImage, After: LaterImage}}}
	for _, name := range more {
		c.Fields = append(c.Fields, &agentapi.PlannedField{Name: name})
	}
	return c
}
