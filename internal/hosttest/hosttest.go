// Package hosttest runs the real host manager with in-process agents that serve
// synthetic data. Tests and the browser fixture use it, so that the Hosts pages
// are exercised over the real connection and never reach a real host.
package hosttest

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/hosts"
)

// Service is a synthetic host behind an agent. The zero value describes nothing.
type Service struct {
	agentapi.UnimplementedHostServiceServer

	// Description is what Describe returns. Access is replaced by the agent's
	// own access level, as a real host would report it.
	Description *agentapi.DescribeResponse

	// Sample builds the n-th sample, counted from the start of a stream. Backfill
	// samples come first, as if they had been taken Step apart in the past, so
	// that a chart is full as soon as a page opens. A real agent does not do this.
	Sample   func(n int) *agentapi.StreamHostMetricsResponse
	Backfill int
	Step     time.Duration
	// Every is the pause between live samples. Zero uses the interval Brine asked
	// for.
	Every time.Duration
	// StallAfter stops sending after this many live samples but keeps the stream
	// open, as a host that went quiet does. Zero never stalls.
	StallAfter int

	// Engine gives the host containers. The agent that serves them is the real
	// one (agenthost), with the access the host was paired with. Describe and
	// the metrics stay what Description and Sample say.
	Engine *Engine
	// Self is the ID of the agent's own container on Engine, if it has one.
	Self string
	// AllowConsole is the operator's permission to open consoles on this host.
	AllowConsole bool
	// Upgrades answers Upgrade, which without it is refused as not allowed.
	Upgrades func() agentapi.UpgradeCode

	access func() agentapi.Access
	// Networks has the agent make and remove networks on its engine.
	Networks bool
}

func (s *Service) Upgrade(context.Context, *agentapi.UpgradeRequest) (*agentapi.UpgradeResponse, error) {
	if s.Upgrades == nil {
		return &agentapi.UpgradeResponse{Code: agentapi.UpgradeCode_UPGRADE_CODE_OFF}, nil
	}
	return &agentapi.UpgradeResponse{Code: s.Upgrades()}, nil
}

func (s *Service) Describe(context.Context, *agentapi.DescribeRequest) (*agentapi.DescribeResponse, error) {
	d := &agentapi.DescribeResponse{}
	if s.Description != nil {
		d.AgentVersion, d.DillVersion = s.Description.AgentVersion, s.Description.DillVersion
		d.Features, d.Host, d.Engine = s.Description.Features, s.Description.Host, s.Description.Engine
		d.SelfUpgrade = s.Description.SelfUpgrade
	}
	if s.access != nil {
		d.Access = s.access()
	}
	return d, nil
}

func (s *Service) StreamHostMetrics(req *agentapi.StreamHostMetricsRequest, stream agentapi.HostService_StreamHostMetricsServer) error {
	if s.Sample == nil {
		return agentapi.NewError(agentapi.ReasonUnsupported, "no metrics")
	}
	now := time.Now()
	n := 0
	for i := s.Backfill; i > 0; i-- {
		m := s.Sample(n)
		n++
		m.SampledAt = timestamppb.New(now.Add(-time.Duration(i) * s.Step))
		if err := stream.Send(m); err != nil {
			return err
		}
	}
	every := s.Every
	if every == 0 {
		every = time.Duration(req.GetIntervalSeconds()) * time.Second
	}
	if every <= 0 {
		every = 5 * time.Second
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for live := 0; ; live++ {
		if s.StallAfter > 0 && live >= s.StallAfter {
			<-stream.Context().Done()
			return nil
		}
		m := s.Sample(n)
		n++
		m.SampledAt = timestamppb.Now()
		if err := stream.Send(m); err != nil {
			return err
		}
		select {
		case <-stream.Context().Done():
			return nil
		case <-tick.C:
		}
	}
}

// withContainers answers the container calls as a real agent does, and the rest
// as the synthetic service says.
type withContainers struct {
	*agenthost.Service
	described *Service
}

func (w *withContainers) Describe(ctx context.Context, r *agentapi.DescribeRequest) (*agentapi.DescribeResponse, error) {
	return w.described.Describe(ctx, r)
}

func (w *withContainers) StreamHostMetrics(r *agentapi.StreamHostMetricsRequest, s agentapi.HostService_StreamHostMetricsServer) error {
	return w.described.StreamHostMetrics(r, s)
}

// Wave is a smooth, repeatable reading around base, with swing amp, in 0 to 1.
func Wave(seed, base, amp float64, n int) float64 {
	v := base + amp*math.Sin(float64(n)/9+seed) + amp/3*math.Sin(float64(n)/3.1+seed*2)
	return math.Min(1, math.Max(0, v))
}

// Lab is a real manager with agents that run in this process.
type Lab struct {
	root, dir, version string

	mu      sync.Mutex
	manager *hosts.Manager
	server  *httptest.Server
	agents  []*Agent
	logs    []string
}

// NewLab opens a manager under root, a private folder that also holds the
// agents' folders, and serves it on a loopback address. The manager is of the
// version given, when one is, as hosts.Options.Version has it.
func NewLab(root string, version ...string) (*Lab, error) {
	l := &Lab{root: root, dir: filepath.Join(root, "hosts"), version: strings.Join(version, "")}
	m, err := l.open()
	if err != nil {
		return nil, err
	}
	l.manager = m
	l.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		m := l.manager
		l.mu.Unlock()
		if r.URL.Path != agentlink.Path {
			http.NotFound(w, r)
			return
		}
		m.ServeHTTP(w, r)
	}))
	return l, nil
}

func (l *Lab) open() (*hosts.Manager, error) {
	return hosts.Open(l.dir, hosts.Options{Image: "example/brine:synthetic", Version: l.version, Logf: l.logf})
}

func (l *Lab) logf(format string, args ...any) {
	l.mu.Lock()
	l.logs = append(l.logs, fmt.Sprintf(format, args...))
	l.mu.Unlock()
}

// Manager is the current manager.
func (l *Lab) Manager() *hosts.Manager {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.manager
}

// Restart opens a new manager on the same folder, as when Brine restarts. Hosts
// stay paired but are unseen until their agent connects again.
func (l *Lab) Restart() error {
	l.mu.Lock()
	old := l.manager
	l.mu.Unlock()
	old.Close()
	m, err := l.open()
	if err != nil {
		return err
	}
	l.mu.Lock()
	l.manager = m
	l.mu.Unlock()
	return nil
}

// Close stops every agent, the manager and the server.
func (l *Lab) Close() {
	l.mu.Lock()
	agents := l.agents
	l.agents = nil
	l.mu.Unlock()
	for _, a := range agents {
		a.Stop()
	}
	l.Manager().Close()
	l.server.Close()
}

// idleDeployer is Dill with nothing under way, for the calls that only ask that.
type idleDeployer struct{ agenthost.Deployer }

func (idleDeployer) HoldApplies() (func(), error) { return func() {}, nil }
func (idleDeployer) KeptContainers(context.Context, string) ([]host.KeptContainer, error) {
	return nil, nil
}
func (idleDeployer) RemoveKept(context.Context, string, []string) ([]string, error) { return nil, nil }

func (idleDeployer) Info(context.Context) (host.Info, error) {
	return host.Info{}, errors.New("this host does not deploy")
}

// Agent is one running synthetic host.
type Agent struct {
	run    func(context.Context)
	cancel context.CancelFunc
	ended  chan struct{}
	once   sync.Once
}

// Stop disconnects the host and keeps it from connecting again.
func (a *Agent) Stop() {
	a.once.Do(func() { a.cancel(); <-a.ended })
}

// Reconnect connects a stopped host again, with the pairing it has, and waits
// until Brine has it.
func (a *Agent) Reconnect(m *hosts.Manager, name string) error {
	// Brine notices the end of the old connection a little after Stop, and must
	// not take it for the new one.
	connected := func() bool {
		return slices.ContainsFunc(m.List(), func(h hosts.Host) bool { return h.Name == name && h.Connected })
	}
	for deadline := time.Now().Add(15 * time.Second); connected(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			return fmt.Errorf("host %q stayed connected", name)
		}
	}
	// Brine keeps what the host said on the earlier connection, and reports the
	// host connected with it until it has answered on the new one.
	var before time.Time
	for _, h := range m.List() {
		if h.Name == name {
			before = h.DescribedAt
		}
	}
	a.start()
	a.once = sync.Once{}
	return waitConnected(m, name, before)
}

func (a *Agent) start() {
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	a.cancel, a.ended = cancel, ended
	go func() { defer close(ended); a.run(ctx) }()
}

// waitConnected waits until Brine has what the host described after since, and
// has it connected or refused.
func waitConnected(m *hosts.Manager, name string, since time.Time) error {
	// An agent tries until it is connected. One try can take 15 seconds, as a
	// dial on a busy machine now and then does, so this has to outlast several.
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		for _, h := range m.List() {
			if h.Name == name && h.DescribedAt.After(since) && (h.Connected || h.Refused != "") {
				return nil
			}
		}
	}
	return fmt.Errorf("host %q did not connect", name)
}

var joinArg = regexp.MustCompile(`^BRINE_JOIN=(\S+) `)

// Pair pairs a new synthetic host through a join command, as an owner would, and
// waits until Brine has its description or refuses it.
func (l *Lab) Pair(name string, access agentapi.Access, service *Service) (*Agent, error) {
	m := l.Manager()
	join, err := m.CreateJoin(context.Background(), hosts.JoinRequest{Name: name, Access: access, Engine: agentapi.EngineKind_ENGINE_KIND_DOCKER, BrineURL: l.server.URL})
	if err != nil {
		return nil, err
	}
	found := joinArg.FindStringSubmatch(join.Command)
	if found == nil {
		return nil, errors.New("no join code in the command")
	}
	agentDir, err := tempDir(l.root, name)
	if err != nil {
		return nil, err
	}
	a, err := agentlink.OpenAgent(agentDir, found[1], l.logf)
	if err != nil {
		return nil, err
	}
	service.access = a.Access
	var server agentapi.HostServiceServer = service
	if service.Engine != nil {
		kind := agentapi.EngineKind_ENGINE_KIND_DOCKER
		if d := service.Description; d != nil && d.Engine != nil && d.Engine.Kind == agentapi.EngineKind_ENGINE_KIND_PODMAN {
			kind = d.Engine.Kind
		}
		real := &agenthost.Service{Version: "test", Access: a.Access, Engine: service.Engine, Kind: kind, Self: service.Self, AllowConsole: service.AllowConsole}
		if service.Networks {
			// A removal waits for no deploy, which needs a deployer to ask.
			real.EnableDeploy(&agenthost.Deploying{Deployer: idleDeployer{}, Snapshots: agentDir})
		}
		server = &withContainers{Service: real, described: service}
	}
	agent := &Agent{run: func(ctx context.Context) { _ = a.Run(ctx, server) }}
	agent.start()
	l.mu.Lock()
	l.agents = append(l.agents, agent)
	l.mu.Unlock()
	if err := waitConnected(m, name, time.Time{}); err != nil {
		agent.Stop()
		return nil, err
	}
	return agent, nil
}
