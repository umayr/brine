package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// upStream answers an upload with the digest of what it was sent, as a host
// does.
type upStream struct {
	grpc.ClientStream
	sum hash.Hash
}

func (u upStream) Send(m *agentapi.UploadProjectRequest) error {
	u.sum.Write(m.GetChunk())
	return nil
}
func (u upStream) CloseAndRecv() (*agentapi.UploadProjectResponse, error) {
	return &agentapi.UploadProjectResponse{SnapshotId: "snap", Digest: hex.EncodeToString(u.sum.Sum(nil))}, nil
}

type applyStream struct {
	grpc.ClientStream
	msgs []*agentapi.ApplyResponse
	gate chan struct{}
}

func (a *applyStream) Recv() (*agentapi.ApplyResponse, error) {
	if a.gate != nil {
		<-a.gate
	}
	if len(a.msgs) == 0 {
		return nil, io.EOF
	}
	m := a.msgs[0]
	a.msgs = a.msgs[1:]
	return m, nil
}

// syntheticHost is a host agent as far as deploying goes.
type syntheticHost struct {
	agentapi.HostServiceClient
	existing []*agentapi.Container
	unlisted bool // the containers cannot be read
	verb     string
	stopVerb string // is the verb of a plan to stop, where set
	outcome  string // what Apply reports; "" ends the stream with no answer
	reason   string // of the outcome, as is detail
	detail   string
	applies  int
	plans    int
	// away is a host whose agent is not connected.
	away atomic.Bool
	// planned, when set, runs as a plan is asked for.
	planned func()
	// gate, when set, holds Apply's answer until it is closed.
	gate chan struct{}
	mu   sync.Mutex
	last *agentapi.DeployRequest
	// readOnly is a host without deploy access, and refused one that Brine does
	// not use, as an agent of another version.
	readOnly, refused bool
	// notReady is how often it says, once it has planned, that it is not ready.
	notReady int
	// busy is how many uploads it refuses, as it takes two at once.
	busy int
	// features are what Describe lists, pull is an image every plan pulls, and
	// logins are those the last Apply came with.
	features []agentapi.Feature
	pull     string
	logins   []*agentapi.RegistryCredentials
	// engine, when set, is the engine the host last reported.
	engine agentapi.EngineKind
	// unevaluable answers a plan of the project as Dill does when it cannot
	// evaluate it.
	unevaluable bool
	volumes     []*agentapi.Volume
	// checks are the plan's.
	checks *agentapi.PlanChecks
	// resources are what Apply's result says of each.
	resources []*agentapi.ResourceResult
	// steps are those of Apply's result, failed is what the host kept of the
	// containers that failed, and outputReads how often it was asked for that.
	steps       []*agentapi.DeployStep
	failed      []*agentapi.FailedOutput
	outputReads int
	// images are the plan's; without them the agent is one that reports none.
	images *agentapi.PlanImages
	// status is the outcome Status reports; "" has no record of the request.
	status string
	// declines are the stacks whose Apply is declined, with what the host says,
	// and asked what every Apply asked for.
	declines map[string]string
	asked    []*agentapi.DeployRequest
	// storage answers CheckStorage.
	storage *agentapi.CheckStorageResponse
	// runs are those a plan is in the way of, and jobs what the host lists.
	runs []*agentapi.PlannedRun
	jobs *agentapi.Jobs
	// stopRuns is all that any Apply agreed to stop.
	stopRuns []string
	// hooks are every plan's.
	hooks []*agentapi.PlannedHook
	// snapshots are the uploads the host kept.
	snapshots []*agentapi.Snapshot
	// saves are the data a plan would save.
	saves []*agentapi.PlannedSnapshot
	// noRollback, when set, refuses a plan with rollback as unsupported, with
	// this detail.
	noRollback string
}

func (h *syntheticHost) ListJobs(context.Context, *agentapi.ListJobsRequest, ...grpc.CallOption) (*agentapi.ListJobsResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	jobs := h.jobs
	if jobs == nil {
		jobs = &agentapi.Jobs{Known: true}
	}
	return &agentapi.ListJobsResponse{Answer: &agentapi.ListJobsResponse_Jobs{Jobs: jobs}}, nil
}

func (h *syntheticHost) FailedOutput(context.Context, *agentapi.FailedOutputRequest, ...grpc.CallOption) (*agentapi.FailedOutputResponse, error) {
	h.outputReads++
	return &agentapi.FailedOutputResponse{Outputs: h.failed}, nil
}

func (h *syntheticHost) CheckStorage(context.Context, *agentapi.CheckStorageRequest, ...grpc.CallOption) (*agentapi.CheckStorageResponse, error) {
	return h.storage, nil
}

func (h *syntheticHost) Status(context.Context, *agentapi.StatusRequest, ...grpc.CallOption) (*agentapi.StatusResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.status == "" {
		return &agentapi.StatusResponse{Answer: &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Refusal{Refusal: &agentapi.Refusal{Reason: "not_found"}}}}, nil
	}
	return &agentapi.StatusResponse{Answer: &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: h.status}}}}, nil
}

// settled is got, or what settling its sent deploy says.
func settled(t *testing.T, d *webhookDispatcher, tr webhooks.Trigger, id string, got webhooks.TriggerResult) webhooks.TriggerResult {
	t.Helper()
	if got.Status != webhooks.StatusSent {
		return got
	}
	got, ok := d.Settle(t.Context(), tr, webhooks.IncomingRequest{ID: id, Deploy: got.Deploy})
	if !ok {
		t.Fatal("not settled")
	}
	return got
}

// A deploy that outlasts the request's time limit, or whose answer was lost, is
// waited for and never recorded as unknown while the host says it runs.
func TestTriggeredDeployStillRunningIsNotUnknown(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	host.gate = make(chan struct{})
	host.outcome, host.status = "", "running"
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	got := d.Execute(ctx, tr, webhooks.IncomingRequest{ID: "slow", IdempotencyKey: "slow"})
	if got.Status != webhooks.StatusSent || got.Deploy == nil {
		t.Fatalf("%+v", got)
	}
	close(host.gate)
	done := make(chan webhooks.TriggerResult, 1)
	go func() {
		r, _ := d.Settle(t.Context(), tr, webhooks.IncomingRequest{ID: "slow", Deploy: got.Deploy})
		done <- r
	}()
	select {
	case r := <-done:
		t.Fatalf("settled while the host says it runs: %+v", r)
	case <-time.After(1500 * time.Millisecond):
	}
	if rows := lifecycleRows(t, s); len(rows) != 1 || rows[0].terminal != nil {
		t.Fatalf("operations: %+v", rows)
	}
	host.mu.Lock()
	host.status = "succeeded"
	host.mu.Unlock()
	select {
	case r := <-done:
		if r.Status != "completed" || r.Outcome != "success" || host.appliesNow() != 1 {
			t.Fatalf("%+v applies=%d", r, host.appliesNow())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("not settled")
	}
	if rows := lifecycleRows(t, s); len(rows) != 1 || rows[0].terminal == nil || rows[0].terminal.Outcome != "success" {
		t.Fatalf("operations: %+v", rows)
	}
}

func (h *syntheticHost) ListResources(context.Context, *agentapi.ListResourcesRequest, ...grpc.CallOption) (*agentapi.ListResourcesResponse, error) {
	return &agentapi.ListResourcesResponse{Volumes: &agentapi.Volumes{Items: h.volumes}}, nil
}

func (h *syntheticHost) ListDataSnapshots(context.Context, *agentapi.ListDataSnapshotsRequest, ...grpc.CallOption) (*agentapi.ListDataSnapshotsResponse, error) {
	return nil, errors.New("not listed")
}

func (h *syntheticHost) appliesNow() int { h.mu.Lock(); defer h.mu.Unlock(); return h.applies }

// ListJobRuns has none: a job start is answered with its state unknown.
func (h *syntheticHost) ListJobRuns(context.Context, *agentapi.ListJobRunsRequest, ...grpc.CallOption) (*agentapi.ListJobRunsResponse, error) {
	return &agentapi.ListJobRunsResponse{Answer: &agentapi.ListJobRunsResponse_Runs{Runs: &agentapi.JobRuns{}}}, nil
}

func (h *syntheticHost) Describe(context.Context, *agentapi.DescribeRequest, ...grpc.CallOption) (*agentapi.DescribeResponse, error) {
	d := &agentapi.DescribeResponse{Access: agentapi.Access_ACCESS_DEPLOY, Features: h.features, Engine: &agentapi.EngineInfo{Id: "docker:one"}, Deploy: &agentapi.DeployInfo{}}
	if h.readOnly {
		d.Access, d.Deploy = agentapi.Access_ACCESS_READ_ONLY, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.plans > 0 && h.notReady > 0 {
		h.notReady--
		d.Deploy = nil
	}
	return d, nil
}
func (h *syntheticHost) ListContainers(context.Context, *agentapi.ListContainersRequest, ...grpc.CallOption) (*agentapi.ListContainersResponse, error) {
	if h.unlisted {
		return nil, errors.New("not listed")
	}
	return &agentapi.ListContainersResponse{Containers: h.existing}, nil
}

func (h *syntheticHost) PullImage(ctx context.Context, in *agentapi.PullImageRequest, o ...grpc.CallOption) (grpc.ServerStreamingClient[agentapi.PullImageResponse], error) {
	return (&hosttest.DeployHost{}).PullImage(ctx, in, o...)
}

// ListSnapshots answers with no project copies, so none is removed.
func (h *syntheticHost) ListSnapshots(context.Context, *agentapi.ListSnapshotsRequest, ...grpc.CallOption) (*agentapi.ListSnapshotsResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return &agentapi.ListSnapshotsResponse{Snapshots: h.snapshots}, nil
}
func (h *syntheticHost) UploadProject(context.Context, ...grpc.CallOption) (grpc.ClientStreamingClient[agentapi.UploadProjectRequest, agentapi.UploadProjectResponse], error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.busy > 0 {
		h.busy--
		return nil, agentapi.NewError(agentapi.ReasonBusy, "two uploads are running")
	}
	return upStream{sum: sha256.New()}, nil
}
func (h *syntheticHost) Plan(_ context.Context, in *agentapi.PlanRequest, _ ...grpc.CallOption) (*agentapi.PlanResponse, error) {
	h.mu.Lock()
	h.plans++
	h.mu.Unlock()
	if h.planned != nil {
		h.planned()
	}
	if h.unevaluable && in.GetRequest().GetRecipe() != nil {
		return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: &agentapi.Refusal{Reason: "evaluation_failed"}}}, nil
	}
	if h.noRollback != "" && in.GetRequest().GetRollback() {
		return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: &agentapi.Refusal{Reason: "unsupported", Detail: h.noRollback}}}, nil
	}
	verb := h.verb
	if verb == "" {
		verb = "create"
	}
	if h.stopVerb != "" && in.GetRequest().GetAction() == agentapi.DeployAction_DEPLOY_ACTION_STOP {
		verb = h.stopVerb
	}
	plan := &agentapi.DeployPlan{Digest: "d", Runs: h.runs, Snapshots: h.saves, Images: h.images, Checks: h.checks, Hooks: h.hooks, Changes: []*agentapi.PlannedChange{
		{Verb: verb, Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app"}},
	}}
	if h.pull != "" {
		plan.Changes = append(plan.Changes, &agentapi.PlannedChange{Verb: "pull", Resource: &agentapi.DeployResource{Kind: "image", Name: h.pull}})
	}
	return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Plan{Plan: plan}}, nil
}
func (h *syntheticHost) Apply(_ context.Context, in *agentapi.ApplyRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[agentapi.ApplyResponse], error) {
	h.mu.Lock()
	h.last, h.logins = in.GetRequest(), in.GetLogins()
	h.stopRuns = append(h.stopRuns, in.GetStopRuns()...)
	h.applies++
	h.asked = append(h.asked, in.GetRequest())
	h.mu.Unlock()
	if why, ok := h.declines[in.GetRequest().GetStack()]; ok {
		return &applyStream{msgs: []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Result{Result: &agentapi.DeployResult{Outcome: "declined", Reason: "not_now", NotNow: []*agentapi.NotNow{{Service: "web", Job: "idle", Said: why}}}}}}}, nil
	}
	msgs := []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Event{Event: &agentapi.DeployEvent{Seq: 1, Kind: "resource_started"}}}}
	if h.outcome != "" {
		msgs = append(msgs, &agentapi.ApplyResponse{Part: &agentapi.ApplyResponse_Result{Result: &agentapi.DeployResult{Outcome: h.outcome, Reason: h.reason, Detail: h.detail, Resources: h.resources, Steps: h.steps}}})
	}
	return &applyStream{msgs: msgs, gate: h.gate}, nil
}

func (h *syntheticHost) Acknowledge(context.Context, *agentapi.AcknowledgeRequest, ...grpc.CallOption) (*agentapi.AcknowledgeResponse, error) {
	return &agentapi.AcknowledgeResponse{Answer: &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: "unknown", Acknowledged: true}}}}, nil
}

type syntheticDir struct{ host *syntheticHost }

func (d syntheticDir) List() []hosts.Host {
	return []hosts.Host{{ID: "h1", Name: "edge", Connected: true}}
}
func (d syntheticDir) Get(id string) (hosts.Host, bool) {
	if id == "h1" {
		h := hosts.Host{ID: "h1", Name: "edge", Connected: true}
		if d.host.engine != agentapi.EngineKind_ENGINE_KIND_UNSPECIFIED {
			h.Description = &agentapi.DescribeResponse{Engine: &agentapi.EngineInfo{Kind: d.host.engine, Id: "podman:one"}}
		}
		return h, true
	}
	return hosts.Host{}, false
}
func (d syntheticDir) Client(id string) (agentapi.HostServiceClient, error) {
	if id != "h1" {
		return nil, hosts.ErrNotFound
	}
	if d.host.away.Load() {
		return nil, hosts.ErrNotConnected
	}
	if d.host.refused {
		return nil, &hosts.RefusedError{Reason: "another version"}
	}
	return d.host, nil
}

func hostAutomationRig(t *testing.T) (*Server, *webhookDispatcher, *syntheticHost, webhooks.Trigger) {
	t.Helper()
	s, st, _, _ := dispatcherServer(t)
	lab, err := hosttest.NewLab(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lab.Close)
	host := &syntheticHost{outcome: "succeeded"}
	s = remake(t, s, pairedWith(syntheticDir{host}, lab.Manager()))
	testutil.OK(t, st.SetHost("example", "h1"))
	stack, _ := st.Get("example")
	d := s.webhookDispatcher.(*webhookDispatcher)
	return s, d, host, webhooks.Trigger{Name: "nightly", StackID: webhookStackID(stack), TargetID: hostTargetID("h1"), Action: "deploy", Enabled: true}
}

// exampleContainer is one of the rig's stack, as its host lists it.
func exampleContainer(service, state, status string) *agentapi.Container {
	return &agentapi.Container{Id: service, Name: "example-" + service, Stack: "example", State: state, Status: status,
		Labels: map[string]string{"dill.stack": "example", "dill.service": service}}
}

func records(t *testing.T, s *Server) []*hostdeploy.Record {
	t.Helper()
	recs, err := hostdeploy.NewStore(filepath.Join(s.Config.DataDir, "host-deploys")).List("example")
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

func run(d *webhookDispatcher, tr webhooks.Trigger, id string) webhooks.TriggerResult {
	return d.Execute(context.Background(), tr, webhooks.IncomingRequest{ID: id, TriggerID: "trigger", IdempotencyKey: id})
}

func TestHostTriggerDeploysThroughTheReviewedPath(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	ctx := context.Background()
	testutil.OK(t, d.Validate(ctx, tr))
	opts, err := d.WebhookOptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, o := range opts {
		if o.TargetID == tr.TargetID && o.TargetName == "edge" {
			found = true
			if strings.Join(o.Actions, ",") != "plan,deploy,update,start,stop,restart" {
				t.Fatalf("actions: %v", o.Actions)
			}
		}
		if o.TargetID == d.localTargetID() {
			t.Fatalf("a host stack was offered for this machine: %+v", o)
		}
	}
	if !found {
		t.Fatalf("no host option: %+v", opts)
	}
	got := run(d, tr, "one")
	if got.Status != "completed" || got.Outcome != "success" || host.applies != 1 {
		t.Fatalf("deploy: %+v applies=%d", got, host.applies)
	}
	recs := records(t, s)
	if len(recs) != 1 || recs[0].State != hostdeploy.StateRecorded || recs[0].Outcome != "succeeded" || !strings.HasPrefix(recs[0].Actor, "webhook: ") {
		t.Fatalf("records: %+v", recs)
	}
}

// A schedule is a trigger with a time, so a host stack can be scheduled too.
func TestHostTriggerCanBeScheduled(t *testing.T) {
	t.Parallel()
	s, _, _, tr := hostAutomationRig(t)
	tr.Schedule = &webhooks.DailySchedule{At: "03:00", Zone: "UTC"}
	saved, _, err := s.webhooks.SaveTrigger(context.Background(), tr)
	if err != nil || saved.Schedule == nil || saved.TargetID != hostTargetID("h1") {
		t.Fatalf("scheduled host trigger: %+v %v", saved, err)
	}
}

func TestHostTriggerPlanChangesNothing(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	tr.Action = "plan"
	got := run(d, tr, "one")
	if got.Status != "completed" || got.Outcome != "success" || host.applies != 0 || host.plans != 1 {
		t.Fatalf("plan: %+v applies=%d plans=%d", got, host.applies, host.plans)
	}
	if recs := records(t, s); len(recs) != 0 {
		t.Fatalf("an automated plan saved a review: %+v", recs)
	}
}

// A person's open review is theirs: an automated plan leaves it alone, and a
// deploy trigger that replaces it makes the person's later confirmation fail
// visibly, with nothing sent.
func TestHostTriggerAndAReviewAPersonHasOpen(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	store := hostdeploy.NewStore(filepath.Join(s.Config.DataDir, "host-deploys"))
	svc := hosttest.Requester(t, syntheticDir{host}, store)
	open, err := svc.Plan(context.Background(), hostdeploy.PlanInput{Stack: "example", Host: "h1", Actor: "owner", Entrypoint: "compose.pkl",
		Source: hostdeploy.Source{Kind: "workspace", Archive: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("")), nil }}})
	if err != nil {
		t.Fatal(err)
	}
	plan := tr
	plan.Action = "plan"
	if got := run(d, plan, "plan"); got.Status != "completed" {
		t.Fatalf("plan: %+v", got)
	}
	recs := records(t, s)
	if len(recs) != 1 || recs[0].RequestID != open.RequestID || recs[0].State != hostdeploy.StateReviewed {
		t.Fatalf("the open review was touched: %+v", recs)
	}
	if got := run(d, tr, "deploy"); got.Status != "completed" || got.Outcome != "success" {
		t.Fatalf("deploy: %+v", got)
	}
	applies := host.applies
	_, err = svc.Apply(context.Background(), hostdeploy.ApplyInput{Stack: "example", RequestID: open.RequestID, Host: "h1", Actor: "owner"})
	if !errors.Is(err, hostdeploy.ErrNotFound) || host.applies != applies {
		t.Fatalf("the replaced review was applied: %v applies %d -> %d", err, applies, host.applies)
	}
}

// An answer Dill never gave is unknown. It blocks the stack, and the next run
// refuses, visibly, without queueing, retrying or sending anything.
func TestHostTriggerUnknownBlocksTheNextRun(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	host.outcome = "unknown"
	got := run(d, tr, "one")
	if got.Status != "unknown" || got.Outcome != "unknown" || host.applies != 1 {
		t.Fatalf("first: %+v", got)
	}
	host.outcome = "succeeded"
	got = run(d, tr, "two")
	if got.Status != "rejected" || got.Reason != "unresolved_request" || host.applies != 1 || host.plans != 1 {
		t.Fatalf("second: %+v applies=%d plans=%d", got, host.applies, host.plans)
	}
	// Only the first request has a record: the refused run planned nothing.
	if recs := records(t, s); len(recs) != 1 {
		t.Fatalf("records: %+v", recs)
	}
	// Acknowledging it is what unblocks the stack.
	rec := records(t, s)[0]
	svc := hosttest.Requester(t, syntheticDir{host}, hostdeploy.NewStore(filepath.Join(s.Config.DataDir, "host-deploys")))
	if _, err := svc.Acknowledge(context.Background(), "example", rec.RequestID); err != nil {
		t.Fatal(err)
	}
	if got = run(d, tr, "three"); got.Status != "completed" || host.applies != 2 {
		t.Fatalf("third: %+v applies=%d", got, host.applies)
	}
}

// A stack found on the host that Brine never deployed needs the operator's word.
// A review that
// someone replaced between the trigger's plan and its send was never sent.
func TestHostTriggerBusyAndReplacedReviewsSendNothing(t *testing.T) {
	t.Parallel()
	s, d, host, _ := hostAutomationRig(t)
	hs := hostdeploy.NewStore(filepath.Join(s.Config.DataDir, "host-deploys"))
	svc := hosttest.Requester(t, syntheticDir{host}, hs)
	in := hostdeploy.PlanInput{Stack: "example", Host: "h1", Actor: "owner", Entrypoint: "compose.pkl",
		Source: hostdeploy.Source{Kind: "workspace", Archive: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("")), nil }}}

	// Planned in the window between Automate's Plan and its Apply.
	out, err := svc.Automate(context.Background(), in, func() error {
		_, err := svc.Plan(context.Background(), in)
		return err
	})
	if !errors.Is(err, hostdeploy.ErrReviewReplaced) || out.Sent || host.applies != 0 {
		t.Fatalf("replaced: sent=%v err=%v applies=%d", out.Sent, err, host.applies)
	}
	if d.s.deploys.Reason(err) != "review_replaced" {
		t.Fatalf("reason %q", d.s.deploys.Reason(err))
	}
	for _, r := range records(t, s) {
		_ = hs.Delete(r)
	}

	// Errors nobody mapped do not blame the host.
	if d.s.deploys.Reason(errors.New("x")) != "deploy_refused" {
		t.Fatal("unmapped error")
	}
}

// A request left sending by a Brine that restarted is nobody's to wait for: it
// refuses as unresolved. One this Brine is still driving is busy.
func TestHostTriggerBusyOnlyWhileThisBrineDrivesTheRequest(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	hs := hostdeploy.NewStore(filepath.Join(s.Config.DataDir, "host-deploys"))
	id := hostdeploy.NewRequestID()
	testutil.OK(t, hs.Save(&hostdeploy.Record{Version: 1, RequestID: id, Stack: "example", StackID: "example", Host: "h1", CreatedAt: time.Now().UTC(), State: hostdeploy.StateSending, Source: "workspace"}))
	if got := run(d, tr, "after-restart"); got.Status != "rejected" || got.Reason != "unresolved_request" || host.applies != 0 {
		t.Fatalf("left by a restart: %+v applies=%d", got, host.applies)
	}
}

func TestHostTriggerBusyWhileThisBrineIsDrivingARequest(t *testing.T) {
	t.Parallel()
	_, d, host, tr := hostAutomationRig(t)
	host.gate = make(chan struct{})
	done := make(chan webhooks.TriggerResult, 1)
	go func() { done <- run(d, tr, "first") }()
	for deadline := time.Now().Add(5 * time.Second); host.appliesNow() == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the first deploy never started")
		}
	}
	got := run(d, tr, "second")
	close(host.gate)
	if got.Status != "rejected" || got.Reason != "stack_busy" {
		t.Fatalf("while driving: %+v", got)
	}
	if first := <-done; first.Status != "completed" {
		t.Fatalf("first: %+v", first)
	}
}

func TestHostTriggerNeverTakesOverAStack(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	host.verb = "recreate"
	host.existing = []*agentapi.Container{{Stack: "example"}}
	got := run(d, tr, "one")
	if got.Status != "rejected" || got.Reason != "take_over_needs_review" || host.applies != 0 {
		t.Fatalf("take over: %+v applies=%d", got, host.applies)
	}
	if recs := records(t, s); len(recs) != 0 {
		t.Fatalf("a review was kept: %+v", recs)
	}
}

// A trigger, like the review page, sends nothing for a stack whose
// config.engine names another engine than its host's.
func TestHostTriggerRefusesAnEngineMismatch(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	host.engine = agentapi.EngineKind_ENGINE_KIND_PODMAN
	if _, err := s.Stacks.Update("example", "amends \"x\"\nengine = \"docker\"\n"); err != nil {
		t.Fatal(err)
	}
	got := run(d, tr, "one")
	if got.Status != "rejected" || got.Reason != "engine_mismatch" || host.plans != 0 || host.applies != 0 {
		t.Fatalf("mismatch: %+v plans=%d applies=%d", got, host.plans, host.applies)
	}
	// Stop is not gated, as locally: a wrong recipe can still be stopped.
	tr.Action = "stop"
	if got := run(d, tr, "two"); got.Reason == "engine_mismatch" || got.Status != "completed" || host.applies != 1 {
		t.Fatalf("stop on a mismatch: %+v applies=%d", got, host.applies)
	}
}

func TestHostTriggerRefusesUnknownActionsAndStaleTargets(t *testing.T) {
	t.Parallel()
	_, d, host, tr := hostAutomationRig(t)
	ctx := context.Background()
	for _, action := range []string{"teardown", "down"} {
		x := tr
		x.Action = action
		if err := d.Validate(ctx, x); err == nil {
			t.Fatalf("%s was admitted on a host", action)
		}
	}
	// A trigger for another host, or for this machine, does not act.
	x := tr
	x.TargetID = hostTargetID("h2")
	if err := d.Validate(ctx, x); !errors.Is(err, webhooks.ErrHostStack) {
		t.Fatalf("other host: %v", err)
	}
	if got := run(d, x, "one"); got.Status != "rejected" || got.Reason != HostStackAutomationReason || host.applies != 0 {
		t.Fatalf("other host at execution: %+v", got)
	}
}

// Stop, start and restart are offered, and run, only where the host allows deploys.
func TestHostTriggerLifecycleFollowsTheHostsAccess(t *testing.T) {
	t.Parallel()
	_, d, host, tr := hostAutomationRig(t)
	ctx := context.Background()
	tr.Action = "stop"
	if err := d.Validate(ctx, tr); err != nil {
		t.Fatalf("stop is not admitted: %v", err)
	}
	options := func() []string {
		opts, err := d.WebhookOptions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range opts {
			if o.TargetID == tr.TargetID {
				return o.Actions
			}
		}
		return nil
	}
	host.readOnly = true
	if got := strings.Join(options(), ","); got != "plan,deploy,update" {
		t.Fatalf("options for a read-only host: %s", got)
	}
	if got := run(d, tr, "read-only"); got.Status != "rejected" || host.plans != 0 || host.applies != 0 {
		t.Fatalf("stop on a read-only host: %+v plans=%d applies=%d", got, host.plans, host.applies)
	}
	host.readOnly = false
	if got := strings.Join(options(), ","); got != "plan,deploy,update,start,stop,restart" {
		t.Fatalf("options: %s", got)
	}
	for i, action := range []string{"stop", "start", "restart"} {
		tr.Action = action
		got := run(d, tr, action)
		if got.Status != "completed" || got.Outcome != "success" || host.applies != 1+i || host.last.GetAction().String() != "DEPLOY_ACTION_"+strings.ToUpper(action) {
			t.Fatalf("%s: %+v applies=%d last=%v", action, got, host.applies, host.last.GetAction())
		}
	}
}

func TestSignedRequestDeploysToAHost(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	ctx := t.Context()
	go s.webhooks.RunTriggers(ctx, s.webhookDispatcher)
	saved, key, err := s.webhooks.SaveTrigger(ctx, tr)
	if err != nil {
		t.Fatal(err)
	}
	_ = d
	body := `{"id":"release-one"}`
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	r := httptest.NewRequest("POST", "/hooks/"+saved.ID, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Brine-Timestamp", ts)
	r.Header.Set("Brine-Signature", webhooks.Sign([]byte(key), ts, []byte(body)))
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, r)
	if w.Code != 202 {
		t.Fatalf("accept: %d %s", w.Code, w.Body.String())
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		rows, err := s.webhooks.Requests(ctx, saved.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 1 && rows[0].Status == "completed" {
			if rows[0].Outcome != "success" || host.applies != 1 {
				t.Fatalf("outcome: %+v applies=%d", rows[0], host.applies)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("not executed: %+v", rows)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A trigger does not use an earlier stack's volumes.
func TestHostTriggerRefusesLeftoverVolumes(t *testing.T) {
	t.Parallel()
	_, d, host, tr := hostAutomationRig(t)
	host.volumes = []*agentapi.Volume{{Name: "example_data", Stack: "example"}}
	got := run(d, tr, "one")
	if got.Status != "rejected" || got.Reason != "take_over_needs_review" || host.applies != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestEventVersionIsOfFilesAndImages(t *testing.T) {
	t.Parallel()
	rec := func(files, image string) *hostdeploy.Record {
		return &hostdeploy.Record{FilesDigest: files, Plan: []byte(`{"images":{"items":[{"reference":"nginx:1","id":"` + image + `"}]}}`)}
	}
	one := eventVersion(rec("f1", "i1"))
	if one == "" || one != eventVersion(rec("f1", "i1")) {
		t.Fatalf("the same deploy: %q", one)
	}
	if one == eventVersion(rec("f1", "i2")) || one == eventVersion(rec("f2", "i1")) {
		t.Fatal("another image or file is the same version")
	}
	if got := eventVersion(&hostdeploy.Record{}); got != "" {
		t.Fatalf("a record without files: %q", got)
	}
}
