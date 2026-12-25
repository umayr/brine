package agentlink

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/umayr/brine/internal/agentapi"
)

type deadlineStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s deadlineStream) Context() context.Context { return s.ctx }

// A call whose engine gave up because Brine's deadline passed is a timeout, not
// an engine that is down. The order is forced: the deadline has passed before
// the handler answers.
func TestACallThatFailsPastItsDeadlineSaysSo(t *testing.T) {
	a := &Agent{logf: func(string, ...any) {}}
	a.access.Store(int32(agentapi.Access_ACCESS_DEPLOY))
	unary := &grpc.UnaryServerInfo{FullMethod: agentapi.HostService_ListContainers_FullMethodName}
	stream := &grpc.StreamServerInfo{FullMethod: agentapi.HostService_StreamContainerLogs_FullMethodName}
	down := func() error {
		return agentapi.NewError(agentapi.ReasonEngineUnavailable, "the container engine is not answering")
	}

	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	cancelled, stop := context.WithCancel(context.Background())
	stop()

	for name, tc := range map[string]struct {
		ctx  context.Context
		want codes.Code
	}{
		"past the deadline": {expired, codes.DeadlineExceeded},
		"in time":           {context.Background(), codes.Unavailable},
		"cancelled":         {cancelled, codes.Unavailable},
	} {
		_, err := a.guard().unary(tc.ctx, nil, unary, func(context.Context, any) (any, error) { return nil, down() })
		if status.Code(err) != tc.want {
			t.Errorf("unary %s: %v", name, err)
		}
		if tc.want == codes.Unavailable && agentapi.ReasonOf(err) != agentapi.ReasonEngineUnavailable {
			t.Errorf("unary %s lost its reason: %v", name, err)
		}
		err = a.guard().stream(nil, deadlineStream{ctx: tc.ctx}, stream, func(any, grpc.ServerStream) error { return down() })
		if status.Code(err) != tc.want {
			t.Errorf("stream %s: %v", name, err)
		}
	}

	// An answer is an answer, however late.
	reply, err := a.guard().unary(expired, nil, unary, func(context.Context, any) (any, error) { return "listed", nil })
	if err != nil || reply != "listed" {
		t.Errorf("a late success: %v %v", reply, err)
	}
	// Refusals that come before any engine call keep their reason.
	a.access.Store(int32(agentapi.Access_ACCESS_READ_ONLY))
	change := &grpc.UnaryServerInfo{FullMethod: agentapi.HostService_ChangeContainerState_FullMethodName}
	if _, err := a.guard().unary(expired, nil, change, func(context.Context, any) (any, error) { return nil, nil }); agentapi.ReasonOf(err) != agentapi.ReasonAccessDenied {
		t.Errorf("read-only past the deadline: %v", err)
	}
}

// A read-only host refuses every deploying call before the service sees it,
// Plan included: it evaluates a project, and Pkl can read files and the network.
func TestReadOnlyHostRefusesDeployingCalls(t *testing.T) {
	a := &Agent{logf: func(string, ...any) {}}
	a.access.Store(int32(agentapi.Access_ACCESS_READ_ONLY))
	reached := false
	for _, method := range []string{
		agentapi.HostService_Plan_FullMethodName, agentapi.HostService_Apply_FullMethodName,
		agentapi.HostService_UploadProject_FullMethodName, agentapi.HostService_Cancel_FullMethodName,
		agentapi.HostService_Fence_FullMethodName, agentapi.HostService_Acknowledge_FullMethodName,
		agentapi.HostService_RemoveSnapshot_FullMethodName, agentapi.HostService_SecretRequirements_FullMethodName,
		agentapi.HostService_SecretStatus_FullMethodName, agentapi.HostService_WriteSecret_FullMethodName,
		agentapi.HostService_RemoveSecret_FullMethodName,
		agentapi.HostService_SurveyMove_FullMethodName, agentapi.HostService_CheckMoveTarget_FullMethodName,
		agentapi.HostService_MarkMove_FullMethodName, agentapi.HostService_MoveStatus_FullMethodName,
		agentapi.HostService_ReadMoveData_FullMethodName, agentapi.HostService_WriteMoveData_FullMethodName,
		agentapi.HostService_VerifyMoveData_FullMethodName, agentapi.HostService_FinishMove_FullMethodName,
		agentapi.HostService_CancelMove_FullMethodName, agentapi.HostService_CheckStorage_FullMethodName,
		agentapi.HostService_ListFilePlaces_FullMethodName, agentapi.HostService_ListFiles_FullMethodName,
		agentapi.HostService_ReadFiles_FullMethodName,
	} {
		_, err := a.guard().unary(t.Context(), nil, &grpc.UnaryServerInfo{FullMethod: method}, func(context.Context, any) (any, error) { reached = true; return nil, nil })
		if agentapi.ReasonOf(err) != agentapi.ReasonAccessDenied {
			t.Errorf("%s: %v", method, err)
		}
		err = a.guard().stream(nil, deadlineStream{ctx: t.Context()}, &grpc.StreamServerInfo{FullMethod: method}, func(any, grpc.ServerStream) error { reached = true; return nil })
		if agentapi.ReasonOf(err) != agentapi.ReasonAccessDenied {
			t.Errorf("stream %s: %v", method, err)
		}
	}
	if reached {
		t.Error("a refused call reached its handler")
	}
	for _, method := range []string{agentapi.HostService_Status_FullMethodName, agentapi.HostService_ListSnapshots_FullMethodName} {
		if _, err := a.guard().unary(t.Context(), nil, &grpc.UnaryServerInfo{FullMethod: method}, func(context.Context, any) (any, error) { return nil, nil }); err != nil {
			t.Errorf("%s: %v", method, err)
		}
	}
}
