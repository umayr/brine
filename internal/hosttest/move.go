package hosttest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"net"
	"slices"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	"github.com/umayr/brine/internal/agentapi"
)

// MoveHost keeps the contract of a move (agent.proto) for one stack, in memory.
type MoveHost struct {
	agentapi.UnimplementedHostServiceServer
	sync.Mutex
	// Data is what the volumes and folders hold, by name.
	Data map[string][]byte
	// Runs says that the stack has a container, which refuses a mark.
	Runs  bool
	State *agentapi.MoveState
	// Survey is what SurveyMove answers, and Stops what stands against this host
	// as the new one.
	Survey *agentapi.MoveSurvey
	Stops  []*agentapi.MoveReason
	// Spoil is how many copies arrive changed. Halved cuts the next finish or
	// cancel short. Pause is waited before each chunk that is read.
	Spoil  int
	Halved bool
	Pause  time.Duration
	Calls  []string
	// Another is what the last cancel said of the stack that starts here next.
	Another bool
}

// Dial serves h and returns a client of it.
func (h *MoveHost) Dial(opts ...grpc.DialOption) (agentapi.HostServiceClient, func(), error) {
	listener, server := bufconn.Listen(1<<20), grpc.NewServer()
	agentapi.RegisterHostServiceServer(server, h)
	go server.Serve(listener)
	conn, err := grpc.NewClient("passthrough:move", append(opts, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))...)
	if err != nil {
		server.Stop()
		return nil, nil, err
	}
	return agentapi.NewHostServiceClient(conn), func() { _ = conn.Close(); server.Stop() }, nil
}

func (h *MoveHost) SurveyMove(_ *agentapi.SurveyMoveRequest, out agentapi.HostService_SurveyMoveServer) error {
	defer h.Called("SurveyMove")()
	return out.Send(&agentapi.SurveyMoveResponse{Part: &agentapi.SurveyMoveResponse_Survey{Survey: h.Survey}})
}

func (h *MoveHost) CheckMoveTarget(context.Context, *agentapi.CheckMoveTargetRequest) (*agentapi.CheckMoveTargetResponse, error) {
	defer h.Called("CheckMoveTarget")()
	return &agentapi.CheckMoveTargetResponse{Answer: &agentapi.CheckMoveTargetResponse_Target{Target: &agentapi.MoveTarget{Reasons: h.Stops}}}, nil
}

func (h *MoveHost) Called(call string) func() {
	h.Lock()
	h.Calls = append(h.Calls, call)
	return h.Unlock
}

func refuseMove(reason string) *agentapi.MoveAnswer {
	return &agentapi.MoveAnswer{Answer: &agentapi.MoveAnswer_Refusal{Refusal: &agentapi.Refusal{Reason: reason, Detail: "refused: " + reason}}}
}

func (h *MoveHost) answer() *agentapi.MoveAnswer {
	return &agentapi.MoveAnswer{Answer: &agentapi.MoveAnswer_State{State: proto.Clone(h.State).(*agentapi.MoveState)}}
}

func (h *MoveHost) MoveStatus(context.Context, *agentapi.MoveStatusRequest) (*agentapi.MoveStatusResponse, error) {
	defer h.Called("MoveStatus")()
	if h.State == nil {
		return &agentapi.MoveStatusResponse{Answer: refuseMove("not_found")}, nil
	}
	return &agentapi.MoveStatusResponse{Answer: h.answer()}, nil
}

func (h *MoveHost) MarkMove(_ context.Context, in *agentapi.MarkMoveRequest) (*agentapi.MarkMoveResponse, error) {
	defer h.Called("MarkMove")()
	switch {
	case h.Runs:
		return &agentapi.MarkMoveResponse{Answer: refuseMove("move_state")}, nil
	case h.State.GetMoveId() == in.GetMoveId():
		if h.State.GetState() != "marked" || len(h.State.GetItems()) != len(in.GetItems()) {
			return &agentapi.MarkMoveResponse{Answer: refuseMove("move_state")}, nil
		}
		return &agentapi.MarkMoveResponse{Answer: h.answer()}, nil
	case h.State != nil && h.State.State != "finished" && h.State.State != "cancelled":
		return &agentapi.MarkMoveResponse{Answer: refuseMove("stack_moving")}, nil
	}
	h.State = &agentapi.MoveState{MoveId: in.GetMoveId(), Role: in.GetRole(), State: "marked", OtherHost: in.GetOtherHost()}
	for _, i := range in.GetItems() {
		state := &agentapi.MoveItemState{Item: i}
		if in.GetRole() == agentapi.MoveRole_MOVE_ROLE_TARGET {
			state.State = "waiting"
		}
		h.State.Items = append(h.State.Items, state)
	}
	return &agentapi.MarkMoveResponse{Answer: h.answer()}, nil
}

// item is the state of what ref names, or nil if this host has no such mark.
func (h *MoveHost) item(ref *agentapi.MoveItemRef) *agentapi.MoveItemState {
	if h.State.GetMoveId() != ref.GetMoveId() || h.State.GetState() != "marked" {
		return nil
	}
	for _, i := range h.State.GetItems() {
		if i.GetItem().GetName() == ref.GetName() {
			return i
		}
	}
	return nil
}

func (h *MoveHost) ReadMoveData(in *agentapi.ReadMoveDataRequest, out agentapi.HostService_ReadMoveDataServer) error {
	unlock := h.Called("ReadMoveData")
	known, data := h.item(in.GetItem()) != nil, h.Data[in.GetItem().GetName()]
	unlock()
	if !known {
		return out.Send(&agentapi.ReadMoveDataResponse{Part: &agentapi.ReadMoveDataResponse_Refusal{Refusal: refuseMove("move_state").GetRefusal()}})
	}
	for chunk := range slices.Chunk(data, 300) {
		time.Sleep(h.Pause)
		if err := out.Send(&agentapi.ReadMoveDataResponse{Part: &agentapi.ReadMoveDataResponse_Chunk{Chunk: chunk}}); err != nil {
			return err
		}
	}
	sum := sha256.Sum256(data)
	return out.Send(&agentapi.ReadMoveDataResponse{Part: &agentapi.ReadMoveDataResponse_End{End: &agentapi.ReadMoveDataEnd{Sha256: sum[:], StreamBytes: uint64(len(data))}}})
}

func (h *MoveHost) WriteMoveData(in agentapi.HostService_WriteMoveDataServer) error {
	first, err := in.Recv()
	if err != nil {
		return err
	}
	ref := first.GetBegin()
	unlock := h.Called("WriteMoveData")
	item := h.item(ref)
	if item == nil {
		unlock()
		return in.SendAndClose(&agentapi.WriteMoveDataResponse{Answer: refuseMove("move_state")})
	}
	item.State = "writing"
	delete(h.Data, ref.GetName())
	unlock()
	var data []byte
	for {
		m, err := in.Recv()
		if err != nil {
			return status.Error(codes.Canceled, "cut short")
		}
		if end := m.GetEnd(); end != nil {
			h.Lock()
			defer h.Unlock()
			if item = h.item(ref); item == nil || end.GetStreamBytes() != uint64(len(data)) {
				return in.SendAndClose(&agentapi.WriteMoveDataResponse{Answer: refuseMove("copy_failed")})
			}
			if h.Spoil > 0 {
				h.Spoil--
				data[0]++
			}
			h.Data[ref.GetName()] = data
			item.State, item.Sha256, item.StreamBytes = "written", end.GetSha256(), end.GetStreamBytes()
			return in.SendAndClose(&agentapi.WriteMoveDataResponse{Answer: h.answer()})
		}
		data = append(data, m.GetChunk()...)
	}
}

func (h *MoveHost) VerifyMoveData(in *agentapi.VerifyMoveDataRequest, out agentapi.HostService_VerifyMoveDataServer) error {
	if err := out.Send(&agentapi.VerifyMoveDataResponse{Part: &agentapi.VerifyMoveDataResponse_ReadBytes{ReadBytes: 1}}); err != nil {
		return err
	}
	unlock := h.Called("VerifyMoveData")
	item := h.item(in.GetItem())
	answer := refuseMove("move_state")
	if item != nil && (item.State == "written" || item.State == "verified") {
		sum := sha256.Sum256(h.Data[in.GetItem().GetName()])
		if bytes.Equal(sum[:], item.GetSha256()) {
			item.State = "verified"
			answer = h.answer()
		} else {
			item.State = "waiting"
			delete(h.Data, in.GetItem().GetName())
			answer = refuseMove("copy_differs")
		}
	}
	unlock()
	return out.Send(&agentapi.VerifyMoveDataResponse{Part: &agentapi.VerifyMoveDataResponse_Answer{Answer: answer}})
}

func (h *MoveHost) FinishMove(_ context.Context, in *agentapi.FinishMoveRequest) (*agentapi.FinishMoveResponse, error) {
	defer h.Called("FinishMove")()
	if h.State.GetMoveId() != in.GetMoveId() || !slices.Contains([]string{"marked", "finishing", "finished"}, h.State.GetState()) ||
		slices.ContainsFunc(h.State.GetItems(), func(i *agentapi.MoveItemState) bool { return i.GetState() != "verified" }) {
		return &agentapi.FinishMoveResponse{Answer: refuseMove("move_state")}, nil
	}
	if h.Halved && h.State.State != "finished" {
		h.Halved, h.State.State = false, "finishing"
		return nil, status.Error(codes.Unavailable, "gone")
	}
	h.State.State = "finished"
	return &agentapi.FinishMoveResponse{Answer: h.answer()}, nil
}

func (h *MoveHost) CancelMove(_ context.Context, in *agentapi.CancelMoveRequest) (*agentapi.CancelMoveResponse, error) {
	defer h.Called("CancelMove")()
	target := h.State.GetRole() == agentapi.MoveRole_MOVE_ROLE_TARGET
	switch {
	case h.State.GetMoveId() != in.GetMoveId():
		return &agentapi.CancelMoveResponse{Answer: refuseMove("not_found")}, nil
	case target && (h.State.GetState() == "finishing" || h.State.GetState() == "finished"):
		return &agentapi.CancelMoveResponse{Answer: refuseMove("move_state")}, nil
	case h.Halved && h.State.State != "cancelled":
		h.Halved, h.State.State = false, "cancelling"
		return nil, status.Error(codes.Unavailable, "gone")
	}
	if target {
		h.Data = map[string][]byte{}
	}
	h.State.State, h.Another = "cancelled", in.GetAnotherStack()
	return &agentapi.CancelMoveResponse{Answer: h.answer()}, nil
}
