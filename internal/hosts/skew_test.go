package hosts

import (
	"errors"
	"strings"
	"testing"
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
	eventually(t, "the host is refused", func() bool { h, _ := hostNamed(m, "edge"); return h.Refused != "" })
	h, _ := hostNamed(m, "edge")
	for _, want := range []string{"v0.9.0", "v0.17.0", "upgrade the agent"} {
		if !strings.Contains(h.Refused, want) {
			t.Fatalf("the refusal does not say %q: %q", want, h.Refused)
		}
	}
	if h.RefusedNote != "Agent too old for this Brine" || h.PairedAt.IsZero() {
		t.Fatalf("host %+v", h)
	}
	if _, err := m.Client(h.ID); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("client of a refused host: %v", err)
	}
	stop()
	service2 := &engineHost{describe: old}
	startEngineAgent(t, agentDir, "", service2)
	eventually(t, "the host connects again", func() bool {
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
	eventually(t, "the host is refused", func() bool { h, _ := hostNamed(m, "edge"); return h.Refused != "" })
	stop()
	current := describing(docker, "docker:ELSEWHERE", "edge-box")
	current.AgentVersion = "v0.17.0"
	startEngineAgent(t, agentDir, "", &engineHost{describe: current})
	eventually(t, "the host is used", func() bool {
		h, _ := hostNamed(m, "edge")
		if h.Refused != "" || h.RefusedNote != "" || !h.Connected {
			return false
		}
		_, err := m.Client(h.ID)
		return err == nil
	})
}
