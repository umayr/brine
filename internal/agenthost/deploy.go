package agenthost

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/umayr/dill/host"

	"github.com/umayr/brine/internal/agentapi"
)

// Deployer is the part of Dill's host package the agent calls. *host.Host is one.
type Deployer interface {
	Info(context.Context) (host.Info, error)
	Plan(context.Context, host.Request) (host.Plan, error)
	Apply(context.Context, host.ApplyRequest, func(host.Event)) (host.Result, error)
	Status(context.Context, string) (host.Result, error)
	Fence(context.Context, string) (host.Result, error)
	Acknowledge(context.Context, string) (host.Result, error)
	SecretRequirements(context.Context, string, host.Recipe) ([]host.SecretGrant, error)
	SecretStatus(context.Context, string, []host.SecretGrant) ([]host.SecretState, error)
	WriteSecret(context.Context, string, host.SecretGrant, []byte) error
	RemoveSecret(context.Context, string, string) (bool, error)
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
}

// deployState is what the agent has once it can deploy.
type deployState struct {
	mu       sync.Mutex
	deploy   *Deploying
	running  map[string]*operation // by request ID
	uploads  counter
	snapshot sync.Mutex // one change to the snapshot folders at a time
}

// operation is an Apply that is running. Closing the stream that asked for it
// does not stop it, because a lost connection looks the same.
type operation struct {
	cancel   context.CancelFunc
	done     chan struct{}
	snapshot string // snapshot ID the request uses, or ""
	stack    string
}

// EnableDeploy lets the agent deploy. Describe lists FEATURE_DEPLOY only after
// this, and only for an agent that was allowed deploy access.
func (s *Service) EnableDeploy(d *Deploying) {
	s.deploying.mu.Lock()
	defer s.deploying.mu.Unlock()
	s.deploying.deploy = d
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

const (
	deployReadTimeout = 2 * time.Minute
	maxOperations     = 16
)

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
	if err != nil || info.API == "" {
		return
	}
	actions := make([]string, 0, len(info.Actions))
	for _, action := range info.Actions {
		actions = append(actions, string(action))
	}
	out.Deploy = &agentapi.DeployInfo{Api: info.API, Actions: actions, SecretFiles: info.SecretFiles}
	out.Features = append(out.Features, agentapi.Feature_FEATURE_DEPLOY)
	// Dill and Brine must agree on which engine this is.
	if out.Engine != nil && info.EngineID != "" {
		out.Engine.Id = info.EngineID
	}
}

func (s *Service) Plan(ctx context.Context, in *agentapi.PlanRequest) (*agentapi.PlanResponse, error) {
	d, err := s.deployer()
	if err != nil {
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
	id := in.GetRequestId()
	op := &operation{done: make(chan struct{}), snapshot: in.GetRequest().GetRecipe().GetSnapshotId(), stack: request.Stack}
	ctx, cancel := context.WithCancel(context.WithoutCancel(stream.Context()))
	op.cancel = cancel
	if !s.startOperation(id, op) {
		cancel()
		return agentapi.NewError(agentapi.ReasonBusy, "that request is running or too many are")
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
		result, err := d.Deployer.Apply(ctx, host.ApplyRequest{RequestID: id, Request: request, Digest: in.GetDigest()}, func(e host.Event) {
			select {
			case events <- e:
			default: // a caller that falls behind misses events; seq shows the gap
			}
		})
		s.endSnapshotUse(d, op, id, result)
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
			return stream.Send(applyEnd(stream.Context(), f.result, f.err))
		case <-stream.Context().Done():
			// The operation goes on. Brine reads Status.
			return stream.Context().Err()
		}
	}
}

// applyEnd is the last message of an Apply: Dill's record when there is one, and
// its refusal when the request was never recorded.
func applyEnd(ctx context.Context, result host.Result, err error) *agentapi.ApplyResponse {
	if result.RequestID != "" {
		return &agentapi.ApplyResponse{Part: &agentapi.ApplyResponse_Result{Result: resultMessage(result)}}
	}
	refusal, _ := refusalOf(ctx, err)
	return &agentapi.ApplyResponse{Part: &agentapi.ApplyResponse_Refusal{Refusal: refusal}}
}

func (s *Service) startOperation(id string, op *operation) bool {
	s.deploying.mu.Lock()
	defer s.deploying.mu.Unlock()
	if s.deploying.running == nil {
		s.deploying.running = map[string]*operation{}
	}
	if _, running := s.deploying.running[id]; running || len(s.deploying.running) >= maxOperations {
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
		return &agentapi.CancelResponse{Answer: notFound()}, nil
	}
	op.cancel()
	// Dill finishes what it started, which can take a while: answer with the
	// record as it is when it has ended or when the wait does.
	select {
	case <-op.done:
	case <-time.After(10 * time.Second):
	case <-ctx.Done():
	}
	return &agentapi.CancelResponse{Answer: s.record(ctx, d, in.GetRequestId(), d.Deployer.Status)}, nil
}

func (s *Service) Status(ctx context.Context, in *agentapi.StatusRequest) (*agentapi.StatusResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	return &agentapi.StatusResponse{Answer: s.record(ctx, d, in.GetRequestId(), d.Deployer.Status)}, nil
}

func (s *Service) Fence(ctx context.Context, in *agentapi.FenceRequest) (*agentapi.FenceResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	return &agentapi.FenceResponse{Answer: s.record(ctx, d, in.GetRequestId(), d.Deployer.Fence)}, nil
}

func (s *Service) Acknowledge(ctx context.Context, in *agentapi.AcknowledgeRequest) (*agentapi.AcknowledgeResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	return &agentapi.AcknowledgeResponse{Answer: s.record(ctx, d, in.GetRequestId(), d.Deployer.Acknowledge)}, nil
}

// record answers a call about one request with Dill's record or its refusal.
func (s *Service) record(ctx context.Context, _ *Deploying, id string, call func(context.Context, string) (host.Result, error)) *agentapi.RecordAnswer {
	ctx, cancel := context.WithTimeout(ctx, deployReadTimeout)
	defer cancel()
	result, err := call(ctx, id)
	if err != nil {
		refusal, _ := refusalOf(ctx, err)
		return &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Refusal{Refusal: refusal}}
	}
	return &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: resultMessage(result)}}
}

func notFound() *agentapi.RecordAnswer {
	return &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Refusal{Refusal: &agentapi.Refusal{Reason: string(host.ReasonNotFound)}}}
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
	out := &agentapi.Refusal{Reason: string(refusal.Reason), Detail: refusal.Detail, BlockingRequestId: refusal.BlockingRequestID}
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
