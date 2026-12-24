package agentlink

import (
	"context"
	"net"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	"github.com/umayr/brine/internal/agentapi"
)

// localBuffer is how much each direction of the in-process connection holds.
// gRPC over an unbuffered pipe can deadlock while both ends greet each other.
const localBuffer = 1 << 20

// Local is Brine's own agent, served inside Brine's process. It has no pairing,
// key or TLS: running Brine is the host's approval. Its calls pass the same
// guard as a paired agent's, so access, panics and deadlines behave the same.
type Local struct {
	listener *bufconn.Listener
	server   *grpc.Server
	served   chan struct{}
	conn     *grpc.ClientConn
}

// ServeLocal serves service in this process until Close. access is what Brine's
// own host allows.
func ServeLocal(service agentapi.HostServiceServer, access func() agentapi.Access, logf func(format string, args ...any)) (*Local, error) {
	l := &Local{listener: bufconn.Listen(localBuffer), served: make(chan struct{})}
	l.server = newServer(service, guard{access: access, logf: logf})
	go func() {
		defer close(l.served)
		_ = l.server.Serve(l.listener)
	}()
	conn, err := grpc.NewClient("passthrough:///local",
		// Nothing leaves the process.
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(markSharedRead),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return l.listener.DialContext(ctx)
		}),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(agentapi.MaxMessageBytes),
			grpc.MaxCallSendMsgSize(agentapi.MaxMessageBytes),
		),
	)
	if err != nil {
		l.server.Stop()
		<-l.served
		return nil, err
	}
	l.conn = conn
	return l, nil
}

// Client reaches the local agent. Unlike a paired host's, it stays usable until
// Close.
func (l *Local) Client() agentapi.HostServiceClient { return agentapi.NewHostServiceClient(l.conn) }

// Close ends every call and stops serving. Drain the service first.
func (l *Local) Close() {
	_ = l.conn.Close()
	l.server.Stop()
	<-l.served
}
