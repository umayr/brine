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
		_, err := a.guardUnary(tc.ctx, nil, unary, func(context.Context, any) (any, error) { return nil, down() })
		if status.Code(err) != tc.want {
			t.Errorf("unary %s: %v", name, err)
		}
		if tc.want == codes.Unavailable && agentapi.ReasonOf(err) != agentapi.ReasonEngineUnavailable {
			t.Errorf("unary %s lost its reason: %v", name, err)
		}
		err = a.guardStream(nil, deadlineStream{ctx: tc.ctx}, stream, func(any, grpc.ServerStream) error { return down() })
		if status.Code(err) != tc.want {
			t.Errorf("stream %s: %v", name, err)
		}
	}

	// An answer is an answer, however late.
	reply, err := a.guardUnary(expired, nil, unary, func(context.Context, any) (any, error) { return "listed", nil })
	if err != nil || reply != "listed" {
		t.Errorf("a late success: %v %v", reply, err)
	}
	// Refusals that come before any engine call keep their reason.
	a.access.Store(int32(agentapi.Access_ACCESS_READ_ONLY))
	change := &grpc.UnaryServerInfo{FullMethod: agentapi.HostService_ChangeContainerState_FullMethodName}
	if _, err := a.guardUnary(expired, nil, change, func(context.Context, any) (any, error) { return nil, nil }); agentapi.ReasonOf(err) != agentapi.ReasonAccessDenied {
		t.Errorf("read-only past the deadline: %v", err)
	}
}
