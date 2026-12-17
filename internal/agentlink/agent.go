package agentlink

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/umayr/brine/internal/agentapi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/keepalive"
)

const (
	minRetry = time.Second
	maxRetry = time.Minute
	// A connection that lasted this long was healthy, so the next retry is
	// quick again.
	healthyAfter = time.Minute
)

// agentState is what an agent remembers between runs, in agent.json.
type agentState struct {
	URL      string          `json:"url"`
	BrineKey []byte          `json:"brine_key"`
	Access   agentapi.Access `json:"access"`
	// JoinSecret is dropped once Brine has accepted the agent.
	JoinSecret []byte `json:"join_secret,omitempty"`
	// CodeHash recognises the join code this state came from. The code stays in
	// the container's command, so it is passed again on every start.
	CodeHash []byte `json:"code_hash"`
}

// Agent is the host's end of the link.
type Agent struct {
	dir      string
	identity *Identity
	state    agentState
	logf     func(format string, args ...any)
}

// OpenAgent loads the agent in dir, a private directory. A joinCode it has not
// used before replaces the Brine it belongs to and the access it allows, so
// running a command from Brine is always how the host's owner changes either.
func OpenAgent(dir, joinCode string, logf func(format string, args ...any)) (*Agent, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("agent folder: %w", err)
	}
	a := &Agent{dir: dir, logf: logf}
	data, err := os.ReadFile(a.statePath())
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &a.state); err != nil || len(a.state.BrineKey) != len(Fingerprint{}) {
			return nil, fmt.Errorf("%s is damaged", a.statePath())
		}
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	case joinCode == "":
		return nil, errors.New("this agent is not paired; create a command in Brine and run it on this host")
	}
	if a.identity, err = LoadOrCreateIdentity(filepath.Join(dir, "agent.key")); err != nil {
		return nil, err
	}
	if joinCode == "" {
		return a, nil
	}
	code, err := DecodeJoinCode(joinCode)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(code.Secret)
	if string(hash[:]) == string(a.state.CodeHash) {
		return a, nil
	}
	a.state = agentState{URL: code.Url, BrineKey: code.BrineKey, Access: code.Access, JoinSecret: code.Secret, CodeHash: hash[:]}
	return a, a.save()
}

// Access is what this host allows Brine to do.
func (a *Agent) Access() agentapi.Access { return a.state.Access }

func (a *Agent) statePath() string { return filepath.Join(a.dir, "agent.json") }

func (a *Agent) save() error {
	data, err := json.Marshal(a.state)
	if err != nil {
		return err
	}
	if err := WriteFile(a.statePath(), data); err != nil {
		return fmt.Errorf("save agent state: %w", err)
	}
	return nil
}

// Run serves service to Brine until ctx ends, connecting again whenever the
// connection breaks. Calls that the host's access does not allow never reach
// service.
func (a *Agent) Run(ctx context.Context, service agentapi.HostServiceServer) error {
	server := grpc.NewServer(
		grpc.MaxRecvMsgSize(agentapi.MaxMessageBytes),
		grpc.MaxSendMsgSize(agentapi.MaxMessageBytes),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: pingEvery, Timeout: pingTimeout}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: pingEvery / 2, PermitWithoutStream: true}),
		grpc.UnaryInterceptor(a.guardUnary),
		grpc.StreamInterceptor(a.guardStream),
	)
	agentapi.RegisterHostServiceServer(server, service)
	listener := &connListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	defer func() {
		server.Stop()
		<-served
	}()

	retry := minRetry
	for {
		started := time.Now()
		conn, err := a.connect(ctx)
		if err == nil {
			a.logf("connected to %s", a.state.URL)
			select {
			case listener.conns <- conn:
			case <-ctx.Done():
				_ = conn.Close()
				return ctx.Err()
			}
			select {
			case <-conn.closed:
				err = errors.New("connection lost")
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Since(started) >= healthyAfter {
			retry = minRetry
		}
		if errors.Is(err, ErrNotPaired) {
			retry = maxRetry
		}
		wait := retry/2 + rand.N(retry/2) // so that many agents do not return at once
		a.logf("%v; trying again in %s", err, wait.Round(100*time.Millisecond))
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return ctx.Err()
		}
		retry = min(2*retry, maxRetry)
	}
}

// connect dials Brine, checks its key and introduces this agent.
func (a *Agent) connect(ctx context.Context) (*watchedConn, error) {
	address, err := connectURL(a.state.URL)
	if err != nil {
		return nil, err
	}
	dialCtx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// Nothing secret is sent before the inner TLS session, which checks Brine's
	// key itself. Checking this outer certificate as well would only make
	// self-signed setups fail.
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}
	transport.ForceAttemptHTTP2 = false // a WebSocket needs HTTP/1.1
	ws, response, err := websocket.Dial(dialCtx, address, &websocket.DialOptions{
		HTTPClient:   &http.Client{Transport: transport},
		Subprotocols: []string{subprotocol},
	})
	if err != nil {
		if response != nil {
			return nil, fmt.Errorf("%s does not accept agents (HTTP %d)", a.state.URL, response.StatusCode)
		}
		return nil, fmt.Errorf("cannot reach %s: %w", a.state.URL, err)
	}
	raw := netConn(ws)
	_ = raw.SetDeadline(time.Now().Add(handshakeTimeout))
	secure := tls.Server(raw, a.identity.agentTLS(Fingerprint(a.state.BrineKey)))
	reply := &agentapi.BrineHello{}
	err = secure.HandshakeContext(dialCtx)
	if err == nil {
		err = writeHello(secure, &agentapi.AgentHello{JoinSecret: a.state.JoinSecret})
	}
	if err == nil {
		err = readHello(secure, reply)
	}
	if err == nil && reply.Result != agentapi.BrineHello_RESULT_ACCEPTED {
		err = ErrNotPaired
	}
	if err == nil && a.state.JoinSecret != nil {
		a.state.JoinSecret = nil
		err = a.save()
	}
	if err == nil {
		err = raw.SetDeadline(time.Time{})
	}
	if err != nil {
		_ = raw.Close()
		return nil, err
	}
	return watch(secure), nil
}

// netConn turns a WebSocket into a byte stream with no limit of its own. The
// stream is not buffered, and gRPC limits each message.
func netConn(ws *websocket.Conn) net.Conn {
	ws.SetReadLimit(-1)
	return websocket.NetConn(context.Background(), ws, websocket.MessageBinary)
}

func (a *Agent) guardUnary(ctx context.Context, request any, info *grpc.UnaryServerInfo, handle grpc.UnaryHandler) (response any, err error) {
	if err := a.check(info.FullMethod); err != nil {
		return nil, err
	}
	defer a.recoverPanic(info.FullMethod, &err)
	return handle(ctx, request)
}

func (a *Agent) guardStream(service any, stream grpc.ServerStream, info *grpc.StreamServerInfo, handle grpc.StreamHandler) (err error) {
	if err := a.check(info.FullMethod); err != nil {
		return err
	}
	defer a.recoverPanic(info.FullMethod, &err)
	return handle(service, stream)
}

func (a *Agent) check(method string) error {
	if !agentapi.Allowed(a.state.Access, method) {
		return agentapi.NewError(agentapi.ReasonAccessDenied, "this host does not allow that")
	}
	return nil
}

// recoverPanic keeps one failed call from ending the agent. The panic's text
// stays in the host's log, since it may hold anything.
func (a *Agent) recoverPanic(method string, err *error) {
	if p := recover(); p != nil {
		a.logf("panic in %s: %v", method, p)
		*err = agentapi.NewError(agentapi.ReasonInternal, "the agent failed")
	}
}

// connListener hands connections the agent dialled to its gRPC server.
type connListener struct {
	conns  chan net.Conn
	once   sync.Once
	closed chan struct{}
}

func (l *connListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *connListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *connListener) Addr() net.Addr { return &net.UnixAddr{Name: "brine", Net: "unix"} }
