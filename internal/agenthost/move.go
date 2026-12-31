package agenthost

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync/atomic"
	"time"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
)

// Moving a stack with its data, see the calls in agent.proto. Dill does the
// work and keeps the record; the agent passes the bytes. gRPC's flow control
// holds a copy to the speed of its slowest part, so that no more than a few
// chunks are in memory.

// Mover is the part of Dill's host package that moves a stack. *host.Host is one.
type Mover interface {
	SurveyMove(context.Context, string, host.Recipe, func(host.MoveItem)) (host.MoveSurvey, error)
	CheckMoveTarget(context.Context, string, host.Recipe, host.MoveSurvey) (host.MoveTargetCheck, error)
	MarkMove(context.Context, host.MoveMark) (host.MoveState, error)
	MoveStatus(context.Context, string) (host.MoveState, error)
	ReadMoveData(context.Context, host.MoveRef, io.Writer) (host.MoveDataEnd, error)
	WriteMoveData(context.Context, host.MoveRef, io.Reader, func() host.MoveDataEnd) (host.MoveState, error)
	VerifyMoveData(context.Context, host.MoveRef, func(uint64)) (host.MoveState, error)
	FinishMove(context.Context, string, string) (host.MoveState, error)
	CancelMove(context.Context, string, string) (host.MoveState, error)
	CancelMoveForAnother(context.Context, string, string) (host.MoveState, error)
}

// moveReports is how often a call that takes long says how far it is.
var moveReports = 2 * time.Second

// HelperImage is the image that copies data: that of the agent's own container,
// or published, the one of this version, when it runs as a plain program.
func (s *Service) HelperImage(published string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		if s.Self != "" && s.Engine != nil {
			// Not found: the container is on another engine than the one it serves.
			if own, err := s.Engine.InspectContainer(ctx, s.Self); err == nil && own != nil && own.ImageID != "" {
				return own.ImageID, nil
			}
		}
		if published == "" {
			return "", errors.New("Brine runs outside its container here, and this build has no published image to copy data with")
		}
		return published, nil
	}
}

func (s *Service) mover() (Mover, *Deploying, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, nil, err
	}
	if d.Mover == nil {
		return nil, nil, agentapi.NewError(agentapi.ReasonUnsupported, "this agent cannot move a stack")
	}
	return d.Mover, d, s.stopping()
}

// startMove registers a call that works on a stack's data. Unlike an Apply it
// ends with its stream and as soon as the agent stops: it is safe to repeat. One
// that copies names its move, whose cancel ends it too.
func (s *Service) startMove(ctx context.Context, stack, move string) (context.Context, func(), error) {
	ctx, cancel := context.WithCancel(ctx)
	op := &operation{cancel: cancel, done: make(chan struct{}), stack: stack, move: move}
	s.deploying.mu.Lock()
	defer s.deploying.mu.Unlock()
	if s.deploying.draining || len(s.deploying.moves) >= maxOperations {
		cancel()
		return nil, nil, agentapi.NewError(agentapi.ReasonBusy, "too many copies are running, or the agent is stopping")
	}
	if s.deploying.moves == nil {
		s.deploying.moves = map[*operation]struct{}{}
	}
	s.deploying.moves[op] = struct{}{}
	return ctx, func() {
		cancel()
		s.deploying.mu.Lock()
		delete(s.deploying.moves, op)
		s.deploying.mu.Unlock()
		close(op.done)
	}, nil
}

// cancelMoves ends the running copies. The caller holds the lock and waits for
// what it returns.
func (st *deployState) cancelMoves() []*operation {
	var out []*operation
	for op := range st.moves {
		op.cancel()
		out = append(out, op)
	}
	return out
}

// endCopies ends this move's copies and waits until they have undone what they
// wrote.
func (s *Service) endCopies(ctx context.Context, stack, move string) {
	var ended []*operation
	s.deploying.mu.Lock()
	for op := range s.deploying.moves {
		if move != "" && op.stack == stack && op.move == move {
			op.cancel()
			ended = append(ended, op)
		}
	}
	s.deploying.mu.Unlock()
	for _, op := range ended {
		select {
		case <-op.done:
		case <-ctx.Done():
			return
		}
	}
}

// reporting calls send every so often until the function it returns is called,
// which waits for the last one. No two messages are sent at once.
func reporting(send func()) (stop func()) {
	end, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		ticker := time.NewTicker(moveReports)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				send()
			case <-end:
				return
			}
		}
	}()
	return func() {
		close(end)
		<-ended
	}
}

func (s *Service) SurveyMove(in *agentapi.SurveyMoveRequest, stream agentapi.HostService_SurveyMoveServer) error {
	m, d, err := s.mover()
	if err != nil {
		return err
	}
	request, err := s.hostRequest(d, &agentapi.DeployRequest{Action: agentapi.DeployAction_DEPLOY_ACTION_UP, Stack: in.GetStack(), Recipe: in.GetRecipe()})
	if err != nil {
		return err
	}
	if request.Recipe == nil {
		return agentapi.NewError(agentapi.ReasonInvalidArgument, "a survey needs a recipe")
	}
	ctx, end, err := s.startMove(stream.Context(), request.Stack, "")
	if err != nil {
		return err
	}
	defer end()
	var measuring atomic.Pointer[host.MoveItem]
	stop := reporting(func() {
		if item := measuring.Load(); item != nil {
			_ = stream.Send(&agentapi.SurveyMoveResponse{Part: &agentapi.SurveyMoveResponse_Measuring{Measuring: itemMessage(*item)}})
		}
	})
	survey, err := m.SurveyMove(ctx, request.Stack, *request.Recipe, func(item host.MoveItem) { measuring.Store(&item) })
	stop()
	if err != nil {
		refusal, err := refusalOf(ctx, err)
		if err != nil {
			return err
		}
		return stream.Send(&agentapi.SurveyMoveResponse{Part: &agentapi.SurveyMoveResponse_Refusal{Refusal: refusal}})
	}
	survey.Reasons = append(survey.Reasons, s.unseenReason(ctx, request.Recipe.BindRoot, survey.Items, nil)...)
	// A move takes the whole stack down.
	why, err := s.ownStop(ctx, request.Stack, false, func(string) (bool, error) { return true, nil })
	if err != nil {
		return err
	}
	if why != "" {
		survey.Reasons = append(survey.Reasons, host.MoveReason{Code: moveOwnStack, Detail: why})
	}
	out, err := fit(&agentapi.SurveyMoveResponse{Part: &agentapi.SurveyMoveResponse_Survey{Survey: &agentapi.MoveSurvey{
		Host: moveHostMessage(survey.Host), Items: itemMessages(survey.Items), Reasons: reasonMessages(survey.Reasons)}}})
	if err != nil {
		return err
	}
	return stream.Send(out)
}

// unseenReason stops a move that has folders where the engine does not see the
// agent's.
func (s *Service) unseenReason(ctx context.Context, bindRoot string, items []host.MoveItem, plan *host.Plan) []host.MoveReason {
	folders := slices.ContainsFunc(items, func(i host.MoveItem) bool { return i.Kind == host.Folder })
	if !(plan != nil && s.refuseUnseen(ctx, bindRoot, plan)) && !(folders && s.unseen(ctx, bindRoot)) {
		return nil
	}
	return []host.MoveReason{{Code: host.CheckBindSource, Resource: host.Resource{Kind: host.Bind, Name: bindRoot}, Detail: unseenFolder, Remedy: unseenRemedy}}
}

func (s *Service) CheckMoveTarget(ctx context.Context, in *agentapi.CheckMoveTargetRequest) (*agentapi.CheckMoveTargetResponse, error) {
	m, d, err := s.mover()
	if err != nil {
		return nil, err
	}
	request, err := s.hostRequest(d, &agentapi.DeployRequest{Action: agentapi.DeployAction_DEPLOY_ACTION_UP, Stack: in.GetStack(), Recipe: in.GetRecipe()})
	if err != nil {
		return nil, err
	}
	if request.Recipe == nil || in.GetSource() == nil {
		return nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "the check needs a recipe and a survey")
	}
	ctx, end, err := s.startMove(ctx, request.Stack, "")
	if err != nil {
		return nil, err
	}
	defer end()
	ctx, cancel := context.WithTimeout(ctx, deployReadTimeout)
	defer cancel()
	source := host.MoveSurvey{Host: hostMoveHost(in.GetSource().GetHost()), Items: hostItems(in.GetSource().GetItems())}
	found, err := m.CheckMoveTarget(ctx, request.Stack, *request.Recipe, source)
	if err != nil {
		refusal, err := refusalOf(ctx, err)
		if err != nil {
			return nil, err
		}
		return &agentapi.CheckMoveTargetResponse{Answer: &agentapi.CheckMoveTargetResponse_Refusal{Refusal: refusal}}, nil
	}
	found.Reasons = append(found.Reasons, s.unseenReason(ctx, request.Recipe.BindRoot, source.Items, found.Plan)...)
	target := &agentapi.MoveTarget{Host: moveHostMessage(found.Host), Reasons: reasonMessages(found.Reasons)}
	if found.Plan != nil {
		target.Plan = planMessage(*found.Plan)
	}
	return fit(&agentapi.CheckMoveTargetResponse{Answer: &agentapi.CheckMoveTargetResponse_Target{Target: target}})
}

// moveAnswer runs a call that changes the state of a move or reads it. None is
// long, but for deleting many files; each is safe to repeat.
func (s *Service) moveAnswer(ctx context.Context, stack string, call func(context.Context, Mover, *Deploying) (host.MoveState, error)) (*agentapi.MoveAnswer, error) {
	m, d, err := s.mover()
	if err != nil {
		return nil, err
	}
	ctx, end, err := s.startMove(ctx, stack, "")
	if err != nil {
		return nil, err
	}
	defer end()
	ctx, cancel := context.WithTimeout(ctx, agentapi.MoveStall)
	defer cancel()
	state, err := call(ctx, m, d)
	return answerOf(ctx, state, err)
}

func answerOf(ctx context.Context, state host.MoveState, err error) (*agentapi.MoveAnswer, error) {
	if err != nil {
		refusal, err := refusalOf(ctx, err)
		if err != nil {
			return nil, err
		}
		return &agentapi.MoveAnswer{Answer: &agentapi.MoveAnswer_Refusal{Refusal: refusal}}, nil
	}
	return fit(&agentapi.MoveAnswer{Answer: &agentapi.MoveAnswer_State{State: stateMessage(state)}})
}

func (s *Service) MarkMove(ctx context.Context, in *agentapi.MarkMoveRequest) (*agentapi.MarkMoveResponse, error) {
	answer, err := s.moveAnswer(ctx, in.GetStack(), func(ctx context.Context, m Mover, d *Deploying) (host.MoveState, error) {
		mark := host.MoveMark{Stack: in.GetStack(), ID: in.GetMoveId(), Role: roles[in.GetRole()], OtherHost: in.GetOtherHost(), Items: hostItems(in.GetItems())}
		if d.BindRoot != nil {
			var err error
			if mark.BindRoot, err = d.BindRoot(mark.Stack); err != nil {
				return host.MoveState{}, &host.Error{Reason: host.ReasonInvalidRequest, Detail: "the stack's folder on this host cannot be used"}
			}
		}
		return m.MarkMove(ctx, mark)
	})
	if err != nil {
		return nil, err
	}
	return &agentapi.MarkMoveResponse{Answer: answer}, nil
}

func (s *Service) MoveStatus(ctx context.Context, in *agentapi.MoveStatusRequest) (*agentapi.MoveStatusResponse, error) {
	answer, err := s.moveAnswer(ctx, in.GetStack(), func(ctx context.Context, m Mover, _ *Deploying) (host.MoveState, error) {
		return m.MoveStatus(ctx, in.GetStack())
	})
	if err != nil {
		return nil, err
	}
	return &agentapi.MoveStatusResponse{Answer: answer}, nil
}

func (s *Service) FinishMove(ctx context.Context, in *agentapi.FinishMoveRequest) (*agentapi.FinishMoveResponse, error) {
	answer, err := s.moveAnswer(ctx, in.GetStack(), func(ctx context.Context, m Mover, _ *Deploying) (host.MoveState, error) {
		return m.FinishMove(ctx, in.GetStack(), in.GetMoveId())
	})
	if err != nil {
		return nil, err
	}
	return &agentapi.FinishMoveResponse{Answer: answer}, nil
}

func (s *Service) CancelMove(ctx context.Context, in *agentapi.CancelMoveRequest) (*agentapi.CancelMoveResponse, error) {
	answer, err := s.moveAnswer(ctx, in.GetStack(), func(ctx context.Context, m Mover, _ *Deploying) (host.MoveState, error) {
		s.endCopies(ctx, in.GetStack(), in.GetMoveId())
		cancel := m.CancelMove
		if in.GetAnotherStack() {
			cancel = m.CancelMoveForAnother
		}
		return cancel(ctx, in.GetStack(), in.GetMoveId())
	})
	if err != nil {
		return nil, err
	}
	return &agentapi.CancelMoveResponse{Answer: answer}, nil
}

// chunks sends what is written to it as messages of the allowed size. A send can
// outlast the call to Dill, which does not wait for a caller that stopped
// reading: free says whether another message may be sent.
type chunks struct {
	send func([]byte) error
	busy atomic.Bool
}

func (c *chunks) Write(p []byte) (int, error) {
	c.busy.Store(true)
	for chunk := range slices.Chunk(p, agentapi.MoveChunkBytes) {
		if err := c.send(chunk); err != nil {
			return 0, err // the stream is broken, so it stays busy
		}
	}
	c.busy.Store(false)
	return len(p), nil
}

func (c *chunks) free() bool { return !c.busy.Load() }

func (s *Service) ReadMoveData(in *agentapi.ReadMoveDataRequest, stream agentapi.HostService_ReadMoveDataServer) error {
	m, _, err := s.mover()
	if err != nil {
		return err
	}
	ctx, end, err := s.startMove(stream.Context(), in.GetItem().GetStack(), in.GetItem().GetMoveId())
	if err != nil {
		return err
	}
	defer end()
	out := &chunks{send: func(p []byte) error {
		return stream.Send(&agentapi.ReadMoveDataResponse{Part: &agentapi.ReadMoveDataResponse_Chunk{Chunk: p}})
	}}
	got, err := m.ReadMoveData(ctx, hostRef(in.GetItem()), out)
	if err != nil {
		refusal, err := refusalOf(ctx, err)
		if err != nil {
			return err
		}
		if !out.free() {
			return agentapi.NewError(agentapi.ReasonInternal, "the copy ended while its caller was not reading")
		}
		return stream.Send(&agentapi.ReadMoveDataResponse{Part: &agentapi.ReadMoveDataResponse_Refusal{Refusal: refusal}})
	}
	return stream.Send(&agentapi.ReadMoveDataResponse{Part: &agentapi.ReadMoveDataResponse_End{End: &agentapi.ReadMoveDataEnd{Sha256: got.SHA256, StreamBytes: got.Bytes}}})
}

// moveStream is the archive of a WriteMoveData call. It ends only with an end
// message: a stream that is closed or lost before is an error.
type moveStream struct {
	receive func() (*agentapi.WriteMoveDataRequest, error)
	rest    []byte
	end     *agentapi.ReadMoveDataEnd
}

func (r *moveStream) Read(p []byte) (int, error) {
	for len(r.rest) == 0 {
		if r.end != nil {
			return 0, io.EOF
		}
		in, err := r.receive()
		if err != nil {
			return 0, errors.New("the copy was cut short")
		}
		switch part := in.GetPart().(type) {
		case *agentapi.WriteMoveDataRequest_Chunk:
			r.rest = part.Chunk
		case *agentapi.WriteMoveDataRequest_End:
			r.end = part.End
			if r.end == nil {
				return 0, errors.New("the copy was cut short")
			}
		default:
			return 0, errors.New("the copy has a message out of place")
		}
	}
	n := copy(p, r.rest)
	r.rest = r.rest[n:]
	return n, nil
}

func (s *Service) WriteMoveData(stream agentapi.HostService_WriteMoveDataServer) error {
	m, _, err := s.mover()
	if err != nil {
		return err
	}
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	if first.GetBegin() == nil {
		return agentapi.NewError(agentapi.ReasonInvalidArgument, "a copy begins with the item it is of")
	}
	ctx, end, err := s.startMove(stream.Context(), first.GetBegin().GetStack(), first.GetBegin().GetMoveId())
	if err != nil {
		return err
	}
	defer end()
	in := &moveStream{receive: stream.Recv}
	state, err := m.WriteMoveData(ctx, hostRef(first.GetBegin()), in, func() host.MoveDataEnd {
		return host.MoveDataEnd{SHA256: in.end.GetSha256(), Bytes: in.end.GetStreamBytes()}
	})
	answer, err := answerOf(ctx, state, err)
	if err != nil {
		return err
	}
	return stream.SendAndClose(&agentapi.WriteMoveDataResponse{Answer: answer})
}

func (s *Service) VerifyMoveData(in *agentapi.VerifyMoveDataRequest, stream agentapi.HostService_VerifyMoveDataServer) error {
	m, _, err := s.mover()
	if err != nil {
		return err
	}
	ctx, end, err := s.startMove(stream.Context(), in.GetItem().GetStack(), in.GetItem().GetMoveId())
	if err != nil {
		return err
	}
	defer end()
	var read atomic.Uint64
	stop := reporting(func() {
		_ = stream.Send(&agentapi.VerifyMoveDataResponse{Part: &agentapi.VerifyMoveDataResponse_ReadBytes{ReadBytes: read.Load()}})
	})
	state, err := m.VerifyMoveData(ctx, hostRef(in.GetItem()), read.Store)
	stop()
	answer, err := answerOf(ctx, state, err)
	if err != nil {
		return err
	}
	return stream.Send(&agentapi.VerifyMoveDataResponse{Part: &agentapi.VerifyMoveDataResponse_Answer{Answer: answer}})
}

var roles = map[agentapi.MoveRole]host.MoveRole{
	agentapi.MoveRole_MOVE_ROLE_SOURCE: host.MoveSource,
	agentapi.MoveRole_MOVE_ROLE_TARGET: host.MoveTarget,
}

func hostRef(in *agentapi.MoveItemRef) host.MoveRef {
	return host.MoveRef{Stack: in.GetStack(), ID: in.GetMoveId(), Kind: host.ResourceKind(in.GetKind()), Name: in.GetName()}
}

func hostItems(in []*agentapi.MoveItem) []host.MoveItem {
	out := make([]host.MoveItem, 0, len(in))
	for _, i := range in {
		out = append(out, host.MoveItem{Kind: host.ResourceKind(i.GetKind()), Name: i.GetName(), SizeBytes: i.SizeBytes, Files: i.FileCount, MaxID: i.MaxId,
			External: i.GetExternal(), Labels: i.GetLabels(), Services: i.GetServices(), Delivered: i.GetDelivered()})
	}
	return out
}

func itemMessage(i host.MoveItem) *agentapi.MoveItem {
	return &agentapi.MoveItem{Kind: string(i.Kind), Name: i.Name, SizeBytes: i.SizeBytes, FileCount: i.Files, MaxId: i.MaxID,
		External: i.External, Labels: i.Labels, Services: i.Services, Delivered: i.Delivered}
}

func itemMessages(items []host.MoveItem) []*agentapi.MoveItem {
	out := make([]*agentapi.MoveItem, 0, len(items))
	for _, i := range items {
		out = append(out, itemMessage(i))
	}
	return out
}

func reasonMessages(reasons []host.MoveReason) []*agentapi.MoveReason {
	out := make([]*agentapi.MoveReason, 0, len(reasons))
	for _, r := range reasons {
		out = append(out, &agentapi.MoveReason{Code: r.Code, Warning: r.Warning, Resource: resourceMessage(r.Resource), Detail: r.Detail, Remedy: r.Remedy})
	}
	return out
}

var moveEngines = map[host.EngineKind]agentapi.EngineKind{
	host.Docker: agentapi.EngineKind_ENGINE_KIND_DOCKER,
	host.Podman: agentapi.EngineKind_ENGINE_KIND_PODMAN,
}

func moveHostMessage(h host.MoveHost) *agentapi.MoveHost {
	return &agentapi.MoveHost{Engine: moveEngines[h.Engine], Architecture: h.Architecture, Rootless: h.Rootless, MaxId: h.MaxID}
}

func hostMoveHost(in *agentapi.MoveHost) host.MoveHost {
	out := host.MoveHost{Architecture: in.GetArchitecture(), Rootless: in.GetRootless(), MaxID: in.GetMaxId()}
	for kind, message := range moveEngines {
		if message == in.GetEngine() {
			out.Engine = kind
		}
	}
	return out
}

func stateMessage(m host.MoveState) *agentapi.MoveState {
	out := &agentapi.MoveState{MoveId: m.ID, State: m.State, OtherHost: m.OtherHost}
	for message, role := range roles {
		if role == m.Role {
			out.Role = message
		}
	}
	for _, i := range m.Items {
		out.Items = append(out.Items, &agentapi.MoveItemState{Item: itemMessage(i.Item), State: i.State, Sha256: i.SHA256, StreamBytes: i.Bytes})
	}
	return out
}
