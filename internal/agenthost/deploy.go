package agenthost

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
)

// Deployer is the part of Dill's host package the agent calls. *host.Host is one.
type Deployer interface {
	Info(context.Context) (host.Info, error)
	Plan(context.Context, host.Request) (host.Plan, error)
	Apply(context.Context, host.ApplyRequest, func(host.Event)) (host.Result, error)
	Status(context.Context, string) (host.Result, error)
	FailedOutput(requestID string) []host.FailedOutput
	Fence(context.Context, string) (host.Result, error)
	Acknowledge(context.Context, string) (host.Result, error)
	SecretRequirements(context.Context, string, host.Recipe) ([]host.SecretGrant, error)
	SecretStatus(context.Context, string, []host.SecretGrant) ([]host.SecretState, error)
	WriteSecret(context.Context, string, host.SecretGrant, []byte) error
	RemoveSecret(context.Context, string, string) (bool, error)
	Snapshots(context.Context, string) ([]host.SnapshotRecord, error)
	KeptImages(context.Context) (map[string]host.ImageUse, error)
	HoldImages(context.Context) (map[string]host.ImageUse, func(), error)
	HoldApplies() (func(), error)
	KeptContainers(context.Context, string) ([]host.KeptContainer, error)
	RemoveKept(context.Context, string, []string) ([]string, error)
	Jobs(context.Context, string) (host.JobList, error)
	JobRuns(context.Context, string, string) ([]host.JobRunRecord, error)
	JobLog(context.Context, string, string, string) (string, host.JobLogState, error)
	StopJobRun(context.Context, string, string, string) error
	WatchJobs(context.Context) error
}

// Deploying is what the agent needs to deploy. It is set once Dill's host
// package has opened, which waits for the engine and so can fail for as long as
// the engine is down.
type Deploying struct {
	Deployer Deployer
	// Snapshots is the root folder of uploaded projects. Its path is the same
	// inside the agent's container as on the host, so that a bind mount in a
	// recipe means the same to the engine.
	Snapshots string
	// BindRoot is the folder a stack's relative bind mounts resolve against,
	// from the agent's own configuration, never from a request. It must stay
	// the same from one upload to the next, so that a redeploy keeps the data.
	// Nil leaves relative bind mounts inside the uploaded snapshot.
	BindRoot func(stack string) (string, error)
	// BindPath is the path BindRoot answers with, without making the folder. It
	// is set with BindRoot, and drafts are not planned where only one is.
	BindPath func(stack string) (string, error)
	// ShipBinds has Dill put the files an up's services bind relatively, and the
	// folders for their data, into BindRoot before it changes a container. Set
	// it only where BindRoot is the agent's own folder for the stack, so that
	// the uploaded project is the source of those files; where BindRoot is the
	// stack's own project folder there is nothing to ship.
	ShipBinds bool
	// Mover moves stacks with their data. Nil leaves that out.
	Mover Mover
	// Files reads stacks' data. Nil leaves that out.
	Files FileReader
	// Storage checks storage that containers do not start without. Nil leaves
	// that out.
	Storage StorageChecker
}

// deployState is what the agent has once it can deploy.
type deployState struct {
	mu       sync.Mutex
	deploy   *Deploying
	running  map[string]*operation // by request ID
	moves    map[*operation]struct{}
	draining bool // the agent is stopping: nothing new starts
	uploads  counter
	drafts   counter
	// files holds the one listing or read of stacks' data that runs.
	files chan struct{}
	// unoffered is why Describe last left deploying out, or "".
	unoffered string
	snapshot  sync.Mutex // one change to the snapshot folders at a time
	// saidNo is who said not now to a request, which Dill's record does not
	// keep, for a caller that lost the answer. saidOrder has the oldest first.
	saidNo    map[string][]*agentapi.NotNow
	saidOrder []string
}

// maxSaidNo bounds the requests that saidNo keeps.
const maxSaidNo = 64

// keepSaidNo remembers who declined the request with err, if anyone did.
func (s *Service) keepSaidNo(id string, err error) {
	declined, ok := errors.AsType[*host.Error](err)
	if !ok || len(declined.NotNow) == 0 {
		return
	}
	d := &s.deploying
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.saidNo == nil {
		d.saidNo = map[string][]*agentapi.NotNow{}
	}
	if len(d.saidOrder) == maxSaidNo {
		delete(d.saidNo, d.saidOrder[0])
		d.saidOrder = d.saidOrder[1:]
	}
	d.saidNo[id], d.saidOrder = notNowMessages(declined.NotNow), append(d.saidOrder, id)
}

func notNowMessages(said []host.NotNow) (out []*agentapi.NotNow) {
	for _, n := range said {
		out = append(out, &agentapi.NotNow{Service: n.Service, Job: n.Job, CheckFailed: n.CheckFailed, Said: n.Said})
	}
	return out
}

// operation is an Apply that is running. Closing the stream that asked for it
// does not stop it, because a lost connection looks the same.
type operation struct {
	cancel   context.CancelFunc
	done     chan struct{}
	snapshot string // snapshot ID the request uses, or ""
	stack    string
	whole    bool   // an up of all the stack's services
	move     string // the move whose data the call copies, or ""
}

// EnableDeploy lets the agent deploy. Describe lists FEATURE_DEPLOY only after
// this, and only for an agent that was allowed deploy access.
func (s *Service) EnableDeploy(d *Deploying) {
	// What a crash left of an upload. Nothing can be uploading before this.
	_ = os.RemoveAll(filepath.Join(d.Snapshots, ".incoming"))
	s.deploying.mu.Lock()
	defer s.deploying.mu.Unlock()
	s.deploying.deploy = d
	if s.deploying.files == nil {
		s.deploying.files = make(chan struct{}, 1)
	}
}

// deployer returns what deploys, or refuses the call with a reason that says
// why: unsupported when this agent has no deploying at all, unavailable while
// Dill's host package has not opened yet.
func (s *Service) deployer() (*Deploying, error) {
	s.deploying.mu.Lock()
	defer s.deploying.mu.Unlock()
	if s.deploying.deploy == nil {
		return nil, agentapi.NewError(agentapi.ReasonEngineUnavailable, "this agent cannot deploy yet")
	}
	return s.deploying.deploy, nil
}

// deployReadTimeout bounds a call that only reads or evaluates. Tests shorten it.
var deployReadTimeout = 2 * time.Minute

const maxOperations = 16

// describeDeploy fills in what Describe says about deploying: nothing, unless
// this agent may deploy and Dill's host package answers.
func (s *Service) describeDeploy(ctx context.Context, out *agentapi.DescribeResponse) {
	if s.Access() != agentapi.Access_ACCESS_DEPLOY {
		return
	}
	d, err := s.deployer()
	if err != nil {
		return
	}
	info, err := d.Deployer.Info(ctx)
	if err != nil && ctx.Err() != nil {
		// The caller left while Dill asked, which says nothing about the engine:
		// what the last answer said of it stands, and nobody reads this one.
		return
	}
	s.noteOffer(err)
	if err != nil {
		return
	}
	out.Deploy = &agentapi.DeployInfo{SecretFiles: info.SecretFiles}
	out.Features = append(out.Features, agentapi.Feature_FEATURE_DEPLOY)
	// Dill and Brine must agree on which engine this is.
	if out.Engine != nil && info.EngineID != "" {
		if out.Engine.Id != info.EngineID && s.Logf != nil {
			s.Logf("the agent and Dill name this engine differently; using Dill's")
		}
		out.Engine.Id = info.EngineID
	}
}

// noteOffer logs when Describe stops offering deploys because Dill could not
// ask the engine, and when it offers them again: Brine then refuses requests as
// not ready, and nothing else says why. It is logged once per change, since
// Describe is asked often. Dill's errors name a reason and never hold a value.
func (s *Service) noteOffer(err error) {
	why := ""
	if err != nil {
		why = err.Error()
		var failure *host.Error
		if errors.As(err, &failure) && failure.Detail != "" {
			why += ": " + strings.Join(strings.Fields(failure.Detail), " ")
		}
	}
	s.deploying.mu.Lock()
	was := s.deploying.unoffered
	s.deploying.unoffered = why
	s.deploying.mu.Unlock()
	switch {
	case s.Logf == nil || why == was:
	case why == "":
		s.Logf("deploying is offered again")
	default:
		s.Logf("deploying is not offered for now: Dill could not ask the engine: %s", why)
	}
}

func (s *Service) Plan(ctx context.Context, in *agentapi.PlanRequest) (*agentapi.PlanResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	if err := s.stopping(); err != nil {
		return nil, err
	}
	request, err := s.hostRequest(d, in.GetRequest())
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, deployReadTimeout)
	defer cancel()
	plan, err := d.Deployer.Plan(ctx, request)
	if err != nil {
		refusal, callErr := refusalOf(ctx, err)
		if callErr != nil {
			return nil, callErr
		}
		return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: refusal}}, nil
	}
	refusal, err := s.ownRefusal(ctx, request, func() (host.Plan, error) { return plan, nil })
	if err != nil {
		return nil, err
	}
	if refusal != nil {
		return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: refusal}}, nil
	}
	if request.Recipe != nil {
		s.refuseUnseen(ctx, request.Recipe.BindRoot, &plan)
	}
	return fit(&agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Plan{Plan: planMessage(plan)}})
}

// Apply runs a reviewed request on a context of its own, which only Cancel and
// the agent ending can end. The stream is how the caller watches.
func (s *Service) Apply(in *agentapi.ApplyRequest, stream agentapi.HostService_ApplyServer) error {
	d, err := s.deployer()
	if err != nil {
		return err
	}
	request, err := s.hostRequest(d, in.GetRequest())
	if err != nil {
		return err
	}
	cause, err := askedCause(in.GetCause())
	if err != nil {
		return err
	}
	// A request can be sent without a Plan having been asked of this agent.
	planning, stopPlanning := context.WithTimeout(stream.Context(), deployReadTimeout)
	defer stopPlanning()
	refusal, err := s.ownRefusal(planning, request, func() (host.Plan, error) { return d.Deployer.Plan(planning, request) })
	if err != nil {
		if refusal, err = refusalOf(planning, err); err != nil {
			return err
		}
	}
	if refusal != nil {
		return stream.Send(&agentapi.ApplyResponse{Part: &agentapi.ApplyResponse_Refusal{Refusal: refusal}})
	}
	// An automatic deploy applies without a person having seen the checks.
	if refusal := s.unseenRefusal(stream.Context(), d, request); refusal != nil {
		return stream.Send(&agentapi.ApplyResponse{Part: &agentapi.ApplyResponse_Refusal{Refusal: refusal}})
	}
	id := in.GetRequestId()
	op := &operation{done: make(chan struct{}), snapshot: in.GetRequest().GetRecipe().GetSnapshotId(), stack: request.Stack,
		whole: request.Action == host.Up && len(request.Services) == 0}
	ctx, cancel := context.WithCancel(context.WithoutCancel(stream.Context()))
	op.cancel = cancel
	if !s.startOperation(id, op) {
		cancel()
		return agentapi.NewError(agentapi.ReasonBusy, "that request is running, too many are, or the agent is stopping")
	}
	if err := s.beginSnapshotUse(d, op, id); err != nil {
		s.endOperation(id)
		cancel()
		return err
	}
	events := make(chan host.Event, 256)
	type finished struct {
		result host.Result
		err    error
	}
	end := make(chan finished, 1)
	go func() {
		defer close(op.done)
		defer s.endOperation(id)
		defer cancel()
		s.imagesChanged()
		defer s.imagesChanged()
		result, err := d.Deployer.Apply(ctx, host.ApplyRequest{RequestID: id, Request: request, Digest: in.GetDigest(), Logins: hostLogins(in.GetLogins()),
			// Dill refuses each where the request cannot take it, and too much.
			StopRuns: in.GetStopRuns(), Cause: cause, Actor: in.GetActor(), StopAnyway: in.GetStopAnyway()}, func(e host.Event) {
			select {
			case events <- e:
			default: // a caller that falls behind misses events; seq shows the gap
			}
		})
		s.endSnapshotUse(d, op, id, result)
		s.keepSaidNo(id, err)
		end <- finished{result, err}
	}()
	for {
		select {
		case e := <-events:
			if err := stream.Send(&agentapi.ApplyResponse{Part: &agentapi.ApplyResponse_Event{Event: eventMessage(e)}}); err != nil {
				return err
			}
		case f := <-end:
			// Apply has returned, so every event it made is queued.
			for drained := false; !drained; {
				select {
				case e := <-events:
					if err := stream.Send(&agentapi.ApplyResponse{Part: &agentapi.ApplyResponse_Event{Event: eventMessage(e)}}); err != nil {
						return err
					}
				default:
					drained = true
				}
			}
			end, err := applyEnd(stream.Context(), f.result, f.err)
			if err != nil {
				return err
			}
			return stream.Send(end)
		case <-stream.Context().Done():
			// The operation goes on. Brine reads Status.
			return stream.Context().Err()
		}
	}
}

// applyEnd is the last message of an Apply: Dill's record when there is one, and
// its refusal when the request was never recorded. An error that is neither is a
// failed call, never an answer.
func applyEnd(ctx context.Context, result host.Result, err error) (*agentapi.ApplyResponse, error) {
	if result.RequestID != "" {
		message := resultMessage(result)
		var declined *host.Error
		// The same of one that failed in its checks: no resource says why.
		inChecks := result.Outcome == host.OutcomeFailed && !slices.ContainsFunc(result.Resources, func(r host.ResourceResult) bool { return r.State != host.ResourceNotAttempted })
		if (result.Outcome == host.OutcomeDeclined || inChecks) && errors.As(err, &declined) {
			message.Detail, message.Checks, message.Job = declined.Detail, checkMessages(declined.Checks), declined.Job
			message.NotNow = notNowMessages(declined.NotNow)
		}
		return &agentapi.ApplyResponse{Part: &agentapi.ApplyResponse_Result{Result: message}}, nil
	}
	refusal, callErr := refusalOf(ctx, err)
	if callErr != nil {
		return nil, callErr
	}
	return &agentapi.ApplyResponse{Part: &agentapi.ApplyResponse_Refusal{Refusal: refusal}}, nil
}

func (s *Service) startOperation(id string, op *operation) bool {
	s.deploying.mu.Lock()
	defer s.deploying.mu.Unlock()
	if s.deploying.running == nil {
		s.deploying.running = map[string]*operation{}
	}
	if _, running := s.deploying.running[id]; running || len(s.deploying.running) >= maxOperations || s.deploying.draining {
		return false
	}
	s.deploying.running[id] = op
	return true
}

func (s *Service) endOperation(id string) {
	s.deploying.mu.Lock()
	defer s.deploying.mu.Unlock()
	delete(s.deploying.running, id)
}

func (s *Service) operation(id string) *operation {
	s.deploying.mu.Lock()
	defer s.deploying.mu.Unlock()
	return s.deploying.running[id]
}

// Cancel asks a running Apply to stop, by Dill's rules for cancelling, and
// answers with the record. Closing the Apply stream never gets here.
func (s *Service) Cancel(ctx context.Context, in *agentapi.CancelRequest) (*agentapi.CancelResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	op := s.operation(in.GetRequestId())
	if op == nil {
		// Not running here: it ended a moment ago, or the agent restarted. Dill
		// says what it has recorded, or that it has nothing.
		answer, err := s.record(ctx, in.GetRequestId(), d.Deployer.Status)
		if err != nil {
			return nil, err
		}
		return &agentapi.CancelResponse{Answer: answer}, nil
	}
	op.cancel()
	// Dill finishes what it started, which can take a while: answer with the
	// record as it is when it has ended or when the wait does.
	select {
	case <-op.done:
	case <-time.After(10 * time.Second):
	case <-ctx.Done():
	}
	answer, err := s.record(ctx, in.GetRequestId(), d.Deployer.Status)
	if err != nil {
		return nil, err
	}
	return &agentapi.CancelResponse{Answer: answer}, nil
}

func (s *Service) Status(ctx context.Context, in *agentapi.StatusRequest) (*agentapi.StatusResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	answer, err := s.record(ctx, in.GetRequestId(), d.Deployer.Status)
	if err != nil {
		return nil, err
	}
	if result := answer.GetResult(); result.GetReason() == string(host.ReasonNotNow) {
		s.deploying.mu.Lock()
		result.NotNow = s.deploying.saidNo[in.GetRequestId()]
		s.deploying.mu.Unlock()
	}
	return &agentapi.StatusResponse{Answer: answer}, nil
}

func (s *Service) FailedOutput(_ context.Context, in *agentapi.FailedOutputRequest) (*agentapi.FailedOutputResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	out := &agentapi.FailedOutputResponse{}
	for _, o := range d.Deployer.FailedOutput(in.GetRequestId()) {
		out.Outputs = append(out.Outputs, &agentapi.FailedOutput{Resource: resourceMessage(o.Resource), Lines: o.Lines, Unavailable: o.Unavailable})
	}
	return out, nil
}

func (s *Service) Fence(ctx context.Context, in *agentapi.FenceRequest) (*agentapi.FenceResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	answer, err := s.record(ctx, in.GetRequestId(), d.Deployer.Fence)
	if err != nil {
		return nil, err
	}
	return &agentapi.FenceResponse{Answer: answer}, nil
}

func (s *Service) Acknowledge(ctx context.Context, in *agentapi.AcknowledgeRequest) (*agentapi.AcknowledgeResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	answer, err := s.record(ctx, in.GetRequestId(), d.Deployer.Acknowledge)
	if err != nil {
		return nil, err
	}
	return &agentapi.AcknowledgeResponse{Answer: answer}, nil
}

// record answers a call about one request with Dill's record or its refusal. A
// failure that is not Dill's answer is returned as a failed call.
func (s *Service) record(ctx context.Context, id string, call func(context.Context, string) (host.Result, error)) (*agentapi.RecordAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, deployReadTimeout)
	defer cancel()
	result, err := call(ctx, id)
	if err != nil {
		refusal, callErr := refusalOf(ctx, err)
		if callErr != nil {
			return nil, callErr
		}
		return &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Refusal{Refusal: refusal}}, nil
	}
	return &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: resultMessage(result)}}, nil
}

// refusalOf turns what Dill returned into a Refusal. An error that is not
// Dill's, or a context that ended, is a failed call instead, never a refusal:
// the caller must not read it as an answer.
func refusalOf(ctx context.Context, err error) (*agentapi.Refusal, error) {
	var refusal *host.Error
	if !errors.As(err, &refusal) {
		if ctx.Err() != nil {
			return nil, ctxError(ctx)
		}
		return nil, agentapi.NewError(agentapi.ReasonInternal, "the agent could not complete this")
	}
	out := &agentapi.Refusal{Reason: string(refusal.Reason), Detail: refusal.Detail, BlockingRequestId: refusal.BlockingRequestID, MoveId: refusal.MoveID, Job: refusal.Job, Checks: checkMessages(refusal.Checks), DataUnknown: unknownMessages(refusal.DataUnknown), Held: heldMessages(refusal.Held)}
	for _, secret := range refusal.Secrets {
		out.Secrets = append(out.Secrets, secretStateMessage(secret))
	}
	for _, d := range refusal.Diagnostics {
		out.Diagnostics = append(out.Diagnostics, &agentapi.Diagnostic{File: d.File, Line: uint32(max(d.Line, 0)), Column: uint32(max(d.Column, 0)), Message: d.Message})
	}
	return out, nil
}

func ctxError(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return agentapi.NewError(agentapi.ReasonEngineUnavailable, "the agent did not finish in time")
	}
	return agentapi.NewError(agentapi.ReasonInternal, "the call was cancelled")
}

// stopping refuses what would start new work while the agent drains.
func (s *Service) stopping() error {
	s.deploying.mu.Lock()
	defer s.deploying.mu.Unlock()
	if s.deploying.draining {
		return agentapi.NewError(agentapi.ReasonBusy, "the agent is stopping")
	}
	return nil
}

// Drain is what Brine's own agent does when Brine stops. Like Shutdown it takes
// no new uploads, plans or applies, but it lets the running applies finish, for
// no longer than wait, and logs what it waits for. Those still running then are
// cancelled, as Shutdown cancels them, and left as Dill records them. It returns
// whether every operation finished. A copy of a move is cancelled at once: it
// can take hours, and starts again without harm.
func (s *Service) Drain(wait time.Duration, logf func(format string, args ...any)) bool {
	s.deploying.mu.Lock()
	s.deploying.draining = true
	copies := s.deploying.cancelMoves()
	running := make([]*operation, 0, len(s.deploying.running))
	names := make([]string, 0, len(s.deploying.running))
	for id, op := range s.deploying.running {
		running = append(running, op)
		names = append(names, fmt.Sprintf("%s (request %s)", op.stack, id))
	}
	s.deploying.mu.Unlock()
	limit := time.After(wait)
	for _, op := range copies {
		select {
		case <-op.done:
		case <-limit:
			return false
		}
	}
	if len(running) == 0 {
		return true
	}
	sort.Strings(names)
	logf("Brine is stopping: waiting up to %s for %d running deploys to finish: %s", wait, len(running), strings.Join(names, ", "))
	for _, op := range running {
		select {
		case <-op.done:
		case <-limit:
			for _, op := range running {
				op.cancel()
			}
			return false
		}
	}
	logf("Brine is stopping: the running deploys finished")
	return true
}

// Shutdown is what the agent does on SIGTERM. It stops taking uploads, plans and
// applies, cancels the running applies, so that Dill sees the step in flight
// through and starts no new one, and waits for them, but no longer than wait.
// One still running then is left as Dill records it, which is unknown. Status,
// Cancel, ListSnapshots and Describe keep answering, so Brine can read what
// happened. It returns whether every operation ended.
func (s *Service) Shutdown(wait time.Duration) bool {
	s.deploying.mu.Lock()
	s.deploying.draining = true
	running := s.deploying.cancelMoves()
	for _, op := range s.deploying.running {
		running = append(running, op)
	}
	s.deploying.mu.Unlock()
	for _, op := range running {
		op.cancel()
	}
	limit := time.After(wait)
	for _, op := range running {
		select {
		case <-op.done:
		case <-limit:
			return false
		}
	}
	return true
}
