package agentlink

import (
	"context"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
)

// The mark goes with a read that pages may share, and only with a read.
func TestSharedReadMark(t *testing.T) {
	sent := func(ctx context.Context, method string) metadata.MD {
		var md metadata.MD
		err := markSharedRead(ctx, method, nil, nil, nil, func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
			md, _ = metadata.FromOutgoingContext(ctx)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return md
	}
	shared := engine.SharedRead(context.Background())
	list, apply := agentapi.HostService_ListContainers_FullMethodName, agentapi.HostService_RemoveImage_FullMethodName
	if len(sent(shared, list).Get(sharedReadKey)) != 1 {
		t.Error("a shared list is not marked")
	}
	if len(sent(context.Background(), list).Get(sharedReadKey)) != 0 || len(sent(shared, apply).Get(sharedReadKey)) != 0 {
		t.Error("marked what must not be shared")
	}
	in := metadata.NewIncomingContext(context.Background(), sent(shared, list))
	if !engine.IsSharedRead(heedSharedRead(in, list)) || engine.IsSharedRead(heedSharedRead(in, apply)) {
		t.Error("the mark is heeded wrongly")
	}
}
