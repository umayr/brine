package agentlink

import (
	"context"
	"errors"
	"runtime/debug"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/umayr/brine/internal/agentapi"
)

// guard stands between Brine's calls and the service, for a paired agent and
// for Brine's own: calls the host's access does not allow never reach the
// service, a panic fails only its call, and a call cut short by Brine's
// deadline says so.
type guard struct {
	access func() agentapi.Access
	logf   func(format string, args ...any)
}

// newServer is a gRPC server for service behind g.
func newServer(service agentapi.HostServiceServer, g guard, options ...grpc.ServerOption) *grpc.Server {
	server := grpc.NewServer(append([]grpc.ServerOption{
		grpc.MaxRecvMsgSize(agentapi.MaxMessageBytes),
		grpc.MaxSendMsgSize(agentapi.MaxMessageBytes),
		grpc.UnaryInterceptor(g.unary),
		grpc.StreamInterceptor(g.stream),
	}, options...)...)
	agentapi.RegisterHostServiceServer(server, service)
	return server
}

func (g guard) unary(ctx context.Context, request any, info *grpc.UnaryServerInfo, handle grpc.UnaryHandler) (response any, err error) {
	if err := g.check(info.FullMethod); err != nil {
		return nil, err
	}
	defer g.recoverPanic(info.FullMethod, &err)
	response, err = handle(heedSharedRead(ctx, info.FullMethod), request)
	return response, pastDeadline(ctx, err)
}

// pastDeadline answers a call that failed after Brine's deadline passed with
// DeadlineExceeded. The engine call then fails because it was cut short, and
// its own reason (often an engine that is not answering) would make a slow
// engine look down. For a change, the outcome is then unknown, as it should be.
func pastDeadline(ctx context.Context, err error) error {
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return status.Error(codes.DeadlineExceeded, "the deadline passed before the engine answered")
	}
	return err
}

func (g guard) stream(service any, stream grpc.ServerStream, info *grpc.StreamServerInfo, handle grpc.StreamHandler) (err error) {
	if err := g.check(info.FullMethod); err != nil {
		return err
	}
	defer g.recoverPanic(info.FullMethod, &err)
	return pastDeadline(stream.Context(), handle(service, stream))
}

func (g guard) check(method string) error {
	if !agentapi.Allowed(g.access(), method) {
		return agentapi.NewError(agentapi.ReasonAccessDenied, "this host does not allow that")
	}
	return nil
}

// recoverPanic keeps one failed call from ending the agent. The host's log says
// where it happened, without the panic's value, which can hold configuration.
func (g guard) recoverPanic(method string, err *error) {
	if p := recover(); p != nil {
		g.logf("recovered a panic in %s: %T\n%s", method, p, debug.Stack())
		*err = agentapi.NewError(agentapi.ReasonInternal, "the agent failed")
	}
}
