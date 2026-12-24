// Package agentlink connects an agent to Brine.
//
// The agent dials Brine over a WebSocket, so a host needs no open port. Inside
// the WebSocket the two sides run their own TLS 1.3 session in which each
// proves its key: the agent knows Brine's from its join code, and Brine knows
// the agent's from pairing. That session carries gRPC, with Brine as the
// client.
//
// The inner session is what protects the connection. It ends at Brine and not
// at a proxy in front of it, so pairing works the same behind a proxy, with a
// self-signed certificate or over plain HTTP.
package agentlink

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/umayr/brine/internal/agentapi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/protobuf/proto"
)

const (
	// Path is where Brine accepts agents.
	Path = "/agent/connect"

	// JoinVariable is the environment variable that gives an agent its join
	// code.
	JoinVariable = "BRINE_JOIN"

	subprotocol      = "brine.agent.v1"
	codePrefix       = "brine1."
	secretBytes      = 32
	maxHelloBytes    = 1 << 10
	handshakeTimeout = 15 * time.Second
	// Brine waits less, because anyone can open a connection and say nothing.
	greetingTimeout = 5 * time.Second
	// A connection that has been silent for pingEvery is checked, and closed if
	// the other side does not answer within pingTimeout.
	pingEvery   = 20 * time.Second
	pingTimeout = 10 * time.Second
)

var (
	// ErrWrongBrine means the address answered without proving Brine's key.
	ErrWrongBrine = errors.New("this is not the Brine that the join code names")
	// ErrNotPaired means Brine does not know the agent, and the agent has no
	// join code that still works.
	ErrNotPaired = errors.New("Brine does not know this agent; create a new command in Brine and run it on this host")
)

// EncodeJoinCode returns the text form of a join code.
func EncodeJoinCode(code *agentapi.JoinCode) (string, error) {
	data, err := proto.Marshal(code)
	if err != nil {
		return "", err
	}
	text := codePrefix + base64.RawURLEncoding.EncodeToString(data)
	if _, err := DecodeJoinCode(text); err != nil {
		return "", err
	}
	return text, nil
}

// DecodeJoinCode reads and checks a join code. Errors never contain the code.
func DecodeJoinCode(text string) (*agentapi.JoinCode, error) {
	bad := errors.New("the join code is incomplete or damaged; copy the whole command again")
	encoded, ok := strings.CutPrefix(strings.TrimSpace(text), codePrefix)
	if !ok {
		return nil, bad
	}
	data, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, bad
	}
	code := &agentapi.JoinCode{}
	if proto.Unmarshal(data, code) != nil || len(code.BrineKey) != len(Fingerprint{}) || len(code.Secret) != secretBytes {
		return nil, bad
	}
	if code.Access != agentapi.Access_ACCESS_READ_ONLY && code.Access != agentapi.Access_ACCESS_DEPLOY {
		return nil, bad
	}
	if _, err := connectURL(code.Url); err != nil {
		return nil, err
	}
	return code, nil
}

// connectURL returns the address agents dial for a Brine at base.
func connectURL(base string) (string, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("Brine's address must look like https://brine.example.com")
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	default:
		return "", errors.New("Brine's address must start with https:// or http://")
	}
	return u.JoinPath(Path).String(), nil
}

func writeHello(w io.Writer, message proto.Message) error {
	data, err := proto.Marshal(message)
	if err != nil {
		return err
	}
	_, err = w.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(data))), data...))
	return err
}

// readHello reads exactly one message, so that the gRPC bytes after it stay in
// the connection.
func readHello(r io.Reader, message proto.Message) error {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return err
	}
	size := binary.BigEndian.Uint32(header[:])
	if size > maxHelloBytes {
		return errors.New("oversized greeting")
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(r, data); err != nil {
		return err
	}
	return proto.Unmarshal(data, message)
}

// watchedConn reports when it is closed, which gRPC does when a connection
// breaks.
type watchedConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func watch(conn net.Conn) *watchedConn {
	return &watchedConn{Conn: conn, closed: make(chan struct{})}
}

func (c *watchedConn) Close() error {
	err := net.ErrClosed
	c.once.Do(func() {
		err = c.Conn.Close()
		close(c.closed)
	})
	return err
}

// Upgrade turns an agent's request into a connection for [Accept]. If it fails,
// it has already answered the request.
func Upgrade(w http.ResponseWriter, r *http.Request) (net.Conn, error) {
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{subprotocol}})
	if err != nil {
		return nil, err
	}
	return netConn(ws), nil
}

// Accept runs Brine's side of a new connection. decide gets the proven key of
// the agent and the join secret it sent, if any, and reports whether to accept
// it. The returned connection ends when done is closed; it never reconnects.
func Accept(ctx context.Context, conn net.Conn, identity *Identity, decide func(agent Fingerprint, joinSecret []byte) (bool, error)) (client *grpc.ClientConn, done <-chan struct{}, err error) {
	watched := watch(conn)
	defer func() {
		if err != nil {
			_ = watched.Close()
		}
	}()
	if err := conn.SetDeadline(time.Now().Add(greetingTimeout)); err != nil {
		return nil, nil, err
	}
	secure := tls.Client(watched, identity.brineTLS())
	if err := secure.HandshakeContext(ctx); err != nil {
		return nil, nil, fmt.Errorf("agent handshake: %w", err)
	}
	agent, err := peerFingerprint(secure.ConnectionState())
	if err != nil {
		return nil, nil, err
	}
	hello := &agentapi.AgentHello{}
	if err := readHello(secure, hello); err != nil {
		return nil, nil, fmt.Errorf("agent greeting: %w", err)
	}
	accepted, err := decide(agent, hello.JoinSecret)
	if err != nil {
		return nil, nil, err
	}
	if !accepted {
		_ = writeHello(secure, &agentapi.BrineHello{Result: agentapi.BrineHello_RESULT_NOT_PAIRED})
		return nil, nil, ErrNotPaired
	}
	if err := writeHello(secure, &agentapi.BrineHello{Result: agentapi.BrineHello_RESULT_ACCEPTED}); err != nil {
		return nil, nil, err
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return nil, nil, err
	}

	// gRPC may dial once. After that the agent has to connect again.
	once := make(chan net.Conn, 1)
	once <- secure
	client, err = grpc.NewClient("passthrough:///agent",
		// The connection is already a verified TLS session.
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			select {
			case c := <-once:
				return c, nil
			default:
				return nil, net.ErrClosed
			}
		}),
		grpc.WithUnaryInterceptor(markSharedRead),
		grpc.WithIdleTimeout(0), // gRPC would otherwise hang up after 30 quiet minutes
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: pingEvery, Timeout: pingTimeout, PermitWithoutStream: true}),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(agentapi.MaxMessageBytes),
			grpc.MaxCallSendMsgSize(agentapi.MaxMessageBytes),
		),
	)
	if err != nil {
		return nil, nil, err
	}
	client.Connect()
	return client, watched.closed, nil
}
