package agentlink

import (
	"context"
	"strconv"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
)

// A read that pages may share is marked as such on its way to an agent, with
// how many changes Brine has seen: an agent shares it only with reads that
// carry the same count, so none is answered from before a change Brine knows
// of. An older agent ignores the mark and reads each time.

const sharedReadKey = "brine-shared-read"

// sharedReads are the only calls the mark is heeded on.
var sharedReads = map[string]bool{
	agentapi.HostService_Describe_FullMethodName:          true,
	agentapi.HostService_ListContainers_FullMethodName:    true,
	agentapi.HostService_ListImages_FullMethodName:        true,
	agentapi.HostService_ListResources_FullMethodName:     true,
	agentapi.HostService_GetContainerStats_FullMethodName: true,
}

func markSharedRead(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	if engine.IsSharedRead(ctx) && sharedReads[method] {
		ctx = metadata.AppendToOutgoingContext(ctx, sharedReadKey, strconv.FormatUint(engine.Changes(), 10))
	}
	return invoke(ctx, method, req, reply, cc, opts...)
}

// heedSharedRead marks a call's engine reads as the caller asked.
func heedSharedRead(ctx context.Context, method string) context.Context {
	if count := metadata.ValueFromIncomingContext(ctx, sharedReadKey); len(count) == 1 && sharedReads[method] {
		return engine.SharedReadSince(ctx, count[0])
	}
	return ctx
}
