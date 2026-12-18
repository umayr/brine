package agentlink

import (
	"bytes"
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
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/umayr/brine/internal/agentapi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"
)

const (
	minRetry = time.Second
	maxRetry = time.Minute
	// A connection that lasted this long was healthy, so the next retry is
	// quick again.
	healthyAfter = time.Minute
)

// pairing is one Brine this agent belongs to, or is trying to join.
type pairing struct {
	URL      string          `json:"url"`
	BrineKey []byte          `json:"brine_key"`
	Access   agentapi.Access `json:"access"`
	// JoinSecret is set until Brine has accepted the agent.
	JoinSecret []byte `json:"join_secret,omitempty"`
}

func (p *pairing) valid() bool {
	return p == nil || len(p.BrineKey) == len(Fingerprint{}) && (p.Access == agentapi.Access_ACCESS_READ_ONLY || p.Access == agentapi.Access_ACCESS_DEPLOY)
}

// agentState is what an agent remembers between runs, in agent.json.
type agentState struct {
	// Current is the pairing Brine has accepted.
	Current *pairing `json:"current,omitempty"`
	// Next comes from a new join code. It replaces Current only once Brine
	// accepts it, so an old or mistyped command cannot break a working host.
	Next *pairing `json:"next,omitempty"`
	// CodeHash recognises the last join code. The code stays in the container's
	// environment, so it is passed again on every start.
	CodeHash []byte `json:"code_hash"`
}

// Agent is the host's end of the link.
type Agent struct {
	dir      string
	identity *Identity
	state    agentState // used by OpenAgent and then only by Run
	access   atomic.Int32
	logf     func(format string, args ...any)
}

// OpenAgent loads the agent in dir, a private directory. A joinCode it has not
// seen before can change the Brine it belongs to and the access it allows, so
// running a command from Brine is always how the host's owner changes either.
func OpenAgent(dir, joinCode string, logf func(format string, args ...any)) (*Agent, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("agent folder: %w", err)
	}
	// A container engine that creates the folder for a mount leaves it open.
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("agent folder: %w", err)
	}
	a := &Agent{dir: dir, logf: logf}
	data, err := ReadFile(a.statePath())
	isNew := errors.Is(err, fs.ErrNotExist)
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &a.state); err != nil || !a.state.Current.valid() || !a.state.Next.valid() {
			return nil, fmt.Errorf("%s is damaged", a.statePath())
		}
	case !isNew:
		return nil, err
	}
	if joinCode != "" {
		code, err := DecodeJoinCode(joinCode)
		if err != nil && a.state.Current == nil {
			return nil, err
		}
		if err != nil {
			logf("ignoring the new join code: %v", err)
		} else if hash := sha256.Sum256(code.Secret); !bytes.Equal(hash[:], a.state.CodeHash) {
			a.state.Next = &pairing{URL: code.Url, BrineKey: code.BrineKey, Access: code.Access, JoinSecret: code.Secret}
			a.state.CodeHash = hash[:]
		}
	}
	if a.state.Current == nil && a.state.Next == nil {
		return nil, errors.New("this agent is not paired; create a command in Brine and run it on this host")
	}
	if a.state.Current != nil {
		a.access.Store(int32(a.state.Current.Access))
	}
	if a.identity, err = LoadIdentity(filepath.Join(dir, "agent.key"), isNew); err != nil {
		return nil, err
	}
	return a, a.save()
}

// Access is what this host allows Brine to do now. It is unspecified, which
// allows nothing, until Brine has accepted the agent.
func (a *Agent) Access() agentapi.Access { return agentapi.Access(a.access.Load()) }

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
			a.logf("connected to %s", a.state.Current.URL)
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

// connect opens a connection to Brine, preferring a new pairing over the
// current one. It gives up on the new one once Brine refused it, or once the
// current one works and the new one does not.
func (a *Agent) connect(ctx context.Context) (*watchedConn, error) {
	next := a.state.Next
	if next == nil {
		return a.dial(ctx, a.state.Current)
	}
	conn, nextErr := a.dial(ctx, next)
	if nextErr == nil {
		a.state.Current, a.state.Next = &pairing{URL: next.URL, BrineKey: next.BrineKey, Access: next.Access}, nil
		a.access.Store(int32(next.Access))
		return a.saved(conn)
	}
	if a.state.Current == nil {
		return nil, nextErr
	}
	a.logf("the new join code did not work: %v; keeping the current pairing with %s", nextErr, a.state.Current.URL)
	conn, err := a.dial(ctx, a.state.Current)
	refused := errors.Is(nextErr, ErrNotPaired)
	if err != nil && !refused {
		return nil, err // perhaps only the network is down, so keep both
	}
	a.state.Next = nil
	if !refused {
		a.state.CodeHash = nil // the code may still be good: try it on the next start
	}
	if err != nil {
		return nil, errors.Join(err, a.save())
	}
	return a.saved(conn)
}

// saved saves the state that conn depends on, or closes conn.
func (a *Agent) saved(conn *watchedConn) (*watchedConn, error) {
	if err := a.save(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// dial connects to the Brine in p, checks its key and introduces this agent.
func (a *Agent) dial(ctx context.Context, p *pairing) (*watchedConn, error) {
	address, err := connectURL(p.URL)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// Nothing secret is sent before the inner TLS session, which checks Brine's
	// key itself. Checking this outer certificate as well would only make
	// self-signed setups fail.
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}
	transport.ForceAttemptHTTP2 = false // a WebSocket needs HTTP/1.1
	ws, response, err := websocket.Dial(ctx, address, &websocket.DialOptions{
		HTTPClient:   &http.Client{Transport: transport},
		Subprotocols: []string{subprotocol},
	})
	if err != nil {
		if response != nil {
			return nil, fmt.Errorf("%s does not accept agents now (HTTP %d)", p.URL, response.StatusCode)
		}
		var request *url.Error
		if errors.As(err, &request) { // the rest only repeats the address
			err = request.Err
		}
		return nil, fmt.Errorf("cannot reach %s: %w", p.URL, err)
	}
	raw := netConn(ws)
	_ = raw.SetDeadline(time.Now().Add(handshakeTimeout))
	secure := tls.Server(raw, a.identity.agentTLS(Fingerprint(p.BrineKey)))
	reply := &agentapi.BrineHello{}
	err = secure.HandshakeContext(ctx)
	if err == nil {
		err = writeHello(secure, &agentapi.AgentHello{JoinSecret: p.JoinSecret})
	}
	if err == nil {
		err = readHello(secure, reply)
	}
	if err == nil && reply.Result != agentapi.BrineHello_RESULT_ACCEPTED {
		err = ErrNotPaired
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
	response, err = handle(ctx, request)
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

func (a *Agent) guardStream(service any, stream grpc.ServerStream, info *grpc.StreamServerInfo, handle grpc.StreamHandler) (err error) {
	if err := a.check(info.FullMethod); err != nil {
		return err
	}
	defer a.recoverPanic(info.FullMethod, &err)
	return pastDeadline(stream.Context(), handle(service, stream))
}

func (a *Agent) check(method string) error {
	if !agentapi.Allowed(a.Access(), method) {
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
