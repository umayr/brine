package hosts

import (
	"cmp"
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/testutil"
)

func TestOnlyTheSameReleaseIsUsed(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		brine, agent string
		used         bool
	}{
		{"v0.42.0", "v0.42.0", true},
		{"v0.42.0", "v0.41.9", false},
		{"v0.42.0", "v0.42.1", false},
		{"v0.42.0", "v0.42.0-rc1", false},
		{"v0.42.0", "dev", false},
		{"v0.42.0", "", false},
		// A development build has no release to compare.
		{"dev", "v0.41.0", true},
		{"dev", "dev", true},
		{"", "v0.41.0", true},
	} {
		why, note := refusedVersion(c.brine, c.agent)
		if (why == "") != c.used || (note == "") != c.used {
			t.Errorf("Brine %q, agent %q: %q %q", c.brine, c.agent, why, note)
		}
		for _, text := range []string{why, note} {
			if !c.used && (!strings.Contains(text, cmp.Or(c.agent, "no version")) || !strings.Contains(text, c.brine)) {
				t.Errorf("Brine %q, agent %q: %q does not name both", c.brine, c.agent, text)
			}
		}
	}
}

// The command replaces the agent as it is and holds no join code: the pairing is
// in the agent's folder. Without a known engine or image there is none.
func TestTheUpgradeCommandKeepsTheAgentsChoices(t *testing.T) {
	t.Parallel()
	m := &Manager{image: "example/brine:v0.42.0"}
	d := describing(podman, "podman:x", "edge-box")
	d.Access, d.Engine.Rootless, d.Features = deploy, true, []agentapi.Feature{agentapi.Feature_FEATURE_CONSOLE}
	got := m.upgradeCommand(d)
	for _, want := range []string{"podman rm -f --ignore brine-agent", " example/brine:v0.42.0 agent --engine podman", `--state-dir "$HOME/brine-agent"`, "--allow-console"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in %s", want, got)
		}
	}
	if strings.Contains(got, agentlink.JoinVariable) {
		t.Error("the command asks for a join code: ", got)
	}
	d.Engine = nil
	if got := m.upgradeCommand(d); got != "" {
		t.Error("no engine: ", got)
	}
	d = describing(docker, "docker:x", "edge-box")
	if got := (&Manager{}).upgradeCommand(d); got != "" {
		t.Error("no image: ", got)
	}
	if got := m.upgradeCommand(d); !strings.HasPrefix(got, "docker stop -t 200 brine-agent && docker rm brine-agent && docker run -d --name brine-agent") {
		t.Error(got)
	}
}

// An agent takes the range for new networks from its Brine's commands, which
// need not say the default.
func TestAgentCommandsCarryTheNetworkRange(t *testing.T) {
	t.Parallel()
	for set, want := range map[string]string{"": "", host.DefaultNetworkRange: "", "10.9.0.0/16": " --network-range 10.9.0.0/16"} {
		m, err := Open(t.TempDir(), Options{Image: "example/brine:v0.42.0", NetworkRange: set, Logf: t.Logf})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(m.Close)
		join, err := m.CreateJoin(t.Context(), JoinRequest{Name: "nas", Access: deploy, Engine: docker, BrineURL: "https://brine.example.com"})
		if err != nil {
			t.Fatal(err)
		}
		upgrade := m.upgradeCommand(describing(docker, "docker:x", "edge-box"))
		// Deploy access upgrades by itself; the agent described here says nothing of it.
		for command, flags := range map[string]string{join.Command: " --self-upgrade" + want, upgrade: want} {
			if !strings.HasSuffix(command, " example/brine:v0.42.0 agent"+flags) {
				t.Errorf("%q: %s", set, command)
			}
		}
	}
}

// An agent of another version is refused when it connects: the host shows why, naming both versions, no client is handed out,
// and the refusal is logged once however often the agent comes back.
func TestAnAgentOfAnotherVersionIsRefusedAtConnect(t *testing.T) {
	t.Parallel()
	m, log, url := ownManager(t, OwnEngine{ID: ownID}, "v0.17.0")
	agentDir := t.TempDir()
	old := describing(docker, "docker:ELSEWHERE", "edge-box")
	old.AgentVersion = "v0.9.0"
	service := &engineHost{describe: old}
	stop := startEngineAgent(t, agentDir, join(t, m, url, "edge", deploy), service)
	testutil.Eventually(t, "the host is refused", func() bool { h, _ := hostNamed(m, "edge"); return h.Refused != "" })
	h, _ := hostNamed(m, "edge")
	for _, want := range []string{"v0.9.0", "v0.17.0", "Upgrade the agent"} {
		if !strings.Contains(h.Refused, want) {
			t.Fatalf("the refusal does not say %q: %q", want, h.Refused)
		}
	}
	if h.RefusedNote != "Agent v0.9.0, Brine v0.17.0" || !strings.HasSuffix(h.Upgrade, " agent --self-upgrade") || h.PairedAt.IsZero() {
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
	if n := strings.Count(log.text(), "Its agent runs Brine v0.9.0"); n != 1 {
		t.Fatalf("refusal logged %d times:\n%s", n, log.text())
	}
}

// Upgrading the agent clears the refusal and the host is used again.
func TestAnUpgradedAgentIsAccepted(t *testing.T) {
	t.Parallel()
	m, _, url := ownManager(t, OwnEngine{ID: ownID}, "v0.17.0")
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
		if h.Refused != "" || h.RefusedNote != "" || h.Upgrade != "" || !h.Connected {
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
	t.Parallel()
	log := &testLog{t: t}
	m, err := Open(t.TempDir(), Options{Image: "example/brine:test", Version: "v0.17.0", Logf: log.logf})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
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
