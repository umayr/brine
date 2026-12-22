package hostdeploy

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
)

type upStream struct {
	grpc.ClientStream
	got int
	err error
}

func (u *upStream) Send(m *agentapi.UploadProjectRequest) error {
	u.got += len(m.GetChunk())
	return nil
}
func (u *upStream) CloseAndRecv() (*agentapi.UploadProjectResponse, error) {
	if u.err != nil {
		return nil, u.err
	}
	return &agentapi.UploadProjectResponse{SnapshotId: "snap1", Digest: "abc"}, nil
}

type applyStream struct {
	grpc.ClientStream
	msgs []*agentapi.ApplyResponse
	end  error
}

func (a *applyStream) Recv() (*agentapi.ApplyResponse, error) {
	if len(a.msgs) == 0 {
		if a.end != nil {
			return nil, a.end
		}
		return nil, io.EOF
	}
	m := a.msgs[0]
	a.msgs = a.msgs[1:]
	return m, nil
}

// fakeHost is a HostServiceClient that records what it was asked.
type fakeHost struct {
	agentapi.HostServiceClient
	engine     string
	access     agentapi.Access
	deploy     *agentapi.DeployInfo
	containers []*agentapi.Container
	plan       *agentapi.PlanResponse
	apply      *applyStream
	status     *agentapi.RecordAnswer
	ack        *agentapi.RecordAnswer
	fence      *agentapi.RecordAnswer
	cancel     *agentapi.RecordAnswer
	writes     []*agentapi.Refusal // answered in turn, then accepted
	written    int
	applies    int
	onApply    func()
	lastReq    *agentapi.ApplyRequest
	planReqs   []*agentapi.PlanRequest
	planFor    func(*agentapi.PlanRequest) *agentapi.PlanResponse
	uploadErr  error // the host's answer to an upload
	// resources is the host's listing; nil is a host with no volumes.
	resources    *agentapi.ListResourcesResponse
	resourcesErr error
	// saved is the host's list of snapshots; nil is one that cannot be read.
	saved []*agentapi.DataSnapshot
	// copies are the host's project copies, and removed those Brine removed.
	copies    []*agentapi.Snapshot
	removed   []string
	removeErr error
	images    []*agentapi.Image // nil is a list that cannot be read
}

func (f *fakeHost) ListImages(context.Context, *agentapi.ListImagesRequest, ...grpc.CallOption) (*agentapi.ListImagesResponse, error) {
	if f.images == nil {
		return nil, io.ErrUnexpectedEOF
	}
	return &agentapi.ListImagesResponse{Images: f.images}, nil
}

func (f *fakeHost) ListSnapshots(context.Context, *agentapi.ListSnapshotsRequest, ...grpc.CallOption) (*agentapi.ListSnapshotsResponse, error) {
	return &agentapi.ListSnapshotsResponse{Snapshots: f.copies}, nil
}

func (f *fakeHost) RemoveSnapshot(_ context.Context, in *agentapi.RemoveSnapshotRequest, _ ...grpc.CallOption) (*agentapi.RemoveSnapshotResponse, error) {
	if f.removeErr != nil {
		return nil, f.removeErr
	}
	f.removed = append(f.removed, in.GetSnapshotId())
	f.copies = slices.DeleteFunc(f.copies, func(c *agentapi.Snapshot) bool { return c.GetSnapshotId() == in.GetSnapshotId() })
	return &agentapi.RemoveSnapshotResponse{}, nil
}

func (f *fakeHost) ListDataSnapshots(context.Context, *agentapi.ListDataSnapshotsRequest, ...grpc.CallOption) (*agentapi.ListDataSnapshotsResponse, error) {
	if f.saved == nil {
		return nil, io.ErrUnexpectedEOF
	}
	return &agentapi.ListDataSnapshotsResponse{Answer: &agentapi.ListDataSnapshotsResponse_Snapshots{Snapshots: &agentapi.DataSnapshots{Items: f.saved}}}, nil
}

func (f *fakeHost) ListResources(context.Context, *agentapi.ListResourcesRequest, ...grpc.CallOption) (*agentapi.ListResourcesResponse, error) {
	if f.resourcesErr != nil {
		return nil, f.resourcesErr
	}
	if f.resources != nil {
		return f.resources, nil
	}
	return &agentapi.ListResourcesResponse{Volumes: &agentapi.Volumes{StacksReported: true}}, nil
}

func (f *fakeHost) Describe(context.Context, *agentapi.DescribeRequest, ...grpc.CallOption) (*agentapi.DescribeResponse, error) {
	return &agentapi.DescribeResponse{Access: f.access, Engine: &agentapi.EngineInfo{Id: f.engine}, Deploy: f.deploy}, nil
}
func (f *fakeHost) ListContainers(context.Context, *agentapi.ListContainersRequest, ...grpc.CallOption) (*agentapi.ListContainersResponse, error) {
	return &agentapi.ListContainersResponse{Containers: f.containers}, nil
}
func (f *fakeHost) UploadProject(context.Context, ...grpc.CallOption) (grpc.ClientStreamingClient[agentapi.UploadProjectRequest, agentapi.UploadProjectResponse], error) {
	return &upStream{err: f.uploadErr}, nil
}
func (f *fakeHost) Plan(_ context.Context, r *agentapi.PlanRequest, _ ...grpc.CallOption) (*agentapi.PlanResponse, error) {
	f.planReqs = append(f.planReqs, r)
	if f.planFor != nil {
		return f.planFor(r), nil
	}
	return f.plan, nil
}
func (f *fakeHost) Apply(_ context.Context, r *agentapi.ApplyRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[agentapi.ApplyResponse], error) {
	f.applies++
	f.lastReq = r
	if f.onApply != nil {
		f.onApply()
	}
	return f.apply, nil
}
func (f *fakeHost) Status(context.Context, *agentapi.StatusRequest, ...grpc.CallOption) (*agentapi.StatusResponse, error) {
	return &agentapi.StatusResponse{Answer: f.status}, nil
}
func (f *fakeHost) Acknowledge(context.Context, *agentapi.AcknowledgeRequest, ...grpc.CallOption) (*agentapi.AcknowledgeResponse, error) {
	return &agentapi.AcknowledgeResponse{Answer: f.ack}, nil
}
func (f *fakeHost) Cancel(context.Context, *agentapi.CancelRequest, ...grpc.CallOption) (*agentapi.CancelResponse, error) {
	return &agentapi.CancelResponse{Answer: f.cancel}, nil
}
func (f *fakeHost) WriteSecret(context.Context, *agentapi.WriteSecretRequest, ...grpc.CallOption) (*agentapi.WriteSecretResponse, error) {
	f.written++
	if len(f.writes) > 0 {
		ref := f.writes[0]
		f.writes = f.writes[1:]
		return &agentapi.WriteSecretResponse{Refusal: ref}, nil
	}
	return &agentapi.WriteSecretResponse{}, nil
}
func (f *fakeHost) Fence(context.Context, *agentapi.FenceRequest, ...grpc.CallOption) (*agentapi.FenceResponse, error) {
	return &agentapi.FenceResponse{Answer: f.fence}, nil
}

type dir struct{ c agentapi.HostServiceClient }

func (d dir) Client(string) (agentapi.HostServiceClient, error) { return d.c, nil }

func result(outcome, reason string) *agentapi.RecordAnswer {
	return &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: outcome, Reason: reason}}}
}

func newFake() *fakeHost {
	return &fakeHost{
		engine: "docker:one",
		deploy: &agentapi.DeployInfo{Api: DeployAPI, Actions: []string{"up"}},
		plan: &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Plan{Plan: &agentapi.DeployPlan{
			Digest:  "d1",
			Changes: []*agentapi.PlannedChange{{Verb: "create", Resource: &agentapi.DeployResource{Kind: "container", Name: "web"}}},
		}}},
	}
}

func setup(t *testing.T, f *fakeHost) (*Service, PlanInput) {
	t.Helper()
	s := New(dir{f}, NewStore(t.TempDir()), nil)
	// No process quarantine record names a stack, as on most machines.
	s.Quarantine = func(string) error { return nil }
	in := PlanInput{
		Stack: "web", Host: "h1", Entrypoint: "compose.pkl", Actor: "owner",
		Variables: map[string]string{"BRINE_VAR_A": "1"},
		Source: Source{Kind: "workspace", Archive: func() (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("tar bytes")), nil
		}},
	}
	return s, in
}

func applyIn(rec *Record, in PlanInput) ApplyInput {
	return ApplyInput{Stack: rec.Stack, RequestID: rec.RequestID, Host: in.Host, Actor: "owner", Variables: in.Variables}
}

func wait(t *testing.T, run *Run) Progress {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for from := 0; ; {
		p := run.Wait(ctx, from)
		if p.Done {
			return p
		}
		if ctx.Err() != nil {
			t.Fatal("run did not finish")
		}
		from = p.Next
	}
}

func TestPlanThenApplySavesSendingBeforeTheCall(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	rec, err := s.Plan(context.Background(), in)
	if err != nil || rec.State != StateReviewed || rec.TakeOver {
		t.Fatalf("plan: %+v %v", rec, err)
	}
	if strings.Contains(string(rec.Request), "BRINE_VAR_A") || strings.Contains(string(rec.Request), `"1"`) {
		t.Fatalf("variables were stored: %s", rec.Request)
	}
	f.apply = &applyStream{msgs: []*agentapi.ApplyResponse{
		{Part: &agentapi.ApplyResponse_Event{Event: &agentapi.DeployEvent{Seq: 1, Kind: "operation_started"}}},
		{Part: &agentapi.ApplyResponse_Result{Result: result(OutcomeSucceeded, "").GetResult()}},
	}}
	f.onApply = func() {
		got, err := s.Store.Load("web", rec.RequestID)
		if err != nil || got.State != StateSending {
			t.Errorf("record was %v (%v) when Apply was sent", got, err)
		}
	}
	run, err := s.Apply(context.Background(), applyIn(rec, in))
	if err != nil {
		t.Fatal(err)
	}
	p := wait(t, run)
	if p.Result == nil || len(p.Events) != 0 && p.Events[0].Seq != 1 {
		t.Fatalf("progress %+v", p)
	}
	got, _ := s.Store.Load("web", rec.RequestID)
	if got.State != StateRecorded || got.Outcome != OutcomeSucceeded || got.Unresolved() {
		t.Fatalf("saved %+v", got)
	}
	if f.lastReq.GetRequest().GetRecipe().GetVariables()["BRINE_VAR_A"] != "1" || f.lastReq.GetDigest() != "d1" {
		t.Fatal("request did not carry the current variables and the plan's digest")
	}
	if _, err := s.Apply(context.Background(), applyIn(rec, in)); !errors.Is(err, ErrNotReviewed) {
		t.Fatalf("a second apply of the same request: %v", err)
	}
	if f.applies != 1 {
		t.Fatalf("applies = %d", f.applies)
	}
}

func TestLostStreamKeepsSendingAndBlocksUntilFenced(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	rec, _ := s.Plan(context.Background(), in)
	f.apply = &applyStream{end: errors.New("connection lost")}
	run, err := s.Apply(context.Background(), applyIn(rec, in))
	if err != nil {
		t.Fatal(err)
	}
	if p := wait(t, run); p.Err == nil || p.Result != nil {
		t.Fatalf("progress %+v", p)
	}
	if got, _ := s.Store.Load("web", rec.RequestID); got.State != StateSending || !got.Unresolved() {
		t.Fatalf("saved %+v", got)
	}
	if _, err := s.Plan(context.Background(), in); err == nil {
		t.Fatal("a stack with an unresolved request was planned")
	} else if _, ok := err.(*BlockedError); !ok {
		t.Fatalf("err = %v", err)
	}
	// Dill has no record: not found says nothing, and nothing is resent.
	f.status = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Refusal{Refusal: &agentapi.Refusal{Reason: "not_found"}}}
	got, found, err := s.Refresh(context.Background(), "web", rec.RequestID, "h1")
	if err != nil || found || !got.Unresolved() {
		t.Fatalf("refresh: %+v %v %v", got, found, err)
	}
	f.fence = result(OutcomeDeclined, "fenced")
	got, err = s.Fence(context.Background(), "web", rec.RequestID)
	if err != nil || !got.Fenced || got.Unresolved() {
		t.Fatalf("fence: %+v %v", got, err)
	}
	if f.applies != 1 {
		t.Fatalf("applies = %d", f.applies)
	}
}

func TestStatusAfterLostStreamResolves(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	rec, _ := s.Plan(context.Background(), in)
	f.apply = &applyStream{end: errors.New("connection lost")}
	run, _ := s.Apply(context.Background(), applyIn(rec, in))
	wait(t, run)
	f.status = result(OutcomeRunning, "")
	got, found, err := s.Refresh(context.Background(), "web", rec.RequestID, "h1")
	if err != nil || !found || got.Outcome != OutcomeRunning || !got.Unresolved() {
		t.Fatalf("running: %+v %v", got, err)
	}
	f.status = result(OutcomeSucceeded, "")
	got, _, _ = s.Refresh(context.Background(), "web", rec.RequestID, "h1")
	if got.Unresolved() || got.Outcome != OutcomeSucceeded {
		t.Fatalf("done: %+v", got)
	}
}

// A step that is under way reads as running, not as Dill's placeholder for a
// process that ended in it.
func TestRunningStepIsNotShownInterrupted(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	rec, _ := s.Plan(context.Background(), in)
	f.apply = &applyStream{end: errors.New("connection lost")}
	run, _ := s.Apply(context.Background(), applyIn(rec, in))
	wait(t, run)
	step := &agentapi.ResourceResult{Resource: &agentapi.DeployResource{Kind: "job", Name: "migrate"}, State: "unknown", Reason: "interrupted", Detail: "the process ended while this step was running"}
	// In this order: a final outcome is never put back to running.
	for _, c := range [][2]string{{OutcomeRunning, "running"}, {OutcomeUnknown, "unknown"}} {
		outcome, want := c[0], c[1]
		f.status = result(outcome, "")
		f.status.GetResult().Resources = []*agentapi.ResourceResult{{Resource: step.Resource, State: step.State, Reason: step.Reason, Detail: step.Detail}}
		got, _, err := s.Refresh(context.Background(), "web", rec.RequestID, "h1")
		if err != nil || ResultOf(got).GetResources()[0].GetState() != want {
			t.Fatalf("%s: %v %v", outcome, ResultOf(got), err)
		}
	}
}

func TestUnknownBlocksUntilAcknowledged(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	rec, _ := s.Plan(context.Background(), in)
	f.apply = &applyStream{msgs: []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Result{Result: result(OutcomeUnknown, "engine_lost").GetResult()}}}}
	run, _ := s.Apply(context.Background(), applyIn(rec, in))
	wait(t, run)
	got, _ := s.Store.Load("web", rec.RequestID)
	if got.Outcome != OutcomeUnknown || !got.Unresolved() {
		t.Fatalf("saved %+v", got)
	}
	if _, err := s.Plan(context.Background(), in); err == nil {
		t.Fatal("planned over an unknown outcome")
	}
	f.ack = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: OutcomeUnknown, Acknowledged: true}}}
	got, err := s.Acknowledge(context.Background(), "web", rec.RequestID)
	if err != nil || got.Outcome != OutcomeUnknown || !got.Acknowledged || got.Unresolved() {
		t.Fatalf("ack: %+v %v", got, err)
	}
	if _, err := s.Plan(context.Background(), in); err != nil {
		t.Fatalf("plan after acknowledge: %v", err)
	}
}

func TestApplyRefusals(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	rec, _ := s.Plan(context.Background(), in)
	ap := applyIn(rec, in)

	bad := ap
	bad.Variables = map[string]string{"BRINE_VAR_A": "2"}
	if _, err := s.Apply(context.Background(), bad); !errors.Is(err, ErrVariables) {
		t.Fatalf("changed variables: %v", err)
	}
	other := ap
	other.Host = "h2"
	if _, err := s.Apply(context.Background(), other); err == nil {
		t.Fatal("applied on a host that is not the reviewed one")
	}
	f.engine = "docker:two"
	if _, err := s.Apply(context.Background(), ap); !errors.Is(err, ErrEngineChanged) {
		t.Fatalf("engine changed: %v", err)
	}
	f.engine = "docker:one"
	f.deploy = nil
	if _, err := s.Apply(context.Background(), ap); !errors.Is(err, ErrNotDeployable) {
		t.Fatalf("not deployable: %v", err)
	}
	f.deploy = &agentapi.DeployInfo{Api: DeployAPI, Actions: []string{"stop"}}
	if _, err := s.Apply(context.Background(), ap); !errors.Is(err, ErrNotDeployable) {
		t.Fatalf("a list without up: %v", err)
	}
	f.deploy = &agentapi.DeployInfo{Api: "dill.host/2", Actions: []string{"up"}}
	if _, err := s.Apply(context.Background(), ap); !errors.Is(err, ErrNotDeployable) {
		t.Fatalf("another api: %v", err)
	}
	if f.applies != 0 {
		t.Fatalf("applies = %d", f.applies)
	}
	if got, _ := s.Store.Load("web", rec.RequestID); got.State != StateReviewed {
		t.Fatalf("a refused apply changed the record: %+v", got)
	}
}

// An agent that may deploy and has not said what it can is asked again; one that
// may not, or speaks another version, is not.
func TestNotReadyToDeploy(t *testing.T) {
	ready := &agentapi.DeployInfo{Api: DeployAPI, Actions: []string{"up"}}
	for _, c := range []struct {
		name     string
		access   agentapi.Access
		engine   string
		deploy   *agentapi.DeployInfo
		notReady bool
	}{
		{"still starting", agentapi.Access_ACCESS_DEPLOY, "docker:one", nil, true},
		{"engine did not answer", agentapi.Access_ACCESS_DEPLOY, "", ready, true},
		{"read-only", agentapi.Access_ACCESS_READ_ONLY, "docker:one", nil, false},
		{"another api", agentapi.Access_ACCESS_DEPLOY, "docker:one", &agentapi.DeployInfo{Api: "dill.host/2"}, false},
	} {
		f := newFake()
		f.access, f.engine, f.deploy = c.access, c.engine, c.deploy
		s, in := setup(t, f)
		_, planned := s.Plan(context.Background(), in)
		_, listed := s.Actions(context.Background(), in.Host)
		for _, err := range []error{planned, listed} {
			if !errors.Is(err, ErrNotDeployable) || errors.Is(err, ErrNotReady) != c.notReady {
				t.Errorf("%s: %v", c.name, err)
			}
		}
		if f.applies != 0 {
			t.Errorf("%s: applied", c.name)
		}
	}
}

func TestTakeOver(t *testing.T) {
	f := newFake()
	f.plan.GetPlan().Changes = []*agentapi.PlannedChange{{Verb: "recreate"}}
	s, in := setup(t, f)
	rec, err := s.Plan(context.Background(), in)
	if err != nil || !rec.TakeOver {
		t.Fatalf("plan: %+v %v", rec, err)
	}
	f.apply = &applyStream{msgs: []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Result{Result: result(OutcomeSucceeded, "").GetResult()}}}}
	if _, err := s.Apply(context.Background(), applyIn(rec, in)); !errors.Is(err, ErrNeedsTakeOver) {
		t.Fatalf("without confirmation: %v", err)
	}
	ap := applyIn(rec, in)
	ap.TakeOver = true
	run, err := s.Apply(context.Background(), ap)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, run)
	// The next review is of a stack Brine deployed.
	rec, err = s.Plan(context.Background(), in)
	if err != nil || rec.TakeOver {
		t.Fatalf("second plan: %+v %v", rec, err)
	}
}

func TestTakeOverRefusedForSecretLabels(t *testing.T) {
	for _, label := range []string{"dill.secret-enabled", "dill.broker-handle"} {
		f := newFake()
		f.containers = []*agentapi.Container{{Stack: "web", Labels: map[string]string{label: "true"}}}
		s, in := setup(t, f)
		if _, err := s.Plan(context.Background(), in); !errors.Is(err, ErrTakeOverLabel) {
			t.Fatalf("%s: %v", label, err)
		}
	}
}

func TestPlanRefusalIsAValue(t *testing.T) {
	f := newFake()
	f.plan = &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: &agentapi.Refusal{Reason: "invalid_request"}}}
	s, in := setup(t, f)
	_, err := s.Plan(context.Background(), in)
	var r *Refused
	if !errors.As(err, &r) || r.Refusal.GetReason() != "invalid_request" {
		t.Fatalf("err = %v", err)
	}
	if all, _ := s.Store.List("web"); len(all) != 0 {
		t.Fatal("a refused plan left a record")
	}
}

func TestBrokerRefusalNamesTheLabelledContainers(t *testing.T) {
	f := newFake()
	f.plan = &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: &agentapi.Refusal{Reason: ReasonBrokerManaged}}}
	f.containers = []*agentapi.Container{
		{Name: "/web-worker", Stack: "web", Labels: map[string]string{"dill.secret-enabled": "SECRET-VALUE", "dill.stack": "web"}},
		{Name: "/web-app", Stack: "web", Labels: map[string]string{"dill.broker.handle": "SECRET-VALUE", "dill.secret-enabled": "1"}},
		{Name: "/web-plain", Stack: "web", Labels: map[string]string{"dill.stack": "web"}},
		{Name: "/other", Stack: "other", Labels: map[string]string{"dill.secret-enabled": "1"}},
	}
	s, in := setup(t, f)
	_, err := s.Plan(context.Background(), in)
	var r *Refused
	if !errors.As(err, &r) {
		t.Fatalf("err = %v", err)
	}
	want := []string{"web-app (dill.broker.handle, dill.secret-enabled)", "web-worker (dill.secret-enabled)"}
	if !slices.Equal(r.Labelled, want) {
		t.Fatalf("labelled = %q, want %q", r.Labelled, want)
	}
}

func TestUnreadableStateBlocks(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	rec, _ := s.Plan(context.Background(), in)
	if err := writeFile(s.Store.dir+"/web/"+rec.RequestID+".json", "{broken"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Plan(context.Background(), in); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("err = %v", err)
	}
}

func writeFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o600)
}

func TestSummaryCountsAndFailsOnDamage(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	rec, _ := s.Plan(context.Background(), in)
	if got, err := s.Store.Summary(); err != nil || got["web"] != [2]int{1, 0} {
		t.Fatalf("summary %v %v", got, err)
	}
	rec.State = StateSending
	if err := s.Store.Save(rec); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Store.Summary(); got["web"] != [2]int{1, 1} {
		t.Fatalf("summary %v", got)
	}
	writeFile(s.Store.dir+"/web/"+rec.RequestID+".json", "damaged")
	if _, err := s.Store.Summary(); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("err = %v", err)
	}
}

// A late answer that says running never undoes a final outcome, and the cancel
// request Brine recorded survives the result.
func TestAFinalOutcomeIsNeverPutBackToRunning(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	rec, _ := s.Plan(context.Background(), in)
	f.apply = &applyStream{end: errors.New("lost")}
	run, _ := s.Apply(context.Background(), applyIn(rec, in))
	wait(t, run)
	f.cancel = result(OutcomeRunning, "")
	if _, err := s.Cancel(context.Background(), "web", rec.RequestID); err != nil {
		t.Fatal(err)
	}
	f.status = result(OutcomeSucceeded, "")
	if _, _, err := s.Refresh(context.Background(), "web", rec.RequestID, "h1"); err != nil {
		t.Fatal(err)
	}
	// A Refresh that read "running" before the result arrived saves afterwards.
	f.status = result(OutcomeRunning, "")
	got, _, err := s.Refresh(context.Background(), "web", rec.RequestID, "h1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Outcome != OutcomeSucceeded || got.Unresolved() || got.CancelRequestedAt == nil {
		t.Fatalf("record: %+v", got)
	}
	disk, _ := s.Store.Load("web", rec.RequestID)
	if disk.Outcome != OutcomeSucceeded || disk.CancelRequestedAt == nil {
		t.Fatalf("on disk: %+v", disk)
	}
}

// The result arriving on the stream is applied to the record as it is on disk,
// so a cancel saved meanwhile is kept.
func TestStreamResultKeepsACancelSavedMeanwhile(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	rec, _ := s.Plan(context.Background(), in)
	f.apply = &applyStream{msgs: []*agentapi.ApplyResponse{
		{Part: &agentapi.ApplyResponse_Result{Result: result(OutcomeCancelled, "").GetResult()}},
	}}
	f.onApply = func() {
		cur, _ := s.Store.Load("web", rec.RequestID)
		now := time.Now().UTC()
		cur.CancelRequestedAt = &now
		s.Store.Save(cur)
	}
	run, _ := s.Apply(context.Background(), applyIn(rec, in))
	wait(t, run)
	got, _ := s.Store.Load("web", rec.RequestID)
	if got.CancelRequestedAt == nil || got.Outcome != OutcomeCancelled {
		t.Fatalf("record: %+v", got)
	}
}

// A success learned through Status, not the stream, still promotes the secret
// files the request needed.
func TestSecretsArePromotedWhenSuccessComesFromStatus(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	rec, _ := s.Plan(context.Background(), in)
	dataDir := t.TempDir()
	stacks, err := store.NewFSStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stacks.Create("web", "value = 1\n"); err != nil {
		t.Fatal(err)
	}
	records := secretfiles.NewStore(dataDir, stacks)
	s.Secrets = secretfiles.NewManager(records)
	target := secretfiles.RemoteTarget("h1")
	if err := records.Submitted("web", target, rec.RequestID, []secretfiles.Requirement{{Name: "db", Mode: "0400"}}); err != nil {
		t.Fatal(err)
	}
	rec.State = StateSending
	s.Store.Save(rec)
	f.status = result(OutcomeSucceeded, "")
	if _, _, err := s.Refresh(context.Background(), "web", rec.RequestID, "h1"); err != nil {
		t.Fatal(err)
	}
	applied, err := records.Applied("web", target)
	if err != nil || len(applied) != 1 || applied[0].Name != "db" {
		t.Fatalf("applied: %v %v", applied, err)
	}
}

func TestFollowChecksTheStack(t *testing.T) {
	s := New(dir{newFake()}, NewStore(t.TempDir()), nil)
	s.runs["r1"] = newRun("web", "r1")
	if s.Follow("web", "r1") == nil || s.Follow("other", "r1") != nil {
		t.Fatal("a run was followed through another stack")
	}
}

func TestSetTargetWaitsForTheLockAndRefusesWhileBlocked(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	rec, _ := s.Plan(context.Background(), in)
	ran := false
	if err := s.SetTarget("web", func() error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("set target: %v", err)
	}
	f.apply = &applyStream{end: errors.New("lost")}
	run, _ := s.Apply(context.Background(), applyIn(rec, in))
	wait(t, run)
	ran = false
	var blocked *BlockedError
	if err := s.SetTarget("web", func() error { ran = true; return nil }); !errors.As(err, &blocked) || ran {
		t.Fatalf("set target while blocked: %v ran=%v", err, ran)
	}
}

func TestVariablesDigestIsKeyedAndStable(t *testing.T) {
	st := NewStore(t.TempDir())
	v := map[string]string{"A": "1"}
	a, err := st.Digest(v)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := st.Digest(v)
	other, _ := NewStore(t.TempDir()).Digest(v)
	if a != b || a == other {
		t.Fatal("digest must be stable with one key and differ between keys")
	}
	again, _ := NewStore(st.dir).Digest(v)
	if again != a {
		t.Fatal("the key is not kept across restarts")
	}
}

func TestAPlanThatCannotBeReadSendsNothing(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	rec, _ := s.Plan(context.Background(), in)
	rec.Plan = []byte(`{"changes":"x"}`)
	if err := s.Store.Save(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(context.Background(), applyIn(rec, in)); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("apply: %v", err)
	}
	got, _ := s.Store.Load("web", rec.RequestID)
	if f.applies != 0 || got.State != StateReviewed {
		t.Fatalf("applies=%d state=%s", f.applies, got.State)
	}
}

// Dill answers stack_busy while another request of the stack runs; the write is
// tried again a few times and then given up as unavailable, never as success.
func TestSecretWriteRetriesWhileTheStackIsBusy(t *testing.T) {
	old := busyWait
	busyWait = time.Millisecond
	defer func() { busyWait = old }()
	busy := &agentapi.Refusal{Reason: "stack_busy"}
	f := newFake()
	f.writes = []*agentapi.Refusal{busy, busy}
	req := secretfiles.Requirement{Name: "db", Mode: "0400"}
	if err := (hostWriter{f}).Write(context.Background(), "web", req, []byte("v")); err != nil || f.written != 3 {
		t.Fatalf("write: %v after %d tries", err, f.written)
	}
	f = newFake()
	for i := 0; i < 20; i++ {
		f.writes = append(f.writes, busy)
	}
	if err := (hostWriter{f}).Write(context.Background(), "web", req, []byte("v")); !errors.Is(err, secretfiles.ErrUnavailable) || f.written != busyRetries+1 {
		t.Fatalf("write: %v after %d tries", err, f.written)
	}
}

// A deploy on Brine's own host passes the dill program's legacy secret gate,
// at the review and again at apply. Stop and down, and paired hosts, are not
// gated.
func TestLocalGateRefusesAtPlanAndApply(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	in.Host = LocalHost
	refuse := true
	s.LocalGate = func(_ context.Context, stack string) error {
		if stack != "web" {
			t.Fatalf("gate asked about %q", stack)
		}
		if refuse {
			return errors.New("strict secret functionality is disabled")
		}
		return nil
	}
	if _, err := s.Plan(context.Background(), in); !errors.Is(err, ErrLegacySecret) || err.Error() != ErrLegacySecret.Error() {
		// A cause without fixed words goes to the log only.
		t.Fatalf("plan: %v", err)
	}
	if all, _ := s.Store.List("web"); len(all) != 0 {
		t.Fatal("a refused plan left a record")
	}
	refuse = false
	rec, err := s.Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	refuse = true
	if _, err := s.Apply(context.Background(), applyIn(rec, in)); !errors.Is(err, ErrLegacySecret) || f.applies != 0 {
		t.Fatalf("apply: %v, applies %d", err, f.applies)
	}
	for _, action := range []string{ActionStop, ActionDown} {
		if _, err := s.admitLocal(context.Background(), "web", LocalHost, action, "operator", false); err != nil {
			t.Fatalf("%s gated: %v", action, err)
		}
	}
	if _, err := s.admitLocal(context.Background(), "web", "h1", ActionUp, "operator", false); err != nil {
		t.Fatalf("paired host gated: %v", err)
	}
	// A recover can start the containers it puts back, so it is gated too.
	if _, err := s.admitLocal(context.Background(), "web", LocalHost, ActionRecover, "operator", false); !errors.Is(err, ErrLegacySecret) {
		t.Fatalf("recover not gated: %v", err)
	}
}

type causedRefusal string

func (c causedRefusal) Error() string       { return "strict secret functionality is disabled: " + string(c) }
func (c causedRefusal) LegacyCause() string { return string(c) }

// The gate's cause, when it gives one in its fixed words, is the page's
// sentence, so a retired record and a labelled container read differently.
func TestLocalGateRefusalSaysWhichCause(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	in.Host = LocalHost
	s.LocalGate = func(context.Context, string) error {
		return causedRefusal("its container web-1 carries dill.secret-enabled")
	}
	_, err := s.Plan(context.Background(), in)
	if !errors.Is(err, ErrLegacySecret) || err.Error() != "Brine does not deploy, start, restart or tear down this stack: its container web-1 carries dill.secret-enabled" {
		t.Fatalf("plan: %v", err)
	}
	if all, _ := s.Store.List("web"); len(all) != 0 {
		t.Fatal("a refused plan left a record")
	}
}

// A Plan waiting behind the stack's lock, held by work on a hung engine, gives
// up at its own deadline; once the lock is free a Plan goes ahead.
func TestPlanStopsWaitingForTheStackAtItsDeadline(t *testing.T) {
	s, in := setup(t, newFake())
	unlock := s.lock(in.Stack)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := s.Plan(ctx, in); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waited plan: %v", err)
	}
	unlock()
	if _, err := s.Plan(context.Background(), in); err != nil {
		t.Fatalf("plan after the lock was freed: %v", err)
	}
}

// Running out of time with no answer is a timeout in its phase; a refusal that
// arrives as the deadline passes is the host's answer and stays one.
func TestBoundedTellsATimeoutFromAnAnswer(t *testing.T) {
	expired := func(ctx context.Context) (int, error) {
		<-ctx.Done()
		return 0, status.FromContextError(ctx.Err()).Err()
	}
	var timeout *TimeoutError
	if _, err := bounded(context.Background(), 10*time.Millisecond, PhaseAnswer, expired); !errors.As(err, &timeout) || timeout.Phase != PhaseAnswer || !errors.Is(err, context.DeadlineExceeded) && status.Code(timeout.Err) != codes.DeadlineExceeded {
		t.Fatalf("no answer: %v", err)
	}
	refusedLate := func(ctx context.Context) (int, error) {
		<-ctx.Done()
		return 0, &Refused{Refusal: &agentapi.Refusal{Reason: "invalid_config"}}
	}
	if _, err := bounded(context.Background(), 10*time.Millisecond, PhaseAnswer, refusedLate); errors.As(err, &timeout) {
		t.Fatalf("a refusal was taken for a timeout: %v", err)
	}
	if _, err := bounded(context.Background(), time.Second, PhaseUpload, func(context.Context) (int, error) { return 0, errors.New("boom") }); errors.As(err, &timeout) {
		t.Fatalf("another error was taken for a timeout: %v", err)
	}
	// A check that hit the deadline and said only that it could not read is a
	// timeout too, and its refusal stays wrapped in it.
	gate := errors.New("its containers cannot be listed or inspected")
	if _, err := bounded(context.Background(), 10*time.Millisecond, PhaseAnswer, func(ctx context.Context) (int, error) {
		<-ctx.Done()
		return 0, gate
	}); !errors.As(err, &timeout) || !errors.Is(err, gate) {
		t.Fatalf("a check that ran out of time: %v", err)
	}
}

// statusOnly answers Status and nothing else: any other call panics.
type statusOnly struct {
	agentapi.HostServiceClient
	answer *agentapi.RecordAnswer
	calls  int
}

func (h *statusOnly) Status(context.Context, *agentapi.StatusRequest, ...grpc.CallOption) (*agentapi.StatusResponse, error) {
	h.calls++
	return &agentapi.StatusResponse{Answer: h.answer}, nil
}

// Refresh, which the status page's GET runs, only asks the host what it has
// and saves that answer: it never plans, applies, cancels or fences anything,
// and refreshing again changes nothing more.
func TestRefreshOnlyAsksForStatus(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	rec, _ := s.Plan(context.Background(), in)
	f.apply = &applyStream{end: errors.New("connection lost")}
	run, err := s.Apply(context.Background(), applyIn(rec, in))
	if err != nil {
		t.Fatal(err)
	}
	wait(t, run)
	host := &statusOnly{answer: result(OutcomeSucceeded, "")}
	s.Dir = dir{host}
	for range 2 {
		got, found, err := s.Refresh(context.Background(), "web", rec.RequestID, "h1")
		if err != nil || !found || got.Unresolved() {
			t.Fatalf("refresh: %+v %v %v", got, found, err)
		}
	}
	if host.calls != 2 || f.applies != 1 {
		t.Fatalf("status calls %d, applies %d", host.calls, f.applies)
	}
	// A review never sent is not asked about at all.
	s.Dir = dir{f}
	reviewed, err := s.Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	s.Dir = dir{host}
	if _, found, err := s.Refresh(context.Background(), "web", reviewed.RequestID, "h1"); err != nil || found || host.calls != 2 {
		t.Fatalf("refresh of a review: %v %v calls %d", found, err, host.calls)
	}
}
