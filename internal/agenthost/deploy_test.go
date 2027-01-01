package agenthost

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
)

// fakeDeployer stands in for Dill's host package. Apply starts, then waits for
// release or for its context to end.
type fakeDeployer struct {
	kept          []host.KeptContainer
	removeKeptErr error
	held          map[string]host.ImageUse
	holdErr       error
	keptErr       error
	holds         int
	mu            sync.Mutex
	info          host.Info
	infoErr       error
	planErr       error
	changes       []host.Change // what Plan answers
	requests      []host.Request
	results       map[string]host.Result
	started       chan string
	release       chan host.Result
	cancelled     atomic.Bool
	refuse        error // Apply refuses with this before it records anything
	statusErr     error // Status fails with this
	slow          bool  // Status waits for its context to end
	ignoreCancel  bool  // Apply keeps going when its context ends
	notNow        []host.NotNow
	saved         []host.SnapshotRecord
	output        map[string][]host.FailedOutput // of a request, by its ID
	applied       []host.ApplyRequest
	planRuns      []host.PlanRun
	jobList       host.JobList
	jobRuns       []host.JobRunRecord
	jobLog        string
	jobLogState   host.JobLogState
	jobErr        error    // the calls about jobs fail with this
	jobCalls      []string // those made, with what they named
	// watch is what WatchJobs does. Without it, it runs until ctx ends.
	watch func(context.Context) error
}

func (f *fakeDeployer) Snapshots(context.Context, string) ([]host.SnapshotRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.saved, f.planErr
}

func (f *fakeDeployer) KeptImages(context.Context) (map[string]host.ImageUse, error) {
	return f.held, f.keptErr
}

func (f *fakeDeployer) HoldImages(context.Context) (map[string]host.ImageUse, func(), error) {
	f.holds++
	if f.holdErr != nil {
		return nil, nil, f.holdErr
	}
	return f.held, func() {}, nil
}

func (f *fakeDeployer) KeptContainers(context.Context, string) ([]host.KeptContainer, error) {
	return f.kept, nil
}

func (f *fakeDeployer) RemoveKept(_ context.Context, _ string, ids []string) ([]string, error) {
	var removed []string
	for _, k := range f.kept {
		if slices.Contains(ids, k.ID) {
			removed = append(removed, k.Name)
		}
	}
	return removed, f.removeKeptErr
}

func (f *fakeDeployer) HoldApplies() (func(), error) {
	if f.holdErr != nil {
		return nil, f.holdErr
	}
	f.holds++
	return func() {}, nil
}

func newFakeDeployer() *fakeDeployer {
	return &fakeDeployer{
		info:    host.Info{Engine: host.Docker, EngineID: "docker:ENGINE-ONE"},
		results: map[string]host.Result{}, started: make(chan string, 8), release: make(chan host.Result, 1),
	}
}

func (f *fakeDeployer) Info(context.Context) (host.Info, error) { return f.info, f.infoErr }

func (f *fakeDeployer) Plan(_ context.Context, r host.Request) (host.Plan, error) {
	f.mu.Lock()
	f.requests = append(f.requests, r)
	f.mu.Unlock()
	if f.planErr != nil {
		return host.Plan{}, f.planErr
	}
	return host.Plan{Stack: r.Stack, Action: r.Action, Digest: "digest-1", Changes: f.changes, Runs: f.planRuns}, nil
}

func (f *fakeDeployer) Apply(ctx context.Context, r host.ApplyRequest, events func(host.Event)) (host.Result, error) {
	if f.refuse != nil {
		return host.Result{}, f.refuse
	}
	f.mu.Lock()
	f.requests = append(f.requests, r.Request)
	f.applied = append(f.applied, r)
	f.results[r.RequestID] = host.Result{RequestID: r.RequestID, Stack: r.Request.Stack, Outcome: host.OutcomeRunning}
	f.mu.Unlock()
	events(host.Event{Seq: 1, RequestID: r.RequestID, Kind: host.EventOperationStarted, Time: time.Now()})
	f.started <- r.RequestID
	var result host.Result
	select {
	case result = <-f.release:
	case <-ctx.Done():
		f.cancelled.Store(true)
		if f.ignoreCancel {
			result = <-f.release
			break
		}
		result = host.Result{Outcome: host.OutcomeCancelled, Reason: host.ReasonCancelled}
	}
	result.RequestID, result.Stack, result.Action = r.RequestID, r.Request.Stack, r.Request.Action
	f.mu.Lock()
	f.results[r.RequestID] = result
	f.mu.Unlock()
	if result.Outcome != host.OutcomeSucceeded {
		return result, &host.Error{Reason: result.Reason, NotNow: f.notNow}
	}
	return result, nil
}

func (f *fakeDeployer) record(id string) (host.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.results[id]; ok {
		return r, nil
	}
	return host.Result{}, &host.Error{Reason: host.ReasonNotFound}
}

func (f *fakeDeployer) FailedOutput(id string) []host.FailedOutput { return f.output[id] }

func (f *fakeDeployer) Status(ctx context.Context, id string) (host.Result, error) {
	if f.slow {
		<-ctx.Done()
		return host.Result{}, ctx.Err()
	}
	if f.statusErr != nil {
		return host.Result{}, f.statusErr
	}
	return f.record(id)
}
func (f *fakeDeployer) Fence(_ context.Context, id string) (host.Result, error) {
	if r, err := f.record(id); err == nil {
		return r, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.results[id] = host.Result{RequestID: id, Outcome: host.OutcomeDeclined, Reason: host.ReasonFenced}
	return f.results[id], nil
}
func (f *fakeDeployer) Acknowledge(_ context.Context, id string) (host.Result, error) {
	return host.Result{}, &host.Error{Reason: host.ReasonInvalidRequest}
}
func (f *fakeDeployer) SecretRequirements(context.Context, string, host.Recipe) ([]host.SecretGrant, error) {
	return []host.SecretGrant{{Name: "token", Mode: 0o400}}, nil
}
func (f *fakeDeployer) SecretStatus(_ context.Context, _ string, g []host.SecretGrant) ([]host.SecretState, error) {
	return []host.SecretState{{SecretGrant: g[0], Status: host.SecretMissing}}, nil
}
func (f *fakeDeployer) WriteSecret(context.Context, string, host.SecretGrant, []byte) error {
	return &host.Error{Reason: host.ReasonStackBusy}
}
func (f *fakeDeployer) RemoveSecret(context.Context, string, string) (bool, error) { return true, nil }

// deploying connects a Service that can deploy with fake in a new folder.
func deploying(t *testing.T) (agentapi.HostServiceClient, *fakeDeployer, *Service, string) {
	t.Helper()
	c, _, service := connect(t)
	fake, dir := newFakeDeployer(), t.TempDir()
	service.EnableDeploy(&Deploying{Deployer: fake, Snapshots: dir})
	return c, fake, service, dir
}

// archive makes a tar of the files, in order. A name ending in / is a folder, a
// value starting with "->" a symbolic link.
func archive(t *testing.T, entries ...[2]string) []byte {
	t.Helper()
	var out bytes.Buffer
	w := tar.NewWriter(&out)
	for _, e := range entries {
		h := &tar.Header{Name: e[0], Mode: 0o644, Typeflag: tar.TypeReg, Size: int64(len(e[1]))}
		switch {
		case strings.HasSuffix(e[0], "/"):
			h.Typeflag, h.Mode, h.Size = tar.TypeDir, 0o755, 0
		case strings.HasPrefix(e[1], "->"):
			h.Typeflag, h.Linkname, h.Size = tar.TypeSymlink, strings.TrimPrefix(e[1], "->"), 0
		case strings.HasPrefix(e[1], "hard:"):
			h.Typeflag, h.Linkname, h.Size = tar.TypeLink, strings.TrimPrefix(e[1], "hard:"), 0
		case e[1] == "device":
			h.Typeflag, h.Size = tar.TypeChar, 0
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := w.Write([]byte(e[1])); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// uploadSummed sends a project in chunks, then the digest of what it sent.
func uploadSummed(t *testing.T, c agentapi.HostServiceClient, stack string, data []byte) (*agentapi.UploadProjectResponse, error) {
	t.Helper()
	sum := sha256.Sum256(data)
	stream, err := c.UploadProject(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	send := func(m *agentapi.UploadProjectRequest) {
		if err := stream.Send(m); err != nil && !errors.Is(err, io.EOF) {
			t.Fatal(err)
		}
	}
	send(&agentapi.UploadProjectRequest{Part: &agentapi.UploadProjectRequest_Begin{Begin: &agentapi.UploadBegin{Stack: stack}}})
	for rest := data; len(rest) > 0; {
		n := min(len(rest), 700)
		send(&agentapi.UploadProjectRequest{Part: &agentapi.UploadProjectRequest_Chunk{Chunk: rest[:n]}})
		rest = rest[n:]
	}
	send(&agentapi.UploadProjectRequest{Part: &agentapi.UploadProjectRequest_End{End: &agentapi.UploadEnd{Sha256: sum[:]}}})
	return stream.CloseAndRecv()
}

func TestDescribeSaysDeployOnlyOnceDillIsOpen(t *testing.T) {
	t.Parallel()
	c, _, service := connect(t)
	described, err := c.Describe(t.Context(), &agentapi.DescribeRequest{})
	if err != nil || described.GetDeploy() != nil {
		t.Fatalf("before: %v %v", described, err)
	}
	for _, f := range described.GetFeatures() {
		if f == agentapi.Feature_FEATURE_DEPLOY {
			t.Fatal("deploy listed before Dill opened")
		}
	}
	_, err = c.Status(t.Context(), &agentapi.StatusRequest{RequestId: "x"})
	wantReason(t, err, agentapi.ReasonEngineUnavailable)

	fake := newFakeDeployer()
	service.EnableDeploy(&Deploying{Deployer: fake, Snapshots: t.TempDir()})
	described, err = c.Describe(t.Context(), &agentapi.DescribeRequest{})
	if err != nil || described.GetDeploy() == nil || described.GetEngine().GetId() != "docker:ENGINE-ONE" {
		t.Fatalf("after: %v %v", described, err)
	}
	listed := false
	for _, f := range described.GetFeatures() {
		listed = listed || f == agentapi.Feature_FEATURE_DEPLOY
	}
	if !listed {
		t.Fatal("deploy not listed")
	}

	// A read-only agent offers nothing to deploy with, whatever opened.
	service.Access = func() agentapi.Access { return agentapi.Access_ACCESS_READ_ONLY }
	described, err = c.Describe(t.Context(), &agentapi.DescribeRequest{})
	if err != nil || described.GetDeploy() != nil {
		t.Fatalf("read-only: %v %v", described, err)
	}
	// Dill failing to answer is no deploy, and not an error of Describe.
	service.Access = func() agentapi.Access { return agentapi.Access_ACCESS_DEPLOY }
	fake.infoErr = &host.Error{Reason: host.ReasonEngineUnavailable}
	described, err = c.Describe(t.Context(), &agentapi.DescribeRequest{})
	if err != nil || described.GetDeploy() != nil {
		t.Fatalf("Dill down: %v %v", described, err)
	}
}

// Brine answers "not ready" while Describe leaves deploying out. The agent's log
// says why, once for each change and not for each Describe.
func TestDescribeLogsWhyDeployingIsNotOffered(t *testing.T) {
	t.Parallel()
	c, _, service := connect(t)
	var mu sync.Mutex
	var lines []string
	service.Logf = func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, fmt.Sprintf(format, args...))
	}
	fake := newFakeDeployer()
	service.EnableDeploy(&Deploying{Deployer: fake, Snapshots: t.TempDir()})
	describe := func(err error) {
		t.Helper()
		fake.infoErr = err
		if _, err := c.Describe(t.Context(), &agentapi.DescribeRequest{}); err != nil {
			t.Fatal(err)
		}
	}
	down := &host.Error{Reason: host.ReasonEngineUnavailable, Detail: "layer not known"}
	for _, err := range []error{nil, down, down, &host.Error{Reason: host.ReasonTimeout}, nil, nil} {
		describe(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(lines) != 3 || !strings.Contains(lines[0], "engine_unavailable") || !strings.Contains(lines[0], "layer not known") ||
		!strings.Contains(lines[1], "timeout") || lines[2] != "deploying is offered again" {
		t.Fatalf("%q", lines)
	}
}

// A caller that leaves while Dill asks the engine says nothing about the engine:
// nothing is logged, and deploying is not noted as no longer offered.
func TestDescribeOfACallerThatLeftIsNotAFailure(t *testing.T) {
	t.Parallel()
	_, _, service := connect(t)
	var lines []string
	service.Logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	fake := newFakeDeployer()
	service.EnableDeploy(&Deploying{Deployer: fake, Snapshots: t.TempDir()})
	var out agentapi.DescribeResponse
	service.describeDeploy(t.Context(), &out)
	if out.GetDeploy() == nil {
		t.Fatal("deploying is not offered to begin with")
	}
	for _, reason := range []host.Reason{host.ReasonCancelled, host.ReasonTimeout} {
		left, cancel := context.WithCancel(t.Context())
		cancel()
		fake.infoErr = &host.Error{Reason: reason, Detail: "cancelled"}
		service.describeDeploy(left, &agentapi.DescribeResponse{})
	}
	// Had the failure been noted, this answer would be logged as "offered again".
	fake.infoErr = nil
	out = agentapi.DescribeResponse{}
	service.describeDeploy(t.Context(), &out)
	if len(lines) != 0 || out.GetDeploy() == nil {
		t.Fatalf("%q %v", lines, out.GetDeploy())
	}
	// Dill's own failure, with the caller still there, is noted as before.
	fake.infoErr = &host.Error{Reason: host.ReasonCancelled}
	service.describeDeploy(t.Context(), &agentapi.DescribeResponse{})
	if len(lines) != 1 || !strings.Contains(lines[0], "not offered for now") {
		t.Fatalf("%q", lines)
	}
}

func TestOurEngineIDIsDills(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		kind      host.EngineKind
		agentKind agentapi.EngineKind
		daemon    string
		root      string
		uid       uint32
	}{
		{host.Docker, agentapi.EngineKind_ENGINE_KIND_DOCKER, "ABCD:EFGH", "", 0},
		{host.Podman, agentapi.EngineKind_ENGINE_KIND_PODMAN, "", "/var/lib/containers/storage", 0},
		{host.Podman, agentapi.EngineKind_ENGINE_KIND_PODMAN, "", "/home/a/.local/share/containers/storage", 1000},
	} {
		want, err := host.EngineIdentity(c.kind, c.daemon, c.root, c.uid)
		if err != nil || engineIdentity(c.agentKind, c.daemon, c.root, c.uid) != want {
			t.Errorf("%s: %q, want %q (%v)", c.kind, engineIdentity(c.agentKind, c.daemon, c.root, c.uid), want, err)
		}
	}
}

func TestRefusalsAreValuesAndOtherFailuresAreErrors(t *testing.T) {
	t.Parallel()
	c, fake, _, dir := deploying(t)
	good := mustUpload(t, c, "app", archive(t, [2]string{"main.pkl", "x"}))
	request := func() *agentapi.PlanRequest {
		return &agentapi.PlanRequest{Request: &agentapi.DeployRequest{
			Action: agentapi.DeployAction_DEPLOY_ACTION_UP, Stack: "app",
			Recipe: &agentapi.DeployRecipe{SnapshotId: good, Entrypoint: "main.pkl", Variables: map[string]string{"A": "b"}},
		}}
	}
	planned, err := c.Plan(t.Context(), request())
	if err != nil || planned.GetPlan().GetDigest() != "digest-1" {
		t.Fatalf("plan: %v %v", planned, err)
	}
	if got := fake.requests[0].Recipe.Root; got != filepath.Join(dir, "app", good) || fake.requests[0].Recipe.Variables["A"] != "b" {
		t.Errorf("root %q", got)
	}

	fake.planErr = &host.Error{Reason: host.ReasonEvaluationFailed, Detail: "line 3", Diagnostics: []host.Diagnostic{{File: "main.pkl", Line: 3, Message: "bad"}}}
	planned, err = c.Plan(t.Context(), request())
	if err != nil || planned.GetRefusal().GetReason() != "evaluation_failed" || planned.GetRefusal().GetDiagnostics()[0].GetLine() != 3 {
		t.Fatalf("refusal: %v %v", planned, err)
	}
	// Dill's reasons are passed on as they are, new ones and ones this agent
	// has never heard of too, each with its detail: a refusal, never a failed call.
	for _, reason := range []string{"secret_unavailable", "data_left_behind", "a_code_from_the_future"} {
		fake.planErr = &host.Error{Reason: host.Reason(reason), Detail: "detail of " + reason}
		planned, err = c.Plan(t.Context(), request())
		if err != nil || planned.GetRefusal().GetReason() != reason || planned.GetRefusal().GetDetail() != "detail of "+reason {
			t.Fatalf("%s: %v %v", reason, planned, err)
		}
	}
	// The job a refusal asks for is its own field, on a plan and on a declined
	// request.
	fake.planErr = &host.Error{Reason: host.ReasonJobRequired, Job: "seed"}
	planned, err = c.Plan(t.Context(), request())
	if err != nil || planned.GetRefusal().GetJob() != "seed" {
		t.Fatalf("job: %v %v", planned, err)
	}
	ended, err := applyEnd(t.Context(), host.Result{RequestID: requestID, Outcome: host.OutcomeDeclined, Reason: host.ReasonJobRequired}, fake.planErr)
	if err != nil || ended.GetResult().GetJob() != "seed" {
		t.Fatalf("declined: %v %v", ended, err)
	}
	// Something that is not Dill's answer is a failed call, never an answer.
	fake.planErr = errors.New("disk on fire")
	_, err = c.Plan(t.Context(), request())
	wantReason(t, err, agentapi.ReasonInternal)

	// A snapshot of another stack, or none, or an unknown action.
	bad := request()
	bad.Request.Stack = "other"
	_, err = c.Plan(t.Context(), bad)
	wantReason(t, err, agentapi.ReasonNotFound)
	bad = request()
	bad.Request.Recipe.SnapshotId = strings.Repeat("0", 32)
	_, err = c.Plan(t.Context(), bad)
	wantReason(t, err, agentapi.ReasonNotFound)
	bad = request()
	bad.Request.Recipe.SnapshotId = "../../etc"
	_, err = c.Plan(t.Context(), bad)
	wantReason(t, err, agentapi.ReasonInvalidArgument)
	bad = request()
	bad.Request.Action = agentapi.DeployAction_DEPLOY_ACTION_UNSPECIFIED
	_, err = c.Plan(t.Context(), bad)
	wantReason(t, err, agentapi.ReasonInvalidArgument)
}

func mustUpload(t *testing.T, c agentapi.HostServiceClient, stack string, data []byte) string {
	t.Helper()
	response, err := uploadSummed(t, c, stack, data)
	if err != nil {
		t.Fatal(err)
	}
	return response.GetSnapshotId()
}

func applyRequest(snapshot, id string) *agentapi.ApplyRequest {
	return &agentapi.ApplyRequest{RequestId: id, Digest: "digest-1", Request: &agentapi.DeployRequest{
		Action: agentapi.DeployAction_DEPLOY_ACTION_UP, Stack: "app",
		Recipe: &agentapi.DeployRecipe{SnapshotId: snapshot, Entrypoint: "main.pkl"},
	}}
}

const requestID = "0123456789abcdef0123456789abcdef"

func TestDroppedApplyStreamDoesNotCancelAndCancelDoes(t *testing.T) {
	t.Parallel()
	c, fake, _, _ := deploying(t)
	snapshot := mustUpload(t, c, "app", archive(t, [2]string{"main.pkl", "x"}))

	ctx, drop := context.WithCancel(t.Context())
	stream, err := c.Apply(ctx, applyRequest(snapshot, requestID))
	if err != nil {
		t.Fatal(err)
	}
	first, err := stream.Recv()
	if err != nil || first.GetEvent().GetKind() != "operation_started" {
		t.Fatalf("first: %v %v", first, err)
	}
	<-fake.started
	drop()
	time.Sleep(300 * time.Millisecond)
	if fake.cancelled.Load() {
		t.Fatal("closing the stream cancelled the operation")
	}
	status, err := c.Status(t.Context(), &agentapi.StatusRequest{RequestId: requestID})
	if err != nil || status.GetAnswer().GetResult().GetOutcome() != "running" {
		t.Fatalf("status after the drop: %v %v", status, err)
	}
	// The same request ID does not start a second run while one is going.
	again, err := c.Apply(t.Context(), applyRequest(snapshot, requestID))
	if err == nil {
		_, err = again.Recv()
	}
	wantReason(t, err, agentapi.ReasonBusy)

	cancelled, err := c.Cancel(t.Context(), &agentapi.CancelRequest{RequestId: requestID})
	if err != nil || cancelled.GetAnswer().GetResult().GetOutcome() != "cancelled" || !fake.cancelled.Load() {
		t.Fatalf("cancel: %v %v", cancelled, err)
	}
	// Once it has ended, Dill's record is the answer.
	done, err := c.Cancel(t.Context(), &agentapi.CancelRequest{RequestId: requestID})
	if err != nil || done.GetAnswer().GetResult().GetOutcome() != "cancelled" {
		t.Fatalf("cancel again: %v %v", done, err)
	}
	gone, err := c.Cancel(t.Context(), &agentapi.CancelRequest{RequestId: strings.Repeat("a", 32)})
	if err != nil || gone.GetAnswer().GetRefusal().GetReason() != "not_found" {
		t.Fatalf("cancel of nothing: %v %v", gone, err)
	}
}

func TestApplyStreamsEventsThenTheResult(t *testing.T) {
	t.Parallel()
	c, fake, _, _ := deploying(t)
	snapshot := mustUpload(t, c, "app", archive(t, [2]string{"main.pkl", "x"}))
	stream, err := c.Apply(t.Context(), applyRequest(snapshot, requestID))
	if err != nil {
		t.Fatal(err)
	}
	<-fake.started
	fake.release <- host.Result{Outcome: host.OutcomeSucceeded, Resources: []host.ResourceResult{
		{Resource: host.Resource{Kind: host.Container, Name: "app-web"}, Verb: host.VerbCreate, State: host.ResourceDone},
	}}
	var kinds []string
	for {
		m, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case m.GetEvent() != nil:
			kinds = append(kinds, "event")
		case m.GetResult() != nil:
			kinds = append(kinds, m.GetResult().GetOutcome())
		default:
			t.Fatalf("unexpected %v", m)
		}
	}
	if strings.Join(kinds, ",") != "event,succeeded" {
		t.Fatalf("stream: %v", kinds)
	}
}

// Dill's record does not keep who said not now, so a caller that lost the
// answer reads it from the agent.
func TestStatusSaysWhoSaidNotNowAfterALostAnswer(t *testing.T) {
	t.Parallel()
	c, fake, _, _ := deploying(t)
	fake.notNow = []host.NotNow{{Service: "web", Job: "idle", Said: "2 are playing"}}
	snapshot := mustUpload(t, c, "app", archive(t, [2]string{"main.pkl", "x"}))
	ctx, drop := context.WithCancel(t.Context())
	if _, err := c.Apply(ctx, applyRequest(snapshot, requestID)); err != nil {
		t.Fatal(err)
	}
	<-fake.started
	drop()
	fake.release <- host.Result{Outcome: host.OutcomeDeclined, Reason: host.ReasonNotNow}
	var got *agentapi.DeployResult
	for end := time.Now().Add(10 * time.Second); len(got.GetNotNow()) == 0 && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		status, err := c.Status(t.Context(), &agentapi.StatusRequest{RequestId: requestID})
		if err != nil {
			t.Fatal(err)
		}
		got = status.GetAnswer().GetResult()
	}
	if no := got.GetNotNow(); len(no) != 1 || no[0].GetService() != "web" || no[0].GetSaid() != "2 are playing" {
		t.Fatalf("%+v", got)
	}
}

// A request Dill refuses before it recorded anything is a refusal, not a result.
func TestApplyRefusedBeforeItWasRecorded(t *testing.T) {
	t.Parallel()
	c, fake, _, _ := deploying(t)
	fake.refuse = &host.Error{Reason: host.ReasonInvalidRequest, Detail: "RequestID is 32 lowercase hexadecimal characters"}
	stream, err := c.Apply(t.Context(), &agentapi.ApplyRequest{RequestId: "bad", Request: &agentapi.DeployRequest{Action: agentapi.DeployAction_DEPLOY_ACTION_STOP, Stack: "app"}})
	if err != nil {
		t.Fatal(err)
	}
	m, err := stream.Recv()
	if err != nil || m.GetRefusal().GetReason() != "invalid_request" {
		t.Fatalf("refusal: %v %v", m, err)
	}
	if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
		t.Fatalf("after the refusal: %v", err)
	}
}

func TestFenceAndAcknowledgeKeepDillsAnswers(t *testing.T) {
	t.Parallel()
	c, _, _, _ := deploying(t)
	fenced, err := c.Fence(t.Context(), &agentapi.FenceRequest{RequestId: requestID})
	if err != nil || fenced.GetAnswer().GetResult().GetOutcome() != "declined" || fenced.GetAnswer().GetResult().GetReason() != "fenced" {
		t.Fatalf("fence: %v %v", fenced, err)
	}
	acknowledged, err := c.Acknowledge(t.Context(), &agentapi.AcknowledgeRequest{RequestId: requestID})
	if err != nil || acknowledged.GetAnswer().GetRefusal().GetReason() != "invalid_request" {
		t.Fatalf("acknowledge: %v %v", acknowledged, err)
	}
	missing, err := c.Status(t.Context(), &agentapi.StatusRequest{RequestId: strings.Repeat("a", 32)})
	if err != nil || missing.GetAnswer().GetRefusal().GetReason() != "not_found" {
		t.Fatalf("status: %v %v", missing, err)
	}
}

// The steps of a request and the last output of what failed reach Brine as Dill
// has them: a step that ended nowhere has no end, and lines that cannot be shown
// are not lines that are missing.
func TestStepsAndFailedOutputKeepDillsAnswers(t *testing.T) {
	t.Parallel()
	c, fake, _, _ := deploying(t)
	at, code := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC), 137
	web := host.Resource{Kind: host.Container, Name: "app-web", Service: "web"}
	fake.results[requestID] = host.Result{RequestID: requestID, Outcome: host.OutcomeRunning, Steps: []host.Step{
		{Kind: host.StepChecking, State: host.StepDone, Start: at, End: at.Add(time.Second)},
		{Kind: host.StepWaiting, Resource: web, State: host.StepFailed, Start: at, End: at, Cause: host.ReasonOutOfMemory, ExitCode: &code},
		{Kind: host.StepReturning, Resource: web, State: host.StepRunning, Start: at},
	}}
	fake.output = map[string][]host.FailedOutput{requestID: {{Resource: web, Lines: []string{"boot"}}, {Resource: web, Unavailable: true}}}

	status, err := c.Status(t.Context(), &agentapi.StatusRequest{RequestId: requestID})
	if err != nil {
		t.Fatal(err)
	}
	steps := status.GetAnswer().GetResult().GetSteps()
	if len(steps) != 3 || steps[0].Resource != nil || steps[0].ExitCode != nil || !steps[0].GetEnd().AsTime().Equal(at.Add(time.Second)) {
		t.Fatalf("steps: %v", steps)
	}
	if s := steps[1]; s.GetCause() != "out_of_memory" || s.GetExitCode() != 137 || s.GetResource().GetService() != "web" || s.GetState() != "failed" {
		t.Fatalf("the failed step: %v", s)
	}
	if s := steps[2]; s.End != nil || s.GetKind() != "returning" || s.GetState() != "running" {
		t.Fatalf("the present step: %v", s)
	}

	said, err := c.FailedOutput(t.Context(), &agentapi.FailedOutputRequest{RequestId: requestID})
	if err != nil || len(said.GetOutputs()) != 2 || said.GetOutputs()[0].GetLines()[0] != "boot" || !said.GetOutputs()[1].GetUnavailable() {
		t.Fatalf("output: %v %v", said, err)
	}
	if other, err := c.FailedOutput(t.Context(), &agentapi.FailedOutputRequest{RequestId: strings.Repeat("a", 32)}); err != nil || len(other.GetOutputs()) != 0 {
		t.Fatalf("another request: %v %v", other, err)
	}
}

func TestSecretCallsKeepDillsAnswers(t *testing.T) {
	t.Parallel()
	c, _, _, _ := deploying(t)
	snapshot := mustUpload(t, c, "app", archive(t, [2]string{"main.pkl", "x"}))
	needs, err := c.SecretRequirements(t.Context(), &agentapi.SecretRequirementsRequest{Stack: "app", Recipe: &agentapi.DeployRecipe{SnapshotId: snapshot, Entrypoint: "main.pkl"}})
	if err != nil || needs.GetGrants().GetItems()[0].GetName() != "token" {
		t.Fatalf("requirements: %v %v", needs, err)
	}
	states, err := c.SecretStatus(t.Context(), &agentapi.SecretStatusRequest{Stack: "app", Grants: needs.GetGrants().GetItems()})
	if err != nil || states.GetStates().GetItems()[0].GetStatus() != "missing" {
		t.Fatalf("status: %v %v", states, err)
	}
	written, err := c.WriteSecret(t.Context(), &agentapi.WriteSecretRequest{Stack: "app", Grant: needs.GetGrants().GetItems()[0], Value: []byte("synthetic")})
	if err != nil || written.GetRefusal().GetReason() != "stack_busy" {
		t.Fatalf("write: %v %v", written, err)
	}
	removed, err := c.RemoveSecret(t.Context(), &agentapi.RemoveSecretRequest{Stack: "app", Name: "token"})
	if err != nil || !removed.GetRemoved() || removed.GetRefusal() != nil {
		t.Fatalf("remove: %v %v", removed, err)
	}
}

func TestSnapshotsAreKeptWhileTheyAreUsed(t *testing.T) {
	t.Parallel()
	c, fake, _, dir := deploying(t)
	one := mustUpload(t, c, "app", archive(t, [2]string{"main.pkl", "one"}))
	again := mustUpload(t, c, "app", archive(t, [2]string{"main.pkl", "one"}))
	two := mustUpload(t, c, "app", archive(t, [2]string{"main.pkl", "two"}))
	if one != again || one == two {
		t.Fatalf("ids %s %s %s", one, again, two)
	}
	// The same bytes under another stack are another snapshot.
	if other := mustUpload(t, c, "web", archive(t, [2]string{"main.pkl", "one"})); other == one {
		t.Fatal("snapshots of two stacks share an ID")
	}
	listed, err := c.ListSnapshots(t.Context(), &agentapi.ListSnapshotsRequest{Stack: "app"})
	if err != nil || len(listed.GetSnapshots()) != 2 {
		t.Fatalf("list: %v %v", listed, err)
	}
	for _, s := range listed.GetSnapshots() {
		if s.GetCurrent() || len(s.GetInUseBy()) != 0 {
			t.Fatalf("nothing deployed yet: %v", s)
		}
	}

	// A running request uses its snapshot: it cannot be removed.
	stream, err := c.Apply(t.Context(), applyRequest(one, requestID))
	if err != nil {
		t.Fatal(err)
	}
	<-fake.started
	listed, _ = c.ListSnapshots(t.Context(), &agentapi.ListSnapshotsRequest{Stack: "app"})
	for _, s := range listed.GetSnapshots() {
		if (s.GetSnapshotId() == one) != (len(s.GetInUseBy()) == 1) {
			t.Fatalf("in use: %v", s)
		}
	}
	_, err = c.RemoveSnapshot(t.Context(), &agentapi.RemoveSnapshotRequest{SnapshotId: one})
	wantReason(t, err, agentapi.ReasonBusy)

	// It changed something, so it is the stack's current one.
	fake.release <- host.Result{Outcome: host.OutcomeSucceeded, Resources: []host.ResourceResult{
		{Resource: host.Resource{Kind: host.Container, Name: "app-web"}, Verb: host.VerbCreate, State: host.ResourceDone},
	}}
	for {
		if _, err := stream.Recv(); err != nil {
			break
		}
	}
	listed, _ = c.ListSnapshots(t.Context(), &agentapi.ListSnapshotsRequest{Stack: "app"})
	for _, s := range listed.GetSnapshots() {
		if s.GetCurrent() != (s.GetSnapshotId() == one) || len(s.GetInUseBy()) != 0 {
			t.Fatalf("current: %v", s)
		}
	}
	_, err = c.RemoveSnapshot(t.Context(), &agentapi.RemoveSnapshotRequest{SnapshotId: one})
	wantReason(t, err, agentapi.ReasonBusy)

	// A request that changed nothing leaves the current snapshot alone.
	second := "fedcba9876543210fedcba9876543210"
	stream, err = c.Apply(t.Context(), applyRequest(two, second))
	if err != nil {
		t.Fatal(err)
	}
	<-fake.started
	fake.release <- host.Result{Outcome: host.OutcomeSucceeded, Resources: []host.ResourceResult{
		{Resource: host.Resource{Kind: host.Container, Name: "app-web"}, Verb: host.VerbNone, State: host.ResourceDone},
	}}
	for {
		if _, err := stream.Recv(); err != nil {
			break
		}
	}
	if _, err := c.RemoveSnapshot(t.Context(), &agentapi.RemoveSnapshotRequest{SnapshotId: two}); err != nil {
		t.Fatalf("removing an unused snapshot: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "app", two)); !os.IsNotExist(err) {
		t.Errorf("the folder is still there: %v", err)
	}
	_, err = c.RemoveSnapshot(t.Context(), &agentapi.RemoveSnapshotRequest{SnapshotId: two})
	wantReason(t, err, agentapi.ReasonNotFound)
	_, err = c.Plan(t.Context(), &agentapi.PlanRequest{Request: applyRequest(two, "").GetRequest()})
	wantReason(t, err, agentapi.ReasonNotFound)
}

func TestUploadRefusesWhatDoesNotMatch(t *testing.T) {
	t.Parallel()
	c, _, _, dir := deploying(t)
	data := archive(t, [2]string{"main.pkl", "x"})
	// No digest, a wrong digest and a bad stack.
	stream, _ := c.UploadProject(t.Context())
	_ = stream.Send(&agentapi.UploadProjectRequest{Part: &agentapi.UploadProjectRequest_Begin{Begin: &agentapi.UploadBegin{Stack: "app"}}})
	_ = stream.Send(&agentapi.UploadProjectRequest{Part: &agentapi.UploadProjectRequest_Chunk{Chunk: data}})
	_, err := stream.CloseAndRecv()
	wantReason(t, err, agentapi.ReasonInvalidArgument)

	stream, _ = c.UploadProject(t.Context())
	_ = stream.Send(&agentapi.UploadProjectRequest{Part: &agentapi.UploadProjectRequest_Begin{Begin: &agentapi.UploadBegin{Stack: "app"}}})
	_ = stream.Send(&agentapi.UploadProjectRequest{Part: &agentapi.UploadProjectRequest_Chunk{Chunk: data}})
	_ = stream.Send(&agentapi.UploadProjectRequest{Part: &agentapi.UploadProjectRequest_End{End: &agentapi.UploadEnd{Sha256: make([]byte, 32)}}})
	_, err = stream.CloseAndRecv()
	wantReason(t, err, agentapi.ReasonInvalidArgument)

	for _, stack := range []string{"", "../x", "a/b", "A"} {
		_, err = uploadSummed(t, c, stack, data)
		wantReason(t, err, agentapi.ReasonInvalidArgument)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != ".incoming" {
			t.Errorf("a refused upload left %s", e.Name())
		}
	}
	left, _ := os.ReadDir(filepath.Join(dir, ".incoming"))
	if len(left) != 0 {
		t.Errorf("a refused upload left %d files in the staging folder", len(left))
	}
}

func TestUnpack(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	refused := map[string][][2]string{
		"parent path":            {{"../x", "y"}},
		"deep parent path":       {{"a/../../x", "y"}},
		"absolute path":          {{"/etc/x", "y"}},
		"hard link":              {{"a", "x"}, {"b", "hard:a"}},
		"device":                 {{"d", "device"}},
		"absolute link":          {{"l", "->/etc/passwd"}},
		"link out":               {{"l", "->../x"}},
		"link out through dir":   {{"d/", ""}, {"d/l", "->../../x"}},
		"link to a folder above": {{"l", "->.."}},
		"chained out":            {{"a", "->b"}, {"b", "->../x"}},
		"link to nothing":        {{"l", "->missing"}},
		"loop":                   {{"a", "->b"}, {"b", "->a"}},
		"self":                   {{"a", "->a"}},
		"empty link":             {{"l", "->"}},
		"twice":                  {{"a", "1"}, {"a", "2"}},
	}
	for name, entries := range refused {
		dest := t.TempDir()
		_, _, _, err := unpack(bytes.NewReader(archive(t, entries...)), dest)
		if agentapi.ReasonOf(err) != agentapi.ReasonInvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A link pointing out, and a file written through it, must not reach outside.
	dest := t.TempDir()
	link := outside
	_, _, _, err := unpack(bytes.NewReader(archive(t, [2]string{"l", "->" + link}, [2]string{"l/secret", "changed"})), dest)
	if agentapi.ReasonOf(err) != agentapi.ReasonInvalidArgument {
		t.Errorf("absolute link and a write through it: %v", err)
	}
	// A relative way out, then a write through it.
	dest = filepath.Join(t.TempDir(), "x", "y")
	if err := os.MkdirAll(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	_, _, _, err = unpack(bytes.NewReader(archive(t, [2]string{"l", "->../.."}, [2]string{"l/escaped", "changed"})), dest)
	if agentapi.ReasonOf(err) != agentapi.ReasonInvalidArgument {
		t.Errorf("a write through a link out: %v", err)
	}
	for _, path := range []string{filepath.Join(outside, "secret"), filepath.Join(filepath.Dir(filepath.Dir(dest)), "escaped"), filepath.Join(filepath.Dir(dest), "escaped")} {
		if data, err := os.ReadFile(path); err == nil && string(data) == "changed" {
			t.Errorf("%s was written through a link", path)
		}
	}

	// What is fine: files, folders, links that stay inside, in any order.
	dest = t.TempDir()
	files, size, _, err := unpack(bytes.NewReader(archive(t,
		[2]string{"./", ""}, [2]string{"app/", ""}, [2]string{"app/main.pkl", "main"},
		[2]string{"current", "->app"}, [2]string{"app/up", "->../current/main.pkl"}, [2]string{"deep/er/file", "x"},
		[2]string{"dir-link", "->deep/er"},
	)), dest)
	if err != nil || files != 2 || size != 5 {
		t.Fatalf("unpack: %d %d %v", files, size, err)
	}
	if data, err := os.ReadFile(filepath.Join(dest, "dir-link", "file")); err != nil || string(data) != "x" {
		t.Errorf("link: %q %v", data, err)
	}
	if info, err := os.Lstat(filepath.Join(dest, "app", "main.pkl")); err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("mode: %v %v", info, err)
	}
}

// Around the project's folder an archive holds modules and nothing else.
func TestUnpackAroundTheProject(t *testing.T) {
	named := func(folder string, entries ...[2]string) io.Reader {
		var b bytes.Buffer
		w := tar.NewWriter(&b)
		if err := errors.Join(w.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, PAXRecords: map[string]string{agentapi.ArchiveFolder: folder}}), w.Flush()); err != nil {
			t.Fatal(err)
		}
		return io.MultiReader(bytes.NewReader(b.Bytes()), bytes.NewReader(archive(t, entries...)))
	}
	recipe, module := [2]string{"apps/blog/compose.pkl", "x"}, [2]string{"shared/web.pkl", "y"}
	dest := t.TempDir()
	if files, _, folder, err := unpack(named("apps/blog", module, recipe, [2]string{"apps/blog/l", "->compose.pkl"}), dest); err != nil || files != 2 || folder != "apps/blog" {
		t.Fatal(files, folder, err)
	}
	for what, archive := range map[string]io.Reader{
		"another stack's file":    named("apps/blog", recipe, [2]string{"apps/wiki/.env", "x"}),
		"a name like the folder":  named("apps/blog", recipe, [2]string{"apps/blog-data/x", "x"}),
		"a link":                  named("apps/blog", recipe, [2]string{"shared/web.pkl", "->../apps/blog/compose.pkl"}),
		"a link to a module":      named("apps/blog", recipe, module, [2]string{"apps/blog/l", "->../../shared/web.pkl"}),
		"a parent path":           named("apps/blog", recipe, [2]string{"../x.pkl", "x"}),
		"an absolute path":        named("apps/blog", recipe, [2]string{"/etc/x.pkl", "x"}),
		"no such folder":          named("apps/blog", module),
		"a folder that is a file": named("shared/web.pkl", module),
		"a folder above":          named("../blog", recipe),
		"an absolute folder":      named("/apps/blog", recipe),
		"a folder not plain":      named("apps//blog", recipe),
		"the top":                 named(".", recipe),
		"an empty folder":         named("", recipe),
	} {
		if _, _, _, err := unpack(archive, t.TempDir()); agentapi.ReasonOf(err) != agentapi.ReasonInvalidArgument {
			t.Errorf("%s: %v", what, err)
		}
	}
}

func TestKeepOpenRetriesUntilItOpens(t *testing.T) {
	old := openRetry
	openRetry = 5 * time.Millisecond
	defer func() { openRetry = old }()
	c, _, service := connect(t)
	var tries atomic.Int32
	watching := make(chan struct{})
	keepOpen(t, service, func(context.Context) (*Deploying, error) {
		if tries.Add(1) < 3 {
			return nil, &host.Error{Reason: host.ReasonEngineUnavailable}
		}
		return &Deploying{Deployer: watched(watching), Snapshots: t.TempDir()}, nil
	})
	<-watching
	if tries.Load() != 3 {
		t.Fatalf("%d tries", tries.Load())
	}
	described, err := c.Describe(t.Context(), &agentapi.DescribeRequest{})
	if err != nil || described.GetDeploy() == nil {
		t.Fatalf("after open: %v %v", described, err)
	}
}

// A read-only host never opens Dill's host package, whose marker would lock a
// hand-run dill out of the engine. It opens once Brine accepts a join command
// with deploy access.
func TestKeepOpenWaitsForDeployAccess(t *testing.T) {
	oldPoll := accessPoll
	accessPoll = 5 * time.Millisecond
	defer func() { accessPoll = oldPoll }()
	var access atomic.Int32
	access.Store(int32(agentapi.Access_ACCESS_READ_ONLY))
	c, _, service := connect(t, func(s *Service) {
		s.Access = func() agentapi.Access { return agentapi.Access(access.Load()) }
	})
	var tries atomic.Int32
	done := make(chan struct{})
	keepOpen(t, service, func(context.Context) (*Deploying, error) {
		tries.Add(1)
		return &Deploying{Deployer: watched(done), Snapshots: t.TempDir()}, nil
	})
	time.Sleep(20 * accessPoll)
	if tries.Load() != 0 {
		t.Fatal("a read-only host opened Dill's host package")
	}
	access.Store(int32(agentapi.Access_ACCESS_DEPLOY))
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("deploy access never opened Dill's host package")
	}
	if tries.Load() != 1 {
		t.Fatalf("%d tries", tries.Load())
	}
	if described, err := c.Describe(t.Context(), &agentapi.DescribeRequest{}); err != nil || described.GetDeploy() == nil {
		t.Fatalf("after open: %v %v", described, err)
	}

	// Stopping while read-only opens nothing.
	access.Store(int32(agentapi.Access_ACCESS_READ_ONLY))
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		KeepOpen(ctx, service, func(context.Context) (*Deploying, error) {
			tries.Add(1)
			return nil, errors.New("opened")
		}, t.Logf)
	}()
	cancel()
	<-stopped
	if tries.Load() != 1 {
		t.Fatal("opened after the agent stopped")
	}
}

// What is not Dill's answer is a failed call. It is never sent as a refusal
// with no reason.
func TestAFailedCallIsNotAnEmptyRefusal(t *testing.T) {
	c, fake, _, _ := deploying(t)
	old := deployReadTimeout
	defer func() { deployReadTimeout = old }()

	fake.statusErr = errors.New("disk on fire")
	for name, call := range map[string]func() error{
		"status": func() error {
			_, err := c.Status(t.Context(), &agentapi.StatusRequest{RequestId: requestID})
			return err
		},
		"acknowledge": func() error {
			_, err := c.Cancel(t.Context(), &agentapi.CancelRequest{RequestId: requestID})
			return err
		},
	} {
		wantReason(t, call(), agentapi.ReasonInternal)
		_ = name
	}

	fake.statusErr = nil
	fake.slow = true
	deployReadTimeout = 50 * time.Millisecond
	_, err := c.Status(t.Context(), &agentapi.StatusRequest{RequestId: requestID})
	wantReason(t, err, agentapi.ReasonEngineUnavailable)
	_, err = c.Fence(t.Context(), &agentapi.FenceRequest{RequestId: requestID})
	_ = err

	// An Apply that ends in a plain error with no record is an error, too.
	fake.refuse = errors.New("disk on fire")
	stream, err := c.Apply(t.Context(), &agentapi.ApplyRequest{RequestId: requestID, Request: &agentapi.DeployRequest{Action: agentapi.DeployAction_DEPLOY_ACTION_STOP, Stack: "app"}})
	if err == nil {
		var m *agentapi.ApplyResponse
		m, err = stream.Recv()
		if err == nil {
			t.Fatalf("a message with no answer: %v", m)
		}
	}
	wantReason(t, err, agentapi.ReasonInternal)
}

// A cancel that finds nothing running asks Dill, which may have a record: the
// request ended a moment ago, or the agent restarted.
func TestCancelOfARequestNotRunningHereReadsDillsRecord(t *testing.T) {
	t.Parallel()
	c, fake, _, _ := deploying(t)
	fake.results[requestID] = host.Result{RequestID: requestID, Stack: "app", Outcome: host.OutcomeSucceeded}
	cancelled, err := c.Cancel(t.Context(), &agentapi.CancelRequest{RequestId: requestID})
	if err != nil || cancelled.GetAnswer().GetResult().GetOutcome() != "succeeded" {
		t.Fatalf("cancel: %v %v", cancelled, err)
	}
}

func TestEnablingDeployClearsWhatACrashLeft(t *testing.T) {
	t.Parallel()
	_, _, service := connect(t)
	dir := t.TempDir()
	stale := filepath.Join(dir, ".incoming", "archive-1")
	if err := os.MkdirAll(filepath.Dir(stale), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	service.EnableDeploy(&Deploying{Deployer: newFakeDeployer(), Snapshots: dir})
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("a leftover upload remains: %v", err)
	}
}

// On SIGTERM the agent cancels running deploys, waits for them, and goes on
// answering reads so that Brine can see how they ended.
func TestShutdownCancelsAndKeepsAnswering(t *testing.T) {
	t.Parallel()
	c, fake, service, _ := deploying(t)
	snapshot := mustUpload(t, c, "app", archive(t, [2]string{"main.pkl", "x"}))
	stream, err := c.Apply(t.Context(), applyRequest(snapshot, requestID))
	if err != nil {
		t.Fatal(err)
	}
	<-fake.started
	if !service.Shutdown(5 * time.Second) {
		t.Fatal("the deploy did not end")
	}
	if !fake.cancelled.Load() {
		t.Fatal("the running deploy was not cancelled")
	}
	for {
		if _, err := stream.Recv(); err != nil {
			break
		}
	}
	status, err := c.Status(t.Context(), &agentapi.StatusRequest{RequestId: requestID})
	if err != nil || status.GetAnswer().GetResult().GetOutcome() != "cancelled" {
		t.Fatalf("status after the drain: %v %v", status, err)
	}
	// New work is refused. Reads and cancels are not.
	refused, err := c.Apply(t.Context(), applyRequest(snapshot, "fedcba9876543210fedcba9876543210"))
	if err == nil {
		_, err = refused.Recv()
	}
	wantReason(t, err, agentapi.ReasonBusy)
	_, err = c.Plan(t.Context(), &agentapi.PlanRequest{Request: applyRequest(snapshot, "").GetRequest()})
	wantReason(t, err, agentapi.ReasonBusy)
	_, err = uploadSummed(t, c, "app", archive(t, [2]string{"main.pkl", "y"}))
	wantReason(t, err, agentapi.ReasonBusy)
	if _, err := c.ListSnapshots(t.Context(), &agentapi.ListSnapshotsRequest{Stack: "app"}); err != nil {
		t.Errorf("list: %v", err)
	}
	if _, err := c.Cancel(t.Context(), &agentapi.CancelRequest{RequestId: requestID}); err != nil {
		t.Errorf("cancel: %v", err)
	}
	if _, err := c.Describe(t.Context(), &agentapi.DescribeRequest{}); err != nil {
		t.Errorf("describe: %v", err)
	}
}

// A deploy that does not end in time is left as Dill records it.
func TestShutdownGivesUpAtItsBound(t *testing.T) {
	t.Parallel()
	c, fake, service, _ := deploying(t)
	fake.ignoreCancel = true
	snapshot := mustUpload(t, c, "app", archive(t, [2]string{"main.pkl", "x"}))
	if _, err := c.Apply(t.Context(), applyRequest(snapshot, requestID)); err != nil {
		t.Fatal(err)
	}
	<-fake.started
	began := time.Now()
	if service.Shutdown(300 * time.Millisecond) {
		t.Fatal("a deploy that ignores cancel ended")
	}
	if took := time.Since(began); took < 250*time.Millisecond || took > 3*time.Second {
		t.Errorf("waited %s", took)
	}
	fake.release <- host.Result{Outcome: host.OutcomeSucceeded}
	// Let it finish before its folder is removed.
	for deadline := time.Now().Add(5 * time.Second); service.operation(requestID) != nil && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
}

// When Brine stops, its own agent takes no new work and lets the running deploy
// finish, rather than cancelling it, and says what it waits for.
func TestDrainLetsTheRunningDeployFinish(t *testing.T) {
	t.Parallel()
	c, fake, service, _ := deploying(t)
	snapshot := mustUpload(t, c, "app", archive(t, [2]string{"main.pkl", "x"}))
	stream, err := c.Apply(t.Context(), applyRequest(snapshot, requestID))
	if err != nil {
		t.Fatal(err)
	}
	<-fake.started
	logged := make(chan string, 4)
	drained := make(chan bool, 1)
	go func() {
		drained <- service.Drain(5*time.Second, func(format string, args ...any) { logged <- fmt.Sprintf(format, args...) })
	}()
	if line := <-logged; !strings.Contains(line, "waiting up to 5s for 1 running deploys") || !strings.Contains(line, "app (request "+requestID+")") {
		t.Fatalf("log: %q", line)
	}
	// New work is refused while it waits.
	refused, err := c.Apply(t.Context(), applyRequest(snapshot, "fedcba9876543210fedcba9876543210"))
	if err == nil {
		_, err = refused.Recv()
	}
	wantReason(t, err, agentapi.ReasonBusy)
	select {
	case <-drained:
		t.Fatal("the drain did not wait for the deploy")
	case <-time.After(100 * time.Millisecond):
	}
	fake.release <- host.Result{Outcome: host.OutcomeSucceeded}
	if !<-drained {
		t.Fatal("the deploy was reported as still running")
	}
	if fake.cancelled.Load() {
		t.Fatal("the running deploy was cancelled")
	}
	for {
		if _, err := stream.Recv(); err != nil {
			break
		}
	}
	status, err := c.Status(t.Context(), &agentapi.StatusRequest{RequestId: requestID})
	if err != nil || status.GetAnswer().GetResult().GetOutcome() != "succeeded" {
		t.Fatalf("status after the drain: %v %v", status, err)
	}
}

// A deploy still running when the drain's wait runs out is cancelled.
func TestDrainCancelsAtItsBound(t *testing.T) {
	t.Parallel()
	c, fake, service, _ := deploying(t)
	snapshot := mustUpload(t, c, "app", archive(t, [2]string{"main.pkl", "x"}))
	if _, err := c.Apply(t.Context(), applyRequest(snapshot, requestID)); err != nil {
		t.Fatal(err)
	}
	<-fake.started
	if service.Drain(200*time.Millisecond, func(string, ...any) {}) {
		t.Fatal("a deploy that did not finish was reported as finished")
	}
	if !service.Shutdown(5 * time.Second) {
		t.Fatal("the cancelled deploy did not end")
	}
	if !fake.cancelled.Load() {
		t.Fatal("the deploy was not cancelled at the bound")
	}
}

// With nothing running, the drain returns at once and logs nothing.
func TestDrainWithNothingRunning(t *testing.T) {
	t.Parallel()
	_, _, service, _ := deploying(t)
	if !service.Drain(time.Minute, func(format string, args ...any) { t.Errorf("logged: "+format, args...) }) {
		t.Fatal("nothing was running")
	}
}

// An agent that owns the stack's bind folder has Dill ship into it on an up, and
// only on an up; one that does not, never asks for shipping.
func TestShipBindsFollowsTheAgentsOwnFolderAndTheUpAction(t *testing.T) {
	t.Parallel()
	for _, owned := range []bool{true, false} {
		c, _, service := connect(t)
		fake, dir := newFakeDeployer(), t.TempDir()
		service.EnableDeploy(&Deploying{Deployer: fake, Snapshots: dir, ShipBinds: owned,
			BindRoot: func(stack string) (string, error) { return filepath.Join(dir, "stacks", stack), nil }})
		good := mustUpload(t, c, "app", archive(t, [2]string{"main.pkl", "x"}))
		for _, action := range []agentapi.DeployAction{agentapi.DeployAction_DEPLOY_ACTION_UP, agentapi.DeployAction_DEPLOY_ACTION_DOWN} {
			if _, err := c.Plan(t.Context(), &agentapi.PlanRequest{Request: &agentapi.DeployRequest{
				Action: action, Stack: "app", Recipe: &agentapi.DeployRecipe{SnapshotId: good, Entrypoint: "main.pkl"},
			}}); err != nil {
				t.Fatal(err)
			}
		}
		up, down := fake.requests[len(fake.requests)-2].Recipe, fake.requests[len(fake.requests)-1].Recipe
		if up.BindRoot != filepath.Join(dir, "stacks", "app") || down.BindRoot != up.BindRoot {
			t.Errorf("bind roots %q %q", up.BindRoot, down.BindRoot)
		}
		if up.ShipBinds != owned || down.ShipBinds {
			t.Errorf("owned=%v: up ships %v, down ships %v", owned, up.ShipBinds, down.ShipBinds)
		}
	}
}

func TestUploadNeverReusesAFolderThatWasWrittenInto(t *testing.T) {
	t.Parallel()
	c, _, _, dir := deploying(t)
	project := archive(t, [2]string{"main.pkl", "one"}, [2]string{"nginx.conf", "server {}"})
	first := mustUpload(t, c, "app", project)
	if again := mustUpload(t, c, "app", project); again != first {
		t.Fatalf("an untouched snapshot is reused: %s %s", first, again)
	}

	// A container bound into the snapshot writes data, and edits a file.
	written := filepath.Join(dir, "app", first)
	if err := os.MkdirAll(filepath.Join(written, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(written, "data", "keep.txt"), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	second := mustUpload(t, c, "app", project)
	if second == first {
		t.Fatal("a folder with a container's data was reused")
	}
	if data, err := os.ReadFile(filepath.Join(written, "data", "keep.txt")); err != nil || string(data) != "data" {
		t.Fatalf("the written folder was changed: %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "app", second, "data")); !os.IsNotExist(err) {
		t.Fatalf("the new snapshot holds the container's data: %v", err)
	}
	for _, name := range []string{"main.pkl", "nginx.conf"} {
		if _, err := os.Stat(filepath.Join(dir, "app", second, name)); err != nil {
			t.Fatalf("the new snapshot lacks %s: %v", name, err)
		}
	}
	// The clean copy is reused from then on.
	if third := mustUpload(t, c, "app", project); third != second {
		t.Fatalf("the clean copy is reused: %s %s", second, third)
	}

	// A file edited in place, with the same size, is also a difference.
	if err := os.WriteFile(filepath.Join(dir, "app", second, "nginx.conf"), []byte("server []"), 0o644); err != nil {
		t.Fatal(err)
	}
	if fourth := mustUpload(t, c, "app", project); fourth == first || fourth == second {
		t.Fatalf("an edited file was not noticed: %s", fourth)
	}
}

// touch changes a stored snapshot the way a container bound into it could.
func touch(t *testing.T, dir, stack, id string, change func(folder string)) {
	t.Helper()
	change(filepath.Join(dir, stack, id))
}

func TestUploadNoticesWhatElseChangedInAStoredSnapshot(t *testing.T) {
	t.Parallel()
	project := archive(t, [2]string{"main.pkl", "one"}, [2]string{"conf/", ""}, [2]string{"conf/app.conf", "a"}, [2]string{"link", "->main.pkl"})
	changes := map[string]func(folder string){
		"a link pointed elsewhere": func(f string) {
			_ = os.Remove(filepath.Join(f, "link"))
			if err := os.Symlink("conf/app.conf", filepath.Join(f, "link")); err != nil {
				t.Fatal(err)
			}
		},
		"a file's permissions": func(f string) {
			if err := os.Chmod(filepath.Join(f, "conf", "app.conf"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"a folder's permissions": func(f string) {
			if err := os.Chmod(filepath.Join(f, "conf"), 0o777); err != nil {
				t.Fatal(err)
			}
		},
		"a folder's sticky bit": func(f string) {
			if err := os.Chmod(filepath.Join(f, "conf"), 0o755|os.ModeSticky); err != nil {
				t.Fatal(err)
			}
		},
		"a second name for a file": func(f string) {
			if err := os.Link(filepath.Join(f, "conf", "app.conf"), filepath.Join(filepath.Dir(f), "outside-name")); err != nil {
				t.Fatal(err)
			}
		},
		"a file replaced by a pipe": func(f string) {
			p := filepath.Join(f, "conf", "app.conf")
			_ = os.Remove(p)
			if err := syscall.Mkfifo(p, 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"a file removed": func(f string) { _ = os.Remove(filepath.Join(f, "conf", "app.conf")) },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			c, _, _, dir := deploying(t)
			first := mustUpload(t, c, "app", project)
			touch(t, dir, "app", first, change)
			if second := mustUpload(t, c, "app", project); second == first {
				t.Fatal("a changed snapshot was reused")
			}
		})
	}
}

func TestUploadStopsAtTheCopyLimit(t *testing.T) {
	t.Parallel()
	c, _, _, dir := deploying(t)
	project := archive(t, [2]string{"main.pkl", "one"})
	seen := map[string]bool{}
	for i := range maxSnapshotCopies {
		id := mustUpload(t, c, "app", project)
		if seen[id] {
			t.Fatalf("copy %d reused %s", i, id)
		}
		seen[id] = true
		touch(t, dir, "app", id, func(f string) {
			if err := os.WriteFile(filepath.Join(f, "log.txt"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		})
	}
	_, err := uploadSummed(t, c, "app", project)
	wantReason(t, err, agentapi.ReasonLimitExceeded)
	entries, _ := os.ReadDir(filepath.Join(dir, "app"))
	folders := 0
	for _, e := range entries {
		if e.IsDir() {
			folders++
		}
	}
	if folders != maxSnapshotCopies {
		t.Errorf("%d folders kept, want %d", folders, maxSnapshotCopies)
	}
}

func TestUploadGoesAroundAFolderItCannotRead(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	c, _, _, dir := deploying(t)
	project := archive(t, [2]string{"main.pkl", "one"}, [2]string{"conf/", ""}, [2]string{"conf/app.conf", "a"})
	first := mustUpload(t, c, "app", project)
	locked := filepath.Join(dir, "app", first, "conf")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	second := mustUpload(t, c, "app", project)
	if second == first {
		t.Fatal("an unreadable snapshot was reused")
	}
}

func TestUploadReplacesOnlyWhatIsNotThere(t *testing.T) {
	t.Parallel()
	c, _, _, dir := deploying(t)
	project := archive(t, [2]string{"main.pkl", "one"})
	sum := sha256.Sum256(project)
	id := snapshotID("app", sum[:], 0)

	// A leftover folder without its metadata is a failed upload: it is replaced.
	left := filepath.Join(dir, "app", id)
	if err := os.MkdirAll(left, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(left, "junk"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := mustUpload(t, c, "app", project); got != id {
		t.Fatalf("id %s, want %s", got, id)
	}
	if _, err := os.Stat(filepath.Join(left, "junk")); !os.IsNotExist(err) {
		t.Errorf("the leftover is still there: %v", err)
	}

	// Metadata that cannot be read is not the same as none: nothing is removed.
	if err := os.WriteFile(filepath.Join(left, "data.txt"), []byte("container data"), 0o644); err != nil {
		t.Fatal(err)
	}
	meta := left + ".json"
	if err := os.Remove(meta); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(meta, 0o700); err != nil { // reading it fails, and not with "does not exist"
		t.Fatal(err)
	}
	_, err := uploadSummed(t, c, "app", project)
	wantReason(t, err, agentapi.ReasonInternal)
	if data, err := os.ReadFile(filepath.Join(left, "data.txt")); err != nil || string(data) != "container data" {
		t.Fatalf("the folder was touched: %q %v", data, err)
	}
}

// An update reaches Dill as an up that always pulls and recreates nothing more.
func TestHostRequestCarriesTheUpdatesPullPolicy(t *testing.T) {
	t.Parallel()
	got, err := (&Service{}).hostRequest(&Deploying{}, &agentapi.DeployRequest{Action: agentapi.DeployAction_DEPLOY_ACTION_UP, Stack: "app", Pull: agentapi.PullPolicy_PULL_POLICY_ALWAYS})
	if err != nil || got.Action != host.Up || got.Pull != host.PullAlways || got.ForceRecreate {
		t.Fatalf("%+v %v", got, err)
	}
}

// Power loss can leave a snapshot's metadata cut off. A new upload of the same
// project replaces it, and still removes nothing from a folder that differs.
func TestUploadReplacesADamagedCopy(t *testing.T) {
	t.Parallel()
	c, _, _, dir := deploying(t)
	project := archive(t, [2]string{"main.pkl", "one"})
	id := mustUpload(t, c, "app", project)
	folder := filepath.Join(dir, "app", id)
	damage := func() {
		if err := os.WriteFile(folder+".json", []byte(`{"dige`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	damage()
	if got := mustUpload(t, c, "app", project); got != id {
		t.Fatalf("id %s, want %s", got, id)
	}
	if meta, err := readMeta(folder); err != nil || meta.Digest == "" {
		t.Fatal("metadata not replaced:", err)
	}
	damage()
	if err := os.WriteFile(filepath.Join(folder, "data.txt"), []byte("container data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := mustUpload(t, c, "app", project); got == id {
		t.Fatal("a folder that differs was reused")
	}
	if data, err := os.ReadFile(filepath.Join(folder, "data.txt")); err != nil || string(data) != "container data" {
		t.Fatalf("the folder was touched: %q %v", data, err)
	}
}

// Which snapshot is current cannot be told from a damaged record, so nothing
// is removed and nothing is listed as unused.
func TestSnapshotsAreKeptWhenTheirStateCannotBeRead(t *testing.T) {
	t.Parallel()
	c, _, _, dir := deploying(t)
	id := mustUpload(t, c, "app", archive(t, [2]string{"main.pkl", "one"}))
	if err := os.WriteFile(filepath.Join(dir, "app", "state.json"), []byte(`{"current":`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := c.RemoveSnapshot(t.Context(), &agentapi.RemoveSnapshotRequest{SnapshotId: id})
	wantReason(t, err, agentapi.ReasonInternal)
	if _, err := os.Stat(filepath.Join(dir, "app", id)); err != nil {
		t.Errorf("the snapshot is gone: %v", err)
	}
	_, err = c.ListSnapshots(t.Context(), &agentapi.ListSnapshotsRequest{Stack: "app"})
	wantReason(t, err, agentapi.ReasonInternal)
}

// A stack with a damaged record still deploys, and no snapshot can be removed
// until an up of the whole stack succeeds: then its snapshot is the current one.
func TestADamagedStateIsKnownAgainAfterADeploy(t *testing.T) {
	t.Parallel()
	c, fake, service, dir := deploying(t)
	one := mustUpload(t, c, "app", archive(t, [2]string{"main.pkl", "one"}))
	two := mustUpload(t, c, "app", archive(t, [2]string{"main.pkl", "two"}))
	record := filepath.Join(dir, "app", "state.json")
	if err := os.WriteFile(record, []byte(`{"current":`), 0o600); err != nil {
		t.Fatal(err)
	}
	kept := func(when string) {
		t.Helper()
		for _, id := range []string{one, two} {
			_, err := c.RemoveSnapshot(t.Context(), &agentapi.RemoveSnapshotRequest{SnapshotId: id})
			wantReason(t, err, agentapi.ReasonInternal)
		}
		if _, err := c.ListSnapshots(t.Context(), &agentapi.ListSnapshotsRequest{Stack: "app"}); err == nil {
			t.Fatalf("%s: the snapshots are listed as if it were known which is used", when)
		}
	}
	apply := func(n int, services []string, result host.Result) {
		t.Helper()
		request := applyRequest(two, fmt.Sprintf("%032x", n))
		request.Request.Services = services
		stream, err := c.Apply(t.Context(), request)
		if err != nil {
			t.Fatal(err)
		}
		<-fake.started
		kept("while it runs")
		fake.release <- result
		for err == nil {
			_, err = stream.Recv()
		}
	}
	created := []host.ResourceResult{{Resource: host.Resource{Kind: host.Container, Name: "app-web"}, Verb: host.VerbCreate, State: host.ResourceDone}}
	apply(1, nil, host.Result{Outcome: host.OutcomeFailed, Reason: host.ReasonEngineError, Resources: created})
	kept("after a failure")
	apply(2, []string{"web"}, host.Result{Outcome: host.OutcomeSucceeded, Resources: created})
	kept("after an up of one service")

	// Another request of the stack that runs meanwhile keeps its snapshot.
	other := fmt.Sprintf("%032x", 9)
	if !service.startOperation(other, &operation{stack: "app", snapshot: one}) {
		t.Fatal("not started")
	}
	apply(3, nil, host.Result{Outcome: host.OutcomeSucceeded})
	for _, id := range []string{one, two} {
		_, err := c.RemoveSnapshot(t.Context(), &agentapi.RemoveSnapshotRequest{SnapshotId: id})
		wantReason(t, err, agentapi.ReasonBusy)
	}
	service.endOperation(other)
	if _, err := c.RemoveSnapshot(t.Context(), &agentapi.RemoveSnapshotRequest{SnapshotId: one}); err != nil {
		t.Fatal("the one no longer used:", err)
	}
	_, err := c.RemoveSnapshot(t.Context(), &agentapi.RemoveSnapshotRequest{SnapshotId: two})
	wantReason(t, err, agentapi.ReasonBusy)
}
