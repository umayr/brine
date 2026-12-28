package hosts

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/testutil"
)

const (
	docker      = agentapi.EngineKind_ENGINE_KIND_DOCKER
	podman      = agentapi.EngineKind_ENGINE_KIND_PODMAN
	ownID       = "docker:SYNTHETIC-OWN"
	podmanID    = "podman:5ynth371c"
	ownBrine    = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	ownHostname = "brine-box"
)

func describing(kind agentapi.EngineKind, id, hostname string) *agentapi.DescribeResponse {
	return &agentapi.DescribeResponse{Engine: &agentapi.EngineInfo{Kind: kind, Id: id}, Host: &agentapi.HostInfo{Hostname: hostname}}
}

func TestCheckOwnEngine(t *testing.T) {
	t.Parallel()
	found := func(context.Context, string) error { return nil }
	missing := func(context.Context, string) error {
		return agentapi.NewError(agentapi.ReasonNotFound, "not found on this host")
	}
	failing := func(context.Context, string) error {
		return agentapi.NewError(agentapi.ReasonEngineUnavailable, "the container engine is not answering")
	}
	unused := func(context.Context, string) error { panic("inspected") }
	for _, c := range []struct {
		name    string
		own     OwnEngine
		joining *agentapi.DescribeResponse
		inspect func(context.Context, string) error
		want    ownVerdict
	}{
		{"another Docker engine", OwnEngine{ID: ownID}, describing(docker, "docker:OTHER", ownHostname), unused, ownOther},
		{"Brine's own engine unknown", OwnEngine{}, describing(docker, ownID, ownHostname), unused, ownOther},
		{"the host's engine unknown", OwnEngine{ID: ownID}, describing(docker, "", ownHostname), unused, ownOther},
		{"the same Docker engine", OwnEngine{ID: ownID}, describing(docker, ownID, "elsewhere"), unused, ownSame},
		{"Podman alike, Brine's container found", OwnEngine{ID: podmanID, Container: ownBrine}, describing(podman, podmanID, "elsewhere"), found, ownSame},
		{"Podman alike, Brine's container not there", OwnEngine{ID: podmanID, Container: ownBrine, Hostname: ownHostname}, describing(podman, podmanID, ownHostname), missing, ownOther},
		{"Podman alike, cannot look", OwnEngine{ID: podmanID, Container: ownBrine}, describing(podman, podmanID, ownHostname), failing, ownUndecided},
		{"Podman alike, no container, same host name", OwnEngine{ID: podmanID, Hostname: ownHostname}, describing(podman, podmanID, "Brine-Box"), unused, ownSame},
		{"Podman alike, no container, other host name", OwnEngine{ID: podmanID, Hostname: ownHostname}, describing(podman, podmanID, "other-box"), unused, ownOther},
		{"Podman alike, no container, no host name", OwnEngine{ID: podmanID}, describing(podman, podmanID, ""), unused, ownOther},
		{"another Podman engine", OwnEngine{ID: podmanID, Hostname: ownHostname}, describing(podman, "podman:other", ownHostname), unused, ownOther},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, why := checkOwnEngine(context.Background(), c.own, c.joining, c.inspect)
			if got != c.want {
				t.Fatalf("got %v (%q), want %v", got, why, c.want)
			}
			if got == ownSame && why != refusedOwnEngine {
				t.Fatalf("reason %q", why)
			}
		})
	}
}

// engineHost is a test agent's service on a given engine.
type engineHost struct {
	fakeHost
	describe  *agentapi.DescribeResponse
	inspect   func(string) error
	inspected atomic.Int32
	described atomic.Int32
	hold      chan struct{} // Describe answers once it is closed
}

func (e *engineHost) allow(access func() agentapi.Access) { e.access = access }

func (e *engineHost) Describe(context.Context, *agentapi.DescribeRequest) (*agentapi.DescribeResponse, error) {
	e.described.Add(1)
	if e.hold != nil {
		<-e.hold
	}
	d := proto.Clone(e.describe).(*agentapi.DescribeResponse)
	d.Access = e.access()
	return d, nil
}

func (e *engineHost) InspectContainer(_ context.Context, r *agentapi.InspectContainerRequest) (*agentapi.InspectContainerResponse, error) {
	e.inspected.Add(1)
	if err := e.inspect(r.GetId()); err != nil {
		return nil, err
	}
	return &agentapi.InspectContainerResponse{}, nil
}

func startEngineAgent(t *testing.T, dir, code string, service *engineHost) (stop func()) {
	t.Helper()
	return startRunning(t, dir, code, service)
}

// startRunning runs an agent serving service, an engineHost or one around it.
func startRunning(t *testing.T, dir, code string, service interface {
	agentapi.HostServiceServer
	allow(func() agentapi.Access)
}) (stop func()) {
	t.Helper()
	a, err := agentlink.OpenAgent(dir, code, (&testLog{t: t}).logf)
	if err != nil {
		t.Fatal(err)
	}
	service.allow(a.Access)
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { defer close(ended); _ = a.Run(ctx, service) }()
	stop = func() { cancel(); <-ended }
	t.Cleanup(stop)
	return stop
}

// ownManager is a manager beside own, of the version given, when one is.
func ownManager(t *testing.T, own OwnEngine, version ...string) (*Manager, *testLog, string) {
	t.Helper()
	log := &testLog{t: t}
	m, err := Open(t.TempDir(), Options{Image: "example/brine:test", Version: strings.Join(version, ""), Logf: log.logf,
		OwnEngine: func(context.Context) (OwnEngine, error) { return own, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	ts := httptest.NewServer(&swapServer{h: m})
	t.Cleanup(ts.Close)
	return m, log, ts.URL
}

func hostNamed(m *Manager, name string) (Host, bool) {
	for _, h := range m.List() {
		if h.Name == name {
			return h, true
		}
	}
	return Host{}, false
}

// A host whose agent runs on the engine Brine itself uses is refused on every
// connection. Its pairing is kept, so it can be revoked, and the refusal is
// logged once.
func TestAHostOnBrinesOwnEngineIsRefused(t *testing.T) {
	t.Parallel()
	m, log, url := ownManager(t, OwnEngine{ID: ownID, Hostname: ownHostname})
	agentDir := t.TempDir()
	service := &engineHost{describe: describing(docker, ownID, ownHostname)}
	stop := startEngineAgent(t, agentDir, join(t, m, url, "mirror", deploy), service)
	testutil.Eventually(t, "the host is refused", func() bool { h, _ := hostNamed(m, "mirror"); return h.Refused != "" })
	h, ok := hostNamed(m, "mirror")
	if !ok || h.Refused != refusedOwnEngine || h.PairedAt.IsZero() {
		t.Fatalf("host %+v", h)
	}
	if _, err := m.Client(h.ID); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("client of a refused host: %v", err)
	}
	// It comes back, and is refused again without another log line.
	stop()
	service2 := &engineHost{describe: describing(docker, ownID, ownHostname)}
	startEngineAgent(t, agentDir, "", service2)
	testutil.Eventually(t, "the host connects again", func() bool {
		h, _ := hostNamed(m, "mirror")
		return service2.described.Load() > 0 && h.Refused != "" && !h.Connected
	})
	if _, err := m.Client(h.ID); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("client after reconnecting: %v", err)
	}
	if n := strings.Count(log.text(), "This host's agent runs on the container engine Brine itself uses"); n != 1 {
		t.Fatalf("refusal logged %d times:\n%s", n, log.text())
	}
	if err := m.Revoke(context.Background(), h.ID); err != nil {
		t.Fatalf("revoke: %v", err)
	}
}

// A host on another engine is used as before, and so is a Podman host set up
// like Brine's own when Brine's container is not on it.
func TestAHostOnAnotherEngineIsUsed(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		own     OwnEngine
		service *engineHost
	}{
		"Docker": {OwnEngine{ID: ownID}, &engineHost{describe: describing(docker, "docker:OTHER", ownHostname), inspect: func(string) error { panic("inspected") }}},
		"Podman set up alike": {OwnEngine{ID: podmanID, Container: ownBrine, Hostname: ownHostname}, &engineHost{describe: describing(podman, podmanID, ownHostname), inspect: func(string) error {
			return agentapi.NewError(agentapi.ReasonNotFound, "not found on this host")
		}}},
	} {
		t.Run(name, func(t *testing.T) {
			m, log, url := ownManager(t, c.own)
			startEngineAgent(t, t.TempDir(), join(t, m, url, "edge", deploy), c.service)
			testutil.Eventually(t, "the host can be used", func() bool {
				h, _ := hostNamed(m, "edge")
				_, err := m.Client(h.ID)
				return err == nil
			})
			if h, _ := hostNamed(m, "edge"); h.Refused != "" || h.Checking {
				t.Fatalf("host %+v", h)
			}
			if name == "Podman set up alike" && !strings.Contains(log.text(), "set up like Brine's own, but Brine's container is not on it") {
				t.Fatalf("log:\n%s", log.text())
			}
		})
	}
}

// Podman alike, Brine's container found through the joining agent: refused.
// When the agent cannot look, the host is not used until Brine can tell.
func TestAPodmanHostAlikeIsCheckedForBrinesContainer(t *testing.T) {
	t.Parallel()
	t.Run("found", func(t *testing.T) {
		m, _, url := ownManager(t, OwnEngine{ID: podmanID, Container: ownBrine})
		service := &engineHost{describe: describing(podman, podmanID, "elsewhere"), inspect: func(id string) error {
			if id != ownBrine {
				return agentapi.NewError(agentapi.ReasonNotFound, "not found on this host")
			}
			return nil
		}}
		startEngineAgent(t, t.TempDir(), join(t, m, url, "twin", deploy), service)
		testutil.Eventually(t, "the host is refused", func() bool { h, _ := hostNamed(m, "twin"); return h.Refused != "" })
	})
	t.Run("cannot look", func(t *testing.T) {
		m, _, url := ownManager(t, OwnEngine{ID: podmanID, Container: ownBrine})
		service := &engineHost{describe: describing(podman, podmanID, "elsewhere"), inspect: func(string) error {
			return agentapi.NewError(agentapi.ReasonEngineUnavailable, "the container engine is not answering")
		}}
		startEngineAgent(t, t.TempDir(), join(t, m, url, "twin", deploy), service)
		testutil.Eventually(t, "the host is being checked", func() bool { h, _ := hostNamed(m, "twin"); return h.Checking })
		h, _ := hostNamed(m, "twin")
		if _, err := m.Client(h.ID); !errors.Is(err, ErrChecking) || !errors.Is(err, ErrNotConnected) || h.Refused != "" || !h.Connected {
			t.Fatalf("host %+v, client %v", h, err)
		}
	})
}

// A host already in use stays in use when one check cannot decide.
func TestACheckThatCannotDecideKeepsAHostInUse(t *testing.T) {
	t.Parallel()
	m, _, url := ownManager(t, OwnEngine{ID: podmanID, Container: ownBrine})
	var failing atomic.Bool
	service := &engineHost{describe: describing(podman, podmanID, "elsewhere"), inspect: func(string) error {
		if failing.Load() {
			return agentapi.NewError(agentapi.ReasonEngineUnavailable, "the container engine is not answering")
		}
		return agentapi.NewError(agentapi.ReasonNotFound, "not found on this host")
	}}
	startEngineAgent(t, t.TempDir(), join(t, m, url, "edge", deploy), service)
	testutil.Eventually(t, "the host can be used", func() bool { h, _ := hostNamed(m, "edge"); _, err := m.Client(h.ID); return err == nil })
	failing.Store(true)
	h, _ := hostNamed(m, "edge")
	m.mu.Lock()
	s := m.live[h.ID]
	m.mu.Unlock()
	verdict, _ := m.checkOwn(agentapi.NewHostServiceClient(s.client), service.describe)
	if verdict != ownUndecided {
		t.Fatalf("verdict %v", verdict)
	}
	m.recordOwn(h.ID, s, service.describe, verdict, "", "")
	if h, _ := hostNamed(m, "edge"); h.Checking || h.Refused != "" {
		t.Fatalf("host %+v", h)
	}
	if _, err := m.Client(h.ID); err != nil {
		t.Fatalf("client: %v", err)
	}
}

// A host that reconnects is not used before its new connection is checked, and
// says so instead of looking ready with what the earlier one described.
func TestAReconnectedHostIsCheckingUntilItsFirstCheck(t *testing.T) {
	t.Parallel()
	m, _, url := ownManager(t, OwnEngine{ID: podmanID, Container: ownBrine})
	nowhere := func(string) error { return agentapi.NewError(agentapi.ReasonNotFound, "not found on this host") }
	dir := t.TempDir()
	stop := startEngineAgent(t, dir, join(t, m, url, "edge", deploy), &engineHost{describe: describing(podman, podmanID, "elsewhere"), inspect: nowhere})
	testutil.Eventually(t, "the host can be used", func() bool { h, _ := hostNamed(m, "edge"); _, err := m.Client(h.ID); return err == nil })
	stop()
	testutil.Eventually(t, "the host is gone", func() bool { h, _ := hostNamed(m, "edge"); return !h.Connected })
	service := &engineHost{describe: describing(podman, podmanID, "elsewhere"), inspect: nowhere, hold: make(chan struct{})}
	release := sync.OnceFunc(func() { close(service.hold) })
	startEngineAgent(t, dir, "", service)
	t.Cleanup(release) // before the agent is stopped
	testutil.Eventually(t, "the host reconnects", func() bool { h, _ := hostNamed(m, "edge"); return h.Connected && service.described.Load() > 0 })
	h, _ := hostNamed(m, "edge")
	if _, err := m.Client(h.ID); !errors.Is(err, ErrChecking) || !h.Checking || h.Description == nil {
		t.Fatalf("host %+v, client %v", h, err)
	}
	release()
	testutil.Eventually(t, "the host can be used again", func() bool { h, _ := hostNamed(m, "edge"); _, err := m.Client(h.ID); return err == nil && !h.Checking })
}

// A first check that decides nothing is made again soon, not after describeEvery.
func TestAnUndecidedHostIsAskedAgainSoon(t *testing.T) {
	t.Parallel()
	m, _, url := ownManager(t, OwnEngine{ID: podmanID, Container: ownBrine})
	var looked atomic.Int32
	service := &engineHost{describe: describing(podman, podmanID, "elsewhere"), inspect: func(string) error {
		if looked.Add(1) == 1 {
			return agentapi.NewError(agentapi.ReasonEngineUnavailable, "the container engine is not answering")
		}
		return agentapi.NewError(agentapi.ReasonNotFound, "not found on this host")
	}}
	startEngineAgent(t, t.TempDir(), join(t, m, url, "edge", deploy), service)
	testutil.Eventually(t, "the host can be used", func() bool { h, _ := hostNamed(m, "edge"); _, err := m.Client(h.ID); return err == nil })
}

// When Brine cannot read its own engine, a new host is not used until it can:
// it might be on that engine.
func TestAHostIsNotUsedWhileBrinesOwnEngineCannotBeRead(t *testing.T) {
	t.Parallel()
	log := &testLog{t: t}
	m, err := Open(t.TempDir(), Options{Image: "example/brine:test", Logf: log.logf, OwnEngine: func(context.Context) (OwnEngine, error) {
		return OwnEngine{}, errors.New("synthetic: engine not answering")
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	ts := httptest.NewServer(&swapServer{h: m})
	t.Cleanup(ts.Close)
	service := &engineHost{describe: describing(docker, "docker:OTHER", "elsewhere"), inspect: func(string) error { panic("inspected") }}
	startEngineAgent(t, t.TempDir(), join(t, m, ts.URL, "edge", deploy), service)
	testutil.Eventually(t, "the host is being checked", func() bool { h, _ := hostNamed(m, "edge"); return h.Checking })
	h, _ := hostNamed(m, "edge")
	if _, err := m.Client(h.ID); !errors.Is(err, ErrNotConnected) || h.Refused != "" {
		t.Fatalf("host %+v, client %v", h, err)
	}
}
