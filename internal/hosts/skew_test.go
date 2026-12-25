package hosts

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/testutil"
)

func TestRefusedAgentVersion(t *testing.T) {
	for _, c := range []struct {
		agent   string
		refused bool
	}{
		{"v0.14.9", true},
		{"v0.9.0", true},
		{MinAgentVersion, false},
		{"v0.99.0", false},
		{"v1.0.0", false},
		// Not releases: nothing to compare.
		{"", false},
		{"dev", false},
		{"v0.14.9-rc1", false},
	} {
		got := refusedAgentVersion("v0.17.0", c.agent)
		if (got != "") != c.refused {
			t.Errorf("agent %q: %q", c.agent, got)
		}
		if got != "" && (!strings.Contains(got, c.agent) || !strings.Contains(got, "v0.17.0") || !strings.Contains(got, MinAgentVersion) || !strings.Contains(got, "upgrade the agent")) {
			t.Errorf("agent %q: message does not name both versions and what to do: %q", c.agent, got)
		}
	}
}

// An agent from a release this Brine cannot work with is refused when it
// connects: the host shows why, naming both versions, no client is handed out,
// and the refusal is logged once however often the agent comes back.
func TestAnAgentTooOldIsRefusedAtConnect(t *testing.T) {
	m, log, url := ownManager(t, OwnEngine{ID: ownID})
	m.SetBrineVersion("v0.17.0")
	agentDir := t.TempDir()
	old := describing(docker, "docker:ELSEWHERE", "edge-box")
	old.AgentVersion = "v0.9.0"
	service := &engineHost{describe: old}
	stop := startEngineAgent(t, agentDir, join(t, m, url, "edge", deploy), service)
	testutil.Eventually(t, "the host is refused", func() bool { h, _ := hostNamed(m, "edge"); return h.Refused != "" })
	h, _ := hostNamed(m, "edge")
	for _, want := range []string{"v0.9.0", "v0.17.0", "upgrade the agent"} {
		if !strings.Contains(h.Refused, want) {
			t.Fatalf("the refusal does not say %q: %q", want, h.Refused)
		}
	}
	if h.RefusedNote != "Agent too old for this Brine" || h.PairedAt.IsZero() {
		t.Fatalf("host %+v", h)
	}
	_, err := m.Client(h.ID)
	var refused *RefusedError
	if !errors.Is(err, ErrNotConnected) || !errors.As(err, &refused) || refused.Reason != h.Refused {
		t.Fatalf("client of a refused host: %v", err)
	}
	stop()
	service2 := &engineHost{describe: old}
	startEngineAgent(t, agentDir, "", service2)
	testutil.Eventually(t, "the host connects again", func() bool {
		h, _ := hostNamed(m, "edge")
		return service2.described.Load() > 0 && h.Refused != "" && !h.Connected
	})
	if n := strings.Count(log.text(), "This host's agent runs Brine v0.9.0"); n != 1 {
		t.Fatalf("refusal logged %d times:\n%s", n, log.text())
	}
}

// Upgrading the agent clears the refusal and the host is used again.
func TestAnUpgradedAgentIsAccepted(t *testing.T) {
	m, _, url := ownManager(t, OwnEngine{ID: ownID})
	m.SetBrineVersion("v0.17.0")
	agentDir := t.TempDir()
	old := describing(docker, "docker:ELSEWHERE", "edge-box")
	old.AgentVersion = "v0.9.0"
	stop := startEngineAgent(t, agentDir, join(t, m, url, "edge", deploy), &engineHost{describe: old})
	testutil.Eventually(t, "the host is refused", func() bool { h, _ := hostNamed(m, "edge"); return h.Refused != "" })
	stop()
	current := describing(docker, "docker:ELSEWHERE", "edge-box")
	current.AgentVersion = "v0.17.0"
	startEngineAgent(t, agentDir, "", &engineHost{describe: current})
	testutil.Eventually(t, "the host is used", func() bool {
		h, _ := hostNamed(m, "edge")
		if h.Refused != "" || h.RefusedNote != "" || !h.Connected {
			return false
		}
		_, err := m.Client(h.ID)
		return err == nil
	})
}

// gatedHost holds its first description until released.
type gatedHost struct {
	engineHost
	release chan struct{}
}

func (g *gatedHost) Describe(ctx context.Context, in *agentapi.DescribeRequest) (*agentapi.DescribeResponse, error) {
	select {
	case <-g.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return g.engineHost.Describe(ctx, in)
}

// With only a version set, and no engine of Brine's own to compare with, a
// host is still not handed out until its agent has described itself and passed.
func TestWithOnlyAVersionAHostWaitsForItsFirstDescribe(t *testing.T) {
	log := &testLog{t: t}
	m, err := Open(t.TempDir(), "example/brine:test", log.logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	m.SetBrineVersion("v0.17.0")
	ts := httptest.NewServer(&swapServer{h: m})
	t.Cleanup(ts.Close)
	current := describing(docker, "docker:ELSEWHERE", "edge-box")
	current.AgentVersion = "v0.17.0"
	service := &gatedHost{engineHost: engineHost{describe: current}, release: make(chan struct{})}
	a, err := agentlink.OpenAgent(t.TempDir(), join(t, m, ts.URL, "edge", deploy), log.logf)
	if err != nil {
		t.Fatal(err)
	}
	service.access = a.Access
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { defer close(ended); _ = a.Run(ctx, service) }()
	t.Cleanup(func() { cancel(); <-ended })
	testutil.Eventually(t, "the host is connected", func() bool { h, _ := hostNamed(m, "edge"); return h.Connected })
	h, _ := hostNamed(m, "edge")
	if _, err := m.Client(h.ID); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("a host that has not described itself was handed out: %v", err)
	}
	close(service.release)
	testutil.Eventually(t, "the host is used", func() bool { _, err := m.Client(h.ID); return err == nil })
}
