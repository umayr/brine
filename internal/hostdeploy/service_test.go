package hostdeploy

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/umayr/brine/internal/agentapi"
)

type upStream struct {
	grpc.ClientStream
	got int
}

func (u *upStream) Send(m *agentapi.UploadProjectRequest) error {
	u.got += len(m.GetChunk())
	return nil
}
func (u *upStream) CloseAndRecv() (*agentapi.UploadProjectResponse, error) {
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
	deploy     *agentapi.DeployInfo
	containers []*agentapi.Container
	plan       *agentapi.PlanResponse
	apply      *applyStream
	status     *agentapi.RecordAnswer
	ack        *agentapi.RecordAnswer
	fence      *agentapi.RecordAnswer
	applies    int
	onApply    func()
	lastReq    *agentapi.ApplyRequest
}

func (f *fakeHost) Describe(context.Context, *agentapi.DescribeRequest, ...grpc.CallOption) (*agentapi.DescribeResponse, error) {
	return &agentapi.DescribeResponse{Engine: &agentapi.EngineInfo{Id: f.engine}, Deploy: f.deploy}, nil
}
func (f *fakeHost) ListContainers(context.Context, *agentapi.ListContainersRequest, ...grpc.CallOption) (*agentapi.ListContainersResponse, error) {
	return &agentapi.ListContainersResponse{Containers: f.containers}, nil
}
func (f *fakeHost) UploadProject(context.Context, ...grpc.CallOption) (grpc.ClientStreamingClient[agentapi.UploadProjectRequest, agentapi.UploadProjectResponse], error) {
	return &upStream{}, nil
}
func (f *fakeHost) Plan(context.Context, *agentapi.PlanRequest, ...grpc.CallOption) (*agentapi.PlanResponse, error) {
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
