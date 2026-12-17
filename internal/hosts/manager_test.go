package hosts

import (
	"context"
	"errors"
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

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agentlink"
)

const (
	readOnly = agentapi.Access_ACCESS_READ_ONLY
	deploy   = agentapi.Access_ACCESS_DEPLOY
)

// fakeHost is the service behind a test agent.
type fakeHost struct {
	agentapi.UnimplementedHostServiceServer
	access  agentapi.Access
	mu      sync.Mutex
	changes int
}

func (f *fakeHost) Describe(context.Context, *agentapi.DescribeRequest) (*agentapi.DescribeResponse, error) {
	return &agentapi.DescribeResponse{AgentVersion: "test", Access: f.access}, nil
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
	m, err := Open(dir, "example/brine:test", (&testLog{t: t}).logf)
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

var joinArg = regexp.MustCompile(`--join (\S+)$`)

func join(t *testing.T, m *Manager, brineURL, name string, access agentapi.Access) string {
	t.Helper()
	j, err := m.CreateJoin(context.Background(), JoinRequest{Name: name, Access: access, Engine: agentapi.EngineKind_ENGINE_KIND_DOCKER, BrineURL: brineURL})
	if err != nil {
		t.Fatal(err)
	}
	found := joinArg.FindStringSubmatch(j.Command)
	if found == nil {
		t.Fatalf("no join code at the end of %q", j.Command)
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
	host = &fakeHost{access: a.Access()}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { defer close(ended); _ = a.Run(ctx, host) }()
	stop = func() { cancel(); <-ended }
	t.Cleanup(stop)
	return host, log, stop
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting until %s", what)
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
			eventually(t, "the host is described", described(m, "media"))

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
			eventually(t, "the host is back", described(m2, "media"))
			if got := m2.List(); len(got) != 1 || got[0].ID != id || got[0].PairedAt.IsZero() {
				t.Fatalf("hosts after a restart: %+v", got)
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
	m := openManager(t, t.TempDir())
	brine := httptest.NewServer(m)
	defer brine.Close()
	target, _ := url.Parse(brine.URL)
	proxy := httptest.NewTLSServer(httputil.NewSingleHostReverseProxy(target))
	defer proxy.Close()
	startAgent(t, t.TempDir(), join(t, m, proxy.URL, "nas", readOnly))
	eventually(t, "the host is described", described(m, "nas"))
}

func TestReadOnlyHostRefusesChanges(t *testing.T) {
	m := openManager(t, t.TempDir())
	ts := httptest.NewServer(m)
	defer ts.Close()
	host, log, _ := startAgent(t, t.TempDir(), join(t, m, ts.URL, "nas", readOnly))
	eventually(t, "the host is described", described(m, "nas"))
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
	m := openManager(t, t.TempDir())
	ts := httptest.NewServer(m)
	defer ts.Close()
	used := join(t, m, ts.URL, "first", readOnly)
	startAgent(t, t.TempDir(), used)
	eventually(t, "the first host is described", described(m, "first"))

	refused := func(name, code string) {
		t.Helper()
		_, log, stop := startAgent(t, t.TempDir(), code)
		defer stop()
		eventually(t, "the "+name+" code is refused", func() bool { return strings.Contains(log.text(), agentlink.ErrNotPaired.Error()) })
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
	eventually(t, "the agent refuses", func() bool { return strings.Contains(log.text(), agentlink.ErrWrongBrine.Error()) })
	stop()
	if seen != nil {
		t.Error("the agent gave its join secret to another Brine")
	}
	if strings.Contains(log.text(), "connected to") {
		t.Error("the agent connected to another Brine")
	}
}

func TestRevokeEndsTheConnectionForGood(t *testing.T) {
	dir := t.TempDir()
	m := openManager(t, dir)
	ts := httptest.NewServer(m)
	defer ts.Close()
	_, log, _ := startAgent(t, t.TempDir(), join(t, m, ts.URL, "nas", deploy))
	eventually(t, "the host is described", described(m, "nas"))
	id := m.List()[0].ID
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
	eventually(t, "the agent is refused", func() bool { return strings.Contains(log.text(), agentlink.ErrNotPaired.Error()) })
	if reopened := openManager(t, dir); len(reopened.List()) != 0 {
		t.Error("the host is still saved")
	}
}

// Running a second command on a paired host changes its name and access
// without pairing it twice.
func TestSecondCommandUpdatesTheHost(t *testing.T) {
	m := openManager(t, t.TempDir())
	ts := httptest.NewServer(m)
	defer ts.Close()
	agentDir := t.TempDir()
	first := join(t, m, ts.URL, "old name", readOnly)
	_, _, stop := startAgent(t, agentDir, first)
	eventually(t, "the host is described", described(m, "old name"))
	id := m.List()[0].ID
	stop()

	startAgent(t, agentDir, join(t, m, ts.URL, "new name", deploy))
	eventually(t, "the host has its new access", func() bool {
		h, _ := m.Get(id)
		return h.Name == "new name" && h.Description.GetAccess() == deploy
	})
	if len(m.List()) != 1 {
		t.Errorf("hosts: %+v", m.List())
	}
}

func TestNewConnectionReplacesTheOldOne(t *testing.T) {
	m := openManager(t, t.TempDir())
	ts := httptest.NewServer(m)
	defer ts.Close()
	agentDir := t.TempDir()
	startAgent(t, agentDir, join(t, m, ts.URL, "nas", readOnly))
	eventually(t, "the host is described", described(m, "nas"))
	id := m.List()[0].ID
	old, _ := m.Client(id)

	startAgent(t, agentDir, "")
	eventually(t, "the old connection ends", func() bool {
		_, err := old.Describe(t.Context(), &agentapi.DescribeRequest{})
		return err != nil
	})
	eventually(t, "the host answers again", func() bool {
		client, err := m.Client(id)
		if err != nil {
			return false
		}
		_, err = client.Describe(t.Context(), &agentapi.DescribeRequest{})
		return err == nil
	})
}

func TestDamagedFilesAreKept(t *testing.T) {
	for _, name := range []string{"hosts.json", "brine.key"} {
		dir := t.TempDir()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("damaged"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(dir, "x", t.Logf); err == nil {
			t.Errorf("%s: opened", name)
		}
		if data, _ := os.ReadFile(path); string(data) != "damaged" {
			t.Errorf("%s was replaced", name)
		}
	}
}

func TestCreateJoinChecksItsInput(t *testing.T) {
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
		var invalid ErrInvalidJoin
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
