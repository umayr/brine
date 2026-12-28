package hosts

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/testutil"
)

const (
	readOnly = agentapi.Access_ACCESS_READ_ONLY
	deploy   = agentapi.Access_ACCESS_DEPLOY
)

// fakeHost is the service behind a test agent.
type fakeHost struct {
	agentapi.UnimplementedHostServiceServer
	access  func() agentapi.Access
	mu      sync.Mutex
	changes int
}

func (f *fakeHost) Describe(context.Context, *agentapi.DescribeRequest) (*agentapi.DescribeResponse, error) {
	return &agentapi.DescribeResponse{AgentVersion: "test", Access: f.access()}, nil
}

func (f *fakeHost) ChangeContainerState(context.Context, *agentapi.ChangeContainerStateRequest) (*agentapi.ChangeContainerStateResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changes++
	return &agentapi.ChangeContainerStateResponse{}, nil
}

func (f *fakeHost) ListImages(context.Context, *agentapi.ListImagesRequest) (*agentapi.ListImagesResponse, error) {
	panic("planted-secret")
}

// ListContainers answers with more than gRPC's default limit of 4 MiB.
func (f *fakeHost) ListContainers(context.Context, *agentapi.ListContainersRequest) (*agentapi.ListContainersResponse, error) {
	return &agentapi.ListContainersResponse{EngineId: strings.Repeat("x", 5<<20)}, nil
}

// testLog collects log lines, so that tests can wait for one and check that no
// secret is in them.
type testLog struct {
	t     *testing.T
	mu    sync.Mutex
	lines []string
}

func (l *testLog) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	line := format
	for _, a := range args {
		if err, ok := a.(error); ok {
			line += " | " + err.Error()
		} else if s, ok := a.(string); ok {
			line += " | " + s
		}
	}
	l.lines = append(l.lines, line)
}

func (l *testLog) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

func openManager(t *testing.T, dir string) *Manager {
	t.Helper()
	m, err := Open(dir, Options{Image: "example/brine:test", Logf: (&testLog{t: t}).logf})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	return m
}

// swapServer serves whichever manager is current at a fixed address.
type swapServer struct {
	mu sync.Mutex
	h  http.Handler
}

func (s *swapServer) set(h http.Handler) { s.mu.Lock(); s.h = h; s.mu.Unlock() }

func (s *swapServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	h := s.h
	s.mu.Unlock()
	if r.URL.Path != agentlink.Path {
		http.NotFound(w, r)
		return
	}
	h.ServeHTTP(w, r)
}

var joinArg = regexp.MustCompile(`^BRINE_JOIN=(\S+) docker run `)

func join(t *testing.T, m *Manager, brineURL, name string, access agentapi.Access) string {
	t.Helper()
	j, err := m.CreateJoin(context.Background(), JoinRequest{Name: name, Access: access, Engine: agentapi.EngineKind_ENGINE_KIND_DOCKER, BrineURL: brineURL})
	if err != nil {
		t.Fatal(err)
	}
	return codeOf(t, j.Command)
}

// codeOf is the join code of a join command.
func codeOf(t *testing.T, command string) string {
	t.Helper()
	found := joinArg.FindStringSubmatch(command)
	if found == nil || strings.Count(command, found[1]) != 1 {
		t.Fatalf("no join code at the start of %q", command)
	}
	return found[1]
}

// startAgent runs an agent until the test ends or stop is called.
func startAgent(t *testing.T, dir, code string) (host *fakeHost, log *testLog, stop func()) {
	t.Helper()
	log = &testLog{t: t}
	a, err := agentlink.OpenAgent(dir, code, log.logf)
	if err != nil {
		t.Fatal(err)
	}
	host = &fakeHost{access: a.Access}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { defer close(ended); _ = a.Run(ctx, host) }()
	stop = func() { cancel(); <-ended }
	t.Cleanup(stop)
	return host, log, stop
}

func described(m *Manager, name string) func() bool {
	return func() bool {
		for _, h := range m.List() {
			if h.Name == name && h.Connected && h.Description != nil {
				return true
			}
		}
		return false
	}
}

func TestPairCallAndReconnect(t *testing.T) {
	t.Parallel()
	for name, start := range map[string]func(http.Handler) *httptest.Server{
		"plain HTTP":              httptest.NewServer,
		"self-signed certificate": httptest.NewTLSServer,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			m := openManager(t, dir)
			server := &swapServer{h: m}
			ts := start(server)
			defer ts.Close()
			agentDir := t.TempDir()
			host, log, _ := startAgent(t, agentDir, join(t, m, ts.URL, "media", deploy))
			testutil.Eventually(t, "the host is described", described(m, "media"))

			id := m.List()[0].ID
			client, err := m.Client(id)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.ChangeContainerState(t.Context(), &agentapi.ChangeContainerStateRequest{}); err != nil || host.changes != 1 {
				t.Fatalf("change: %v, %d calls", err, host.changes)
			}
			if r, err := client.ListContainers(t.Context(), &agentapi.ListContainersRequest{}); err != nil || len(r.EngineId) != 5<<20 {
				t.Fatalf("large answer: %v", err)
			}

			// Brine restarts. The agent comes back by itself, as the same host.
			m.Close()
			if _, err := m.Client(id); !errors.Is(err, ErrNotConnected) {
				t.Fatalf("after closing: %v", err)
			}
			m2 := openManager(t, dir)
			server.set(m2)
			testutil.Eventually(t, "the host is back", described(m2, "media"))
			if got := m2.List(); len(got) != 1 || got[0].ID != id || got[0].PairedAt.IsZero() {
				t.Fatalf("hosts after a restart: %+v", got)
			}

			if info, err := os.Stat(agentDir); err != nil || info.Mode().Perm() != 0o700 {
				t.Errorf("agent folder: %v %v", info.Mode(), err)
			}
			state, err := os.ReadFile(filepath.Join(agentDir, "agent.json"))
			if err != nil || strings.Contains(string(state), "join_secret") {
				t.Fatalf("used secret is still saved (%v)", err)
			}
			for _, f := range []string{filepath.Join(agentDir, "agent.json"), filepath.Join(agentDir, "agent.key"), filepath.Join(dir, "brine.key"), filepath.Join(dir, "hosts.json")} {
				if info, err := os.Stat(f); err != nil || info.Mode().Perm() != 0o600 {
					t.Errorf("%s: %v %v", f, info.Mode(), err)
				}
			}
			if strings.Contains(log.text(), "brine1.") {
				t.Error("the join code is in the log")
			}
		})
	}
}

// A TLS proxy in front of Brine must not need any setup.
func TestBehindTLSProxy(t *testing.T) {
	t.Parallel()
	m := openManager(t, t.TempDir())
	brine := httptest.NewServer(m)
	defer brine.Close()
	target, _ := url.Parse(brine.URL)
	proxy := httptest.NewTLSServer(httputil.NewSingleHostReverseProxy(target))
	defer proxy.Close()
	startAgent(t, t.TempDir(), join(t, m, proxy.URL, "nas", readOnly))
	testutil.Eventually(t, "the host is described", described(m, "nas"))
}

func TestReadOnlyHostRefusesChanges(t *testing.T) {
	t.Parallel()
	m := openManager(t, t.TempDir())
	ts := httptest.NewServer(m)
	defer ts.Close()
	host, log, _ := startAgent(t, t.TempDir(), join(t, m, ts.URL, "nas", readOnly))
	testutil.Eventually(t, "the host is described", described(m, "nas"))
	client, err := m.Client(m.List()[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.ChangeContainerState(t.Context(), &agentapi.ChangeContainerStateRequest{}); agentapi.ReasonOf(err) != agentapi.ReasonAccessDenied {
		t.Errorf("change: %v", err)
	}
	stream, err := client.PullImage(t.Context(), &agentapi.PullImageRequest{})
	if err == nil {
		_, err = stream.Recv()
	}
	if agentapi.ReasonOf(err) != agentapi.ReasonAccessDenied {
		t.Errorf("pull: %v", err)
	}
	if host.changes != 0 {
		t.Errorf("%d changes reached the host", host.changes)
	}

	// A panic fails its own call only, and its text stays on the host.
	_, err = client.ListImages(t.Context(), &agentapi.ListImagesRequest{})
	if agentapi.ReasonOf(err) != agentapi.ReasonInternal || strings.Contains(err.Error(), "planted-secret") {
		t.Errorf("panic: %v", err)
	}
	if _, err := client.Describe(t.Context(), &agentapi.DescribeRequest{}); err != nil {
		t.Errorf("after a panic: %v", err)
	}
	if !strings.Contains(log.text(), "planted-secret") {
		t.Error("the host did not log the panic")
	}
}

func TestJoinCodeWorksOnceAndExpires(t *testing.T) {
	t.Parallel()
	m := openManager(t, t.TempDir())
	ts := httptest.NewServer(m)
	defer ts.Close()
	used := join(t, m, ts.URL, "first", readOnly)
	startAgent(t, t.TempDir(), used)
	testutil.Eventually(t, "the first host is described", described(m, "first"))

	refused := func(name, code string) {
		t.Helper()
		_, log, stop := startAgent(t, t.TempDir(), code)
		defer stop()
		testutil.Eventually(t, "the "+name+" code is refused", func() bool { return strings.Contains(log.text(), agentlink.ErrNotPaired.Error()) })
	}
	refused("used", used)

	expired := join(t, m, ts.URL, "late", readOnly)
	m.mu.Lock()
	m.now = func() time.Time { return time.Now().Add(joinLifetime) }
	m.mu.Unlock()
	refused("expired", expired)
	if hosts := m.List(); len(hosts) != 1 {
		t.Errorf("hosts: %+v", hosts)
	}
}

// Someone who takes over Brine's address, or sits in between, has another key.
// The agent must not serve them or give them its join secret.
func TestAgentRefusesAnotherBrine(t *testing.T) {
	t.Parallel()
	real, other := openManager(t, t.TempDir()), openManager(t, t.TempDir())
	ts := httptest.NewTLSServer(other)
	defer ts.Close()
	agentDir := t.TempDir()
	code := join(t, real, ts.URL, "nas", deploy)
	decoded, err := agentlink.DecodeJoinCode(code)
	if err != nil {
		t.Fatal(err)
	}
	var seen []byte
	probe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := agentlink.Upgrade(w, r)
		if err != nil {
			return
		}
		_, _, _ = agentlink.Accept(r.Context(), conn, other.identity, func(_ agentlink.Fingerprint, secret []byte) (bool, error) {
			seen = secret
			return true, nil
		})
	}))
	defer probe.Close()
	decoded.Url = probe.URL
	if code, err = agentlink.EncodeJoinCode(decoded); err != nil {
		t.Fatal(err)
	}
	_, log, stop := startAgent(t, agentDir, code)
	testutil.Eventually(t, "the agent refuses", func() bool { return strings.Contains(log.text(), agentlink.ErrWrongBrine.Error()) })
	stop()
	if seen != nil {
		t.Error("the agent gave its join secret to another Brine")
	}
	if strings.Contains(log.text(), "connected to") {
		t.Error("the agent connected to another Brine")
	}
}

func TestRevokeEndsTheConnectionForGood(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	m := openManager(t, dir)
	ts := httptest.NewServer(m)
	defer ts.Close()
	_, log, _ := startAgent(t, t.TempDir(), join(t, m, ts.URL, "nas", deploy))
	testutil.Eventually(t, "the host is described", described(m, "nas"))
	id := m.List()[0].ID
	// A pairing ID is never "local", the name of Brine's own machine.
	if !validID(id) {
		t.Fatalf("pairing ID %q", id)
	}
	client, _ := m.Client(id)
	if err := m.Revoke(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Describe(t.Context(), &agentapi.DescribeRequest{}); err == nil {
		t.Error("the old client still works")
	}
	if _, err := m.Client(id); !errors.Is(err, ErrNotFound) {
		t.Errorf("client: %v", err)
	}
	if err := m.Revoke(t.Context(), id); !errors.Is(err, ErrNotFound) {
		t.Errorf("second revoke: %v", err)
	}
	testutil.Eventually(t, "the agent is refused", func() bool { return strings.Contains(log.text(), agentlink.ErrNotPaired.Error()) })
	if reopened := openManager(t, dir); len(reopened.List()) != 0 {
		t.Error("the host is still saved")
	}
}

// Running a second command on a paired host changes its name and access
// without pairing it twice.
func TestSecondCommandUpdatesTheHost(t *testing.T) {
	t.Parallel()
	m := openManager(t, t.TempDir())
	ts := httptest.NewServer(m)
	defer ts.Close()
	agentDir := t.TempDir()
	first := join(t, m, ts.URL, "old-name", readOnly)
	_, _, stop := startAgent(t, agentDir, first)
	testutil.Eventually(t, "the host is described", described(m, "old-name"))
	id := m.List()[0].ID
	stop()

	startAgent(t, agentDir, join(t, m, ts.URL, "new-name", deploy))
	testutil.Eventually(t, "the host has its new access", func() bool {
		h, _ := m.Get(id)
		return h.Name == "new-name" && h.Description.GetAccess() == deploy
	})
	if len(m.List()) != 1 {
		t.Errorf("hosts: %+v", m.List())
	}
}

// A new name is Brine's alone: the agent keeps its connection, and the command
// that changes the host's access, made before, does not bring the old one back.
func TestRenameKeepsThePairing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	m := openManager(t, dir)
	ts := httptest.NewServer(m)
	defer ts.Close()
	agentDir := t.TempDir()
	_, _, stop := startAgent(t, agentDir, join(t, m, ts.URL, "nas", readOnly))
	testutil.Eventually(t, "the host is described", described(m, "nas"))
	id := m.List()[0].ID

	change, err := m.CreateJoin(t.Context(), JoinRequest{Name: "nas", Access: deploy, Engine: agentapi.EngineKind_ENGINE_KIND_DOCKER, BrineURL: ts.URL, Replace: true})
	testutil.OK(t, err)
	testutil.OK(t, m.Rename(t.Context(), id, "attic"))
	if h, _ := m.Get(id); h.Name != "attic" || !h.Connected {
		t.Errorf("after renaming: %+v", h)
	}
	if err := m.Rename(t.Context(), id, "a b"); err == nil {
		t.Error("a name that does not fit an address was taken")
	}
	if err := m.Rename(t.Context(), "0000000000000000", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("renaming an unknown host: %v", err)
	}
	stop()
	// The agent there is stopped by hand here, so only the join part is run.
	startAgent(t, agentDir, codeOf(t, change.Command[strings.Index(change.Command, "BRINE_JOIN="):]))
	testutil.Eventually(t, "the host has its new access", func() bool {
		h, _ := m.Get(id)
		return h.Description.GetAccess() == deploy
	})
	if h, _ := m.Get(id); h.Name != "attic" || len(m.List()) != 1 {
		t.Errorf("after the change command: %+v", m.List())
	}
	if reopened := openManager(t, dir); reopened.List()[0].Name != "attic" {
		t.Errorf("saved as %q", reopened.List()[0].Name)
	}
}

func TestNewConnectionReplacesTheOldOne(t *testing.T) {
	t.Parallel()
	m := openManager(t, t.TempDir())
	ts := httptest.NewServer(m)
	defer ts.Close()
	agentDir := t.TempDir()
	startAgent(t, agentDir, join(t, m, ts.URL, "nas", readOnly))
	testutil.Eventually(t, "the host is described", described(m, "nas"))
	id := m.List()[0].ID
	old, _ := m.Client(id)

	startAgent(t, agentDir, "")
	testutil.Eventually(t, "the old connection ends", func() bool {
		_, err := old.Describe(t.Context(), &agentapi.DescribeRequest{})
		return err != nil
	})
	testutil.Eventually(t, "the host answers again", func() bool {
		client, err := m.Client(id)
		if err != nil {
			return false
		}
		_, err = client.Describe(t.Context(), &agentapi.DescribeRequest{})
		return err == nil
	})
}

// An old, used or mistyped command must not break a host that works.
func TestBadSecondCommandKeepsThePairing(t *testing.T) {
	t.Parallel()
	m := openManager(t, t.TempDir())
	ts := httptest.NewServer(m)
	defer ts.Close()
	agentDir := t.TempDir()
	_, _, stop := startAgent(t, agentDir, join(t, m, ts.URL, "nas", readOnly))
	testutil.Eventually(t, "the host is described", described(m, "nas"))
	stop()

	stale := join(t, m, ts.URL, "stale", deploy)
	m.mu.Lock()
	clear(m.joins)
	m.mu.Unlock()
	elsewhere := join(t, openManager(t, t.TempDir()), ts.URL, "elsewhere", deploy)
	for _, code := range []string{stale, elsewhere, "brine1.damaged"} {
		testutil.Eventually(t, "the host is disconnected", func() bool { return !m.List()[0].Connected })
		_, log, stop := startAgent(t, agentDir, code)
		testutil.Eventually(t, "the host is back", func() bool { return m.List()[0].Connected })
		client, err := m.Client(m.List()[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.ChangeContainerState(t.Context(), &agentapi.ChangeContainerStateRequest{}); agentapi.ReasonOf(err) != agentapi.ReasonAccessDenied {
			t.Errorf("a refused code changed the access: %v", err)
		}
		if state, err := os.ReadFile(filepath.Join(agentDir, "agent.json")); err != nil || strings.Contains(string(state), `"next"`) {
			t.Errorf("the failed code would be tried on every reconnect (%v)", err)
		}
		if !strings.Contains(log.text(), "join code") {
			t.Error("the agent did not say that the code failed")
		}
		stop()
	}
	if hosts := m.List(); len(hosts) != 1 || hosts[0].Name != "nas" {
		t.Errorf("hosts: %+v", hosts)
	}
}

// While nothing answers, the agent cannot tell whether a new code is bad, so it
// must not lose the code.
func TestNewCodeSurvivesAnOutage(t *testing.T) {
	t.Parallel()
	m := openManager(t, t.TempDir())
	down := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "down", http.StatusBadGateway) })
	server := &swapServer{h: m}
	ts := httptest.NewServer(server)
	defer ts.Close()
	agentDir := t.TempDir()
	_, _, stop := startAgent(t, agentDir, join(t, m, ts.URL, "nas", readOnly))
	testutil.Eventually(t, "the host is described", described(m, "nas"))
	stop()

	server.set(down)
	_, log, _ := startAgent(t, agentDir, join(t, m, ts.URL, "renamed", deploy))
	testutil.Eventually(t, "the agent has tried", func() bool { return strings.Contains(log.text(), "trying again") })
	server.set(m)
	testutil.Eventually(t, "the new code is used", func() bool {
		hosts := m.List()
		return hosts[0].Name == "renamed" && hosts[0].Description.GetAccess() == deploy
	})
}

// Brine accepted the host, but the agent never heard it and asks again.
func TestLostAcceptanceCanBeRepeated(t *testing.T) {
	t.Parallel()
	m := openManager(t, t.TempDir())
	code, err := agentlink.DecodeJoinCode(join(t, m, "http://brine.test", "nas", readOnly))
	if err != nil {
		t.Fatal(err)
	}
	key, other := agentlink.Fingerprint{1}, agentlink.Fingerprint{2}
	id, ok, err := m.admit(key, code.Secret)
	if !ok || err != nil {
		t.Fatalf("first: %v %v", ok, err)
	}
	if again, ok, err := m.admit(key, code.Secret); !ok || err != nil || again != id {
		t.Errorf("repeated: %q %v %v", again, ok, err)
	}
	if _, ok, _ := m.admit(other, code.Secret); ok {
		t.Error("another key used the same secret")
	}
	if _, ok, _ := m.admit(key, []byte("never issued")); ok {
		t.Error("a paired host used a secret that Brine never issued")
	}
	if _, ok, _ := m.admit(key, nil); !ok {
		t.Error("a paired host was refused")
	}
}

// Anyone can open connections and say nothing. That must not use up every
// place, or fill the log.
func TestSilentConnectionsAreLimited(t *testing.T) {
	t.Parallel()
	log := &testLog{t: t}
	m, err := Open(t.TempDir(), Options{Image: "x", Logf: log.logf})
	if err != nil {
		t.Fatal(err)
	}
	for range maxAddressHandshakes {
		if !m.beginHandshake("192.0.2.1") {
			t.Fatal("refused too early")
		}
	}
	if m.beginHandshake("192.0.2.1") {
		t.Error("no limit for one address")
	}
	if !m.beginHandshake("192.0.2.2") {
		t.Error("one address blocks another")
	}
	for i := range maxAddressHandshakes {
		m.beginHandshake(fmt.Sprintf("2001:db8::%x", i))
	}
	if m.beginHandshake("2001:db8::ffff") {
		t.Error("no limit for one IPv6 /64")
	}
	for i := range maxAddressHandshakes {
		m.endHandshake(fmt.Sprintf("2001:db8::%x", i), nil)
	}
	for range maxAddressHandshakes {
		m.endHandshake("192.0.2.1", errors.New("silent"))
	}
	m.endHandshake("192.0.2.2", nil)
	if m.handshaking != 0 || len(m.handshakes) != 0 {
		t.Errorf("%d places still taken: %v", m.handshaking, m.handshakes)
	}
	if lines := len(log.lines); lines != 1 {
		t.Errorf("%d log lines", lines)
	}

	ts := httptest.NewServer(m)
	defer ts.Close()
	started := time.Now()
	ws, _, err := websocket.Dial(t.Context(), ts.URL+agentlink.Path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	for err == nil { // until Brine hangs up
		_, _, err = ws.Read(t.Context())
	}
	if waited := time.Since(started); waited > 8*time.Second {
		t.Errorf("a silent connection was kept for %s", waited)
	}
}

type panickingWriter struct{ http.ResponseWriter }

func (panickingWriter) Header() http.Header { panic("synthetic") }

func TestPanicFreesItsPlace(t *testing.T) {
	t.Parallel()
	m := openManager(t, t.TempDir())
	func() {
		defer func() {
			if recover() == nil {
				t.Error("no panic")
			}
		}()
		m.ServeHTTP(panickingWriter{}, httptest.NewRequest(http.MethodGet, agentlink.Path, nil))
	}()
	if m.handshaking != 0 || len(m.handshakes) != 0 {
		t.Errorf("%d places still taken: %v", m.handshaking, m.handshakes)
	}
}

func TestReplacingALiveConnectionFromElsewhereIsLogged(t *testing.T) {
	t.Parallel()
	log := &testLog{t: t}
	m, err := Open(t.TempDir(), Options{Image: "x", Logf: log.logf})
	if err != nil {
		t.Fatal(err)
	}
	m.saved = []savedHost{{ID: "h", Name: "nas"}}
	newSession := func() *session {
		client, err := grpc.NewClient("passthrough:///x", grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			t.Fatal(err)
		}
		return &session{client: client}
	}
	m.attach("h", newSession(), "192.0.2.1")
	m.attach("h", newSession(), "192.0.2.1")
	if log.text() != "" {
		t.Errorf("logged a normal reconnect: %s", log.text())
	}
	m.attach("h", newSession(), "192.0.2.2")
	if !strings.Contains(log.text(), "replacing its live connection") {
		t.Errorf("log: %q", log.text())
	}
}

func TestLostOrExposedKeysAreRefused(t *testing.T) {
	t.Parallel()
	dir, agentDir := t.TempDir(), t.TempDir()
	m := openManager(t, dir)
	code := join(t, m, "http://brine.test", "nas", readOnly)
	if _, err := agentlink.OpenAgent(agentDir, code, t.Logf); err != nil {
		t.Fatal(err)
	}
	open := map[string]func() error{
		filepath.Join(dir, "brine.key"):      func() error { _, err := Open(dir, Options{Image: "x", Logf: t.Logf}); return err },
		filepath.Join(agentDir, "agent.key"): func() error { _, err := agentlink.OpenAgent(agentDir, code, t.Logf); return err },
	}
	for path, try := range open {
		if err := try(); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		if try() == nil {
			t.Errorf("%s: accepted while others can read it", path)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if try() == nil {
			t.Errorf("%s: a lost key was replaced", path)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was created again", path)
		}
	}
}

func TestInvalidHostsAreRefused(t *testing.T) {
	t.Parallel()
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	one, two := "00000000000000a1", "00000000000000b2"
	for name, hosts := range map[string][]savedHost{
		"same ID":   {{ID: one, Key: a}, {ID: one, Key: b}},
		"same key":  {{ID: one, Key: a}, {ID: two, Key: a}},
		"short key": {{ID: one, Key: "aa"}},
		"upper key": {{ID: one, Key: strings.ToUpper(a)}},
		"no ID":     {{Key: a}},
		// Brine's own machine is "local" everywhere; no pairing may take it.
		"local":    {{ID: "local", Key: a}},
		"short ID": {{ID: "1", Key: a}},
		"upper ID": {{ID: "00000000000000A1", Key: a}},
	} {
		if (savedHosts{Version: 1, Hosts: hosts}).valid() {
			t.Errorf("%s: accepted", name)
		}
	}
	if !(savedHosts{Version: 1, Hosts: []savedHost{{ID: one, Key: a}, {ID: two, Key: b}}}).valid() {
		t.Error("good hosts refused")
	}
}

func TestDamagedFilesAreKept(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"hosts.json", "brine.key"} {
		dir := t.TempDir()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("damaged"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(dir, Options{Image: "x", Logf: t.Logf}); err == nil {
			t.Errorf("%s: opened", name)
		}
		if data, _ := os.ReadFile(path); string(data) != "damaged" {
			t.Errorf("%s was replaced", name)
		}
	}
}

// These exact commands were run on Docker 29 and rootful Podman 6.2.
func TestJoinCommands(t *testing.T) {
	t.Parallel()
	for engine, want := range map[agentapi.EngineKind]string{
		agentapi.EngineKind_ENGINE_KIND_DOCKER: "BRINE_JOIN=CODE docker run -d --name brine-agent --restart unless-stopped --stop-timeout 200 --no-healthcheck -e BRINE_JOIN -v /var/run/docker.sock:/var/run/docker.sock -v /var/lib/brine-agent:/var/lib/brine-agent --entrypoint brine IMAGE agent --self-upgrade",
		agentapi.EngineKind_ENGINE_KIND_PODMAN: "mkdir -p /var/lib/brine-agent && BRINE_JOIN=CODE podman run --security-opt label=disable -d --name brine-agent --restart always --stop-timeout 200 --no-healthcheck -e BRINE_JOIN -v /run/podman:/run/podman -v /var/lib/brine-agent:/var/lib/brine-agent --entrypoint brine IMAGE agent --engine podman --self-upgrade",
	} {
		if got, err := joinCommand(engine, agentapi.Access_ACCESS_DEPLOY, false, false, false, "IMAGE", "CODE", false); err != nil || got != want {
			t.Errorf("%s: %v\n got %s\nwant %s", engine, err, got, want)
		}
		// Editing a host first stops its running agent, letting deploys finish, then
		// removes it; the folder keeps its key.
		remove := map[agentapi.EngineKind]string{
			agentapi.EngineKind_ENGINE_KIND_DOCKER: "docker stop -t 200 brine-agent && docker rm brine-agent && ",
			agentapi.EngineKind_ENGINE_KIND_PODMAN: "podman stop -t 200 --ignore brine-agent && podman rm -f --ignore brine-agent && ",
		}[engine]
		if got, err := joinCommand(engine, agentapi.Access_ACCESS_DEPLOY, false, false, false, "IMAGE", "CODE", true); err != nil || got != remove+want {
			t.Errorf("%s replace: %v\n got %s\nwant %s", engine, err, got, remove+want)
		}
	}
}

func TestJoinCommandCanAllowConsoles(t *testing.T) {
	t.Parallel()
	got, err := joinCommand(agentapi.EngineKind_ENGINE_KIND_DOCKER, agentapi.Access_ACCESS_DEPLOY, false, true, false, "IMAGE", "CODE", false)
	if err != nil || !strings.HasSuffix(got, " --entrypoint brine IMAGE agent --self-upgrade --allow-console") {
		t.Errorf("%v %s", err, got)
	}
	if _, err := joinCommand(agentapi.EngineKind_ENGINE_KIND_DOCKER, agentapi.Access_ACCESS_READ_ONLY, false, true, false, "IMAGE", "CODE", false); err == nil {
		t.Error("a console was allowed on a read-only host")
	}
	for _, rootless := range []bool{false, true} {
		got, err := joinCommand(agentapi.EngineKind_ENGINE_KIND_PODMAN, agentapi.Access_ACCESS_DEPLOY, rootless, true, false, "IMAGE", "CODE", false)
		if err != nil || !strings.HasSuffix(got, " --allow-console") {
			t.Errorf("Podman (rootless %v): %v %s", rootless, err, got)
		}
	}
}

// This command was run as an ordinary user on rootless Podman 5.8.
func TestRootlessPodmanJoinCommand(t *testing.T) {
	t.Parallel()
	const want = `mkdir -p "$HOME/brine-agent" && BRINE_JOIN=CODE podman run --security-opt label=disable -d --name brine-agent --restart always --stop-timeout 200 --no-healthcheck -e BRINE_JOIN -v "/run/user/$(id -u)/podman:/run/user/$(id -u)/podman" -v "$HOME/brine-agent:$HOME/brine-agent" --entrypoint brine IMAGE agent --engine podman --engine-socket "/run/user/$(id -u)/podman/podman.sock" --state-dir "$HOME/brine-agent" --self-upgrade`
	if got, err := joinCommand(agentapi.EngineKind_ENGINE_KIND_PODMAN, agentapi.Access_ACCESS_DEPLOY, true, false, false, "IMAGE", "CODE", false); err != nil || got != want {
		t.Errorf("%v\n got %s\nwant %s", err, got, want)
	}
	const remove = "podman stop -t 200 --ignore brine-agent && podman rm -f --ignore brine-agent && "
	if got, err := joinCommand(agentapi.EngineKind_ENGINE_KIND_PODMAN, agentapi.Access_ACCESS_DEPLOY, true, false, false, "IMAGE", "CODE", true); err != nil || got != remove+want {
		t.Errorf("replace: %v\n got %s\nwant %s", err, got, remove+want)
	}
	if _, err := joinCommand(agentapi.EngineKind_ENGINE_KIND_DOCKER, agentapi.Access_ACCESS_DEPLOY, true, false, false, "IMAGE", "CODE", false); err == nil {
		t.Error("rootless Docker was accepted")
	}
}

func TestCreateJoinChecksItsInput(t *testing.T) {
	t.Parallel()
	m := openManager(t, t.TempDir())
	good := JoinRequest{Name: "nas", Access: readOnly, Engine: agentapi.EngineKind_ENGINE_KIND_DOCKER, BrineURL: "https://brine.example.com"}
	for name, change := range map[string]func(*JoinRequest){
		"no name":      func(r *JoinRequest) { r.Name = " " },
		"control name": func(r *JoinRequest) { r.Name = "a\nb" },
		"no access":    func(r *JoinRequest) { r.Access = 0 },
		"no engine":    func(r *JoinRequest) { r.Engine = 0 },
		"no address":   func(r *JoinRequest) { r.BrineURL = "" },
		"script URL":   func(r *JoinRequest) { r.BrineURL = "javascript://x" },
		"credentials":  func(r *JoinRequest) { r.BrineURL = "https://u:p@brine.example.com" },
	} {
		request := good
		change(&request)
		var invalid InvalidJoinError
		if _, err := m.CreateJoin(t.Context(), request); !errors.As(err, &invalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for range maxPendingJoins {
		if _, err := m.CreateJoin(t.Context(), good); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.CreateJoin(t.Context(), good); err == nil {
		t.Error("no limit on unused commands")
	}
}

// The pages wait for JoinedAt to know a command was run, so a second command
// with the same name and access must move it and a reconnect must not.
func TestOnlyACommandMovesJoinedAt(t *testing.T) {
	t.Parallel()
	m := openManager(t, t.TempDir())
	ts := httptest.NewServer(m)
	defer ts.Close()
	agentDir := t.TempDir()
	_, _, stop := startAgent(t, agentDir, join(t, m, ts.URL, "nas", deploy))
	testutil.Eventually(t, "the host is described", described(m, "nas"))
	first := m.List()[0]
	if first.JoinedAt.IsZero() {
		t.Fatal("no join time")
	}
	stop()

	// The same agent comes back, as after a network blip.
	_, _, stop = startAgent(t, agentDir, "")
	testutil.Eventually(t, "the host is back", func() bool {
		h, _ := m.Get(first.ID)
		return h.Connected && h.ConnectedAt.After(first.ConnectedAt)
	})
	if h, _ := m.Get(first.ID); !h.JoinedAt.Equal(first.JoinedAt) {
		t.Fatal("a reconnect counted as joining", first.JoinedAt, h.JoinedAt)
	}
	stop()

	command, err := m.CreateJoin(t.Context(), JoinRequest{Name: "nas", Access: deploy, Engine: agentapi.EngineKind_ENGINE_KIND_DOCKER, BrineURL: ts.URL, Replace: true})
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`BRINE_JOIN=(\S+) `).FindStringSubmatch(command.Command)
	startAgent(t, agentDir, found[1])
	testutil.Eventually(t, "the new command is used", func() bool {
		h, _ := m.Get(first.ID)
		return h.Connected && !h.JoinedAt.Before(command.CreatedAt)
	})
}
