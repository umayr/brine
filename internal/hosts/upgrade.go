package hosts

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/umayr/brine/internal/agentapi"
)

// Brine has the agents of an earlier release upgrade themselves, one host at a
// time, each only after the one before is back. A failure stops that until it
// is tried again, and after the last try until a person deals with it.
var (
	upgradeRetries = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}
	// upgradeBusy is when an agent with work running is asked again.
	upgradeBusy = time.Minute
	// upgradeCall bounds the call, in which the host pulls the image, and
	// upgradeBack the wait for the agent after it: its stop timeout of 200s,
	// the 2 minutes the new one has to connect, and the way back.
	upgradeCall = 15 * time.Minute
	upgradeBack = 8 * time.Minute
	upgradeTick = time.Second
)

// upgrade is what Brine knows of upgrading one host since it started.
type upgrade struct {
	asked, running bool // by a person, and under way
	failures       int
	failed         string
	next           time.Time // not before
}

// Upgrades is what Brine's server has to do with upgrading agents.
type Upgrades struct {
	// Auto is the setting "Upgrade agents by themselves", on now.
	Auto func() bool
	// Record is told of each attempt as it begins, and what it returns how it
	// ended: with why it did not work, or "".
	Record func(id, name, version string) (ended func(problem string))
}

// upgradable reports whether the agent that describes itself as d can be asked
// to upgrade itself to this Brine's release.
func (m *Manager) upgradable(d *agentapi.DescribeResponse) bool {
	u := d.GetSelfUpgrade()
	return u != nil && u.Refusal == agentapi.UpgradeCode_UPGRADE_CODE_UNSPECIFIED && agentapi.Older(d.GetAgentVersion(), m.version)
}

// signal wakes RunUpgrades.
func (m *Manager) signal() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// upgraded forgets what did not work for a host that is in use. m.mu is held.
func (m *Manager) upgraded(id string) {
	if u := m.upgrades[id]; u != nil {
		u.asked, u.failures, u.failed, u.next = false, 0, "", time.Time{}
	}
}

// describeUpgrade fills in what host says of upgrading. m.mu is held.
func (m *Manager) describeUpgrade(host *Host, connected bool) {
	var u upgrade
	if known := m.upgrades[host.ID]; known != nil {
		u = *known
	}
	// Once the new agent is accepted, nothing is being replaced any more.
	if (u.asked || u.running) && host.Refused != "" {
		host.Upgrading = m.version
		return
	}
	d := host.Description
	if host.Refused == "" || !agentapi.Older(d.GetAgentVersion(), m.version) {
		return
	}
	said := d.GetSelfUpgrade()
	switch {
	case said == nil:
		host.UpgradeNote = "Its agent is too old to upgrade itself: run the command once."
	case said.Refusal != agentapi.UpgradeCode_UPGRADE_CODE_UNSPECIFIED:
		host.UpgradeNote = upgradeNote(said.Refusal)
	default:
		host.CanUpgrade = connected
		host.UpgradeFailed, host.UpgradeRetry = u.failed, u.next
		// What an agent remembers from before Brine started.
		if u.failures == 0 && said.FailedVersion == m.version && said.Failure != agentapi.UpgradeCode_UPGRADE_CODE_UNSPECIFIED {
			host.UpgradeFailed = upgradeFailure(said.Failure)
		}
	}
}

// upgradeNote says why an agent cannot upgrade itself.
func upgradeNote(code agentapi.UpgradeCode) string {
	switch code {
	case agentapi.UpgradeCode_UPGRADE_CODE_OFF:
		return "Its agent is not allowed to upgrade itself. The command keeps it so; add --self-upgrade to change that."
	case agentapi.UpgradeCode_UPGRADE_CODE_NO_CONTAINER:
		return "Its agent is not in a container. Install this version of brine on the host and restart the agent."
	case agentapi.UpgradeCode_UPGRADE_CODE_MANAGED:
		return "Compose, systemd or another manager runs its agent. Put the new image there and start it again."
	case agentapi.UpgradeCode_UPGRADE_CODE_UNSUPPORTED:
		return "Its agent cannot replace its container: its folder is not on a mount, or its image names no repository."
	case agentapi.UpgradeCode_UPGRADE_CODE_ENGINE_FAILED:
		return "Its agent could not ask its engine about its own container."
	}
	return "Its agent cannot upgrade itself."
}

// upgradeFailure says why an upgrade did not work.
func upgradeFailure(code agentapi.UpgradeCode) string {
	switch code {
	case agentapi.UpgradeCode_UPGRADE_CODE_PULL_FAILED:
		return "The host could not pull the new image."
	case agentapi.UpgradeCode_UPGRADE_CODE_ENGINE_FAILED:
		return "The host's engine could not start the new agent, so the old one stays."
	case agentapi.UpgradeCode_UPGRADE_CODE_NEVER_CONNECTED:
		return "The new agent did not connect within 2 minutes, so the old one runs again."
	}
	return upgradeNote(code)
}

// UpgradeAgent implements Pairing.
func (m *Manager) UpgradeAgent(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.index(id)
	if i < 0 {
		return ErrNotFound
	}
	if !m.host(m.saved[i]).CanUpgrade {
		return ErrNoUpgrade
	}
	u := m.upgradeOf(id)
	// A person's try starts the retries again.
	u.asked, u.failures, u.failed, u.next = true, 0, "", time.Time{}
	m.signal()
	return nil
}

func (m *Manager) upgradeOf(id string) *upgrade {
	u := m.upgrades[id]
	if u == nil {
		u = &upgrade{}
		m.upgrades[id] = u
	}
	return u
}

// RunUpgrades upgrades agents until ctx ends.
func (m *Manager) RunUpgrades(ctx context.Context, with Upgrades) {
	for ctx.Err() == nil {
		if id, client, ok := m.nextUpgrade(with.Auto()); ok {
			m.runUpgrade(ctx, with, id, client)
			continue
		}
		select {
		case <-ctx.Done():
		case <-m.wake:
		case <-time.After(upgradeTick):
		}
	}
}

// nextUpgrade picks the host to upgrade now, if any, and marks it as under way.
func (m *Manager) nextUpgrade(auto bool) (id string, client agentapi.HostServiceClient, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	saved := slices.SortedFunc(slices.Values(m.saved), func(a, b savedHost) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.ID, b.ID))
	})
	now := m.now()
	take := func(id string) bool {
		s, connected := m.live[id]
		status := m.status[id]
		if !connected || status.Refused == "" || !m.upgradable(status.Description) {
			return false
		}
		u := m.upgradeOf(id)
		if !u.asked && (now.Before(u.next) || u.failures > len(upgradeRetries)) {
			return false
		}
		u.asked, u.running = false, true
		client = agentapi.NewHostServiceClient(s.client)
		return true
	}
	for _, h := range saved {
		if u := m.upgrades[h.ID]; u != nil && u.asked && take(h.ID) {
			return h.ID, client, true
		}
	}
	if !auto {
		return "", nil, false
	}
	// A host that did not work comes first, and holds up the others.
	for _, h := range saved {
		if u := m.upgrades[h.ID]; u != nil && u.failures > 0 && m.status[h.ID].Refused != "" {
			return h.ID, client, take(h.ID)
		}
	}
	for _, h := range saved {
		if take(h.ID) {
			return h.ID, client, true
		}
	}
	return "", nil, false
}

// runUpgrade asks one agent to upgrade and waits to see it back.
func (m *Manager) runUpgrade(ctx context.Context, with Upgrades, id string, client agentapi.HostServiceClient) {
	m.mu.Lock()
	name := ""
	if i := m.index(id); i >= 0 {
		name = m.saved[i].Name
	}
	began, version := m.now(), m.version
	m.mu.Unlock()
	ended := with.Record(id, name, version)
	m.logf("host %s: upgrading its agent to %s", id, version)

	call, cancel := context.WithTimeout(ctx, upgradeCall)
	answer, err := client.Upgrade(call, &agentapi.UpgradeRequest{Version: version})
	cancel()
	problem := ""
	switch code := status.Code(err); {
	case code == codes.InvalidArgument || code == codes.PermissionDenied || code == codes.Unimplemented:
		problem = "The agent did not take the upgrade."
	case err != nil:
		// The connection broke, perhaps because the agent is being replaced.
		problem = m.awaitUpgrade(ctx, id, began)
	case answer.Code == agentapi.UpgradeCode_UPGRADE_CODE_STARTED:
		problem = m.awaitUpgrade(ctx, id, began)
	case answer.Code == agentapi.UpgradeCode_UPGRADE_CODE_BUSY:
		m.mu.Lock()
		if u := m.upgrades[id]; u != nil {
			u.running, u.next = false, m.now().Add(upgradeBusy)
		}
		m.mu.Unlock()
		ended("The host is busy. Brine tries again shortly.")
		return
	default:
		problem = upgradeFailure(answer.Code)
	}
	if ctx.Err() != nil {
		return // Brine is stopping, which says nothing of the host
	}
	m.mu.Lock()
	if u := m.upgrades[id]; u != nil {
		u.running = false
		if problem != "" {
			u.failures++
			u.failed, u.next = problem, time.Time{}
			if u.failures <= len(upgradeRetries) {
				u.next = m.now().Add(upgradeRetries[u.failures-1])
			}
		}
	}
	m.mu.Unlock()
	if problem == "" {
		m.logf("host %s: its agent runs %s now", id, version)
	} else {
		m.logf("host %s: upgrading its agent did not work: %s", id, problem)
	}
	ended(problem)
}

// awaitUpgrade waits for the host's agent to describe itself as upgraded, or as
// gone back, and returns why it did not work, or "".
func (m *Manager) awaitUpgrade(ctx context.Context, id string, began time.Time) string {
	deadline := time.After(upgradeBack)
	for {
		m.mu.Lock()
		paired, host := m.index(id) >= 0, m.status[id]
		m.mu.Unlock()
		d := host.Description
		switch said := d.GetSelfUpgrade(); {
		case !paired:
			return "The host was removed."
		case !host.DescribedAt.After(began):
		case d.GetAgentVersion() == m.version:
			return ""
		case said.GetFailedVersion() == m.version && said.GetFailure() != agentapi.UpgradeCode_UPGRADE_CODE_UNSPECIFIED:
			return upgradeFailure(said.GetFailure())
		}
		// Not m.wake alone: a signal can come before the wait.
		select {
		case <-ctx.Done():
			return ""
		case <-deadline:
			return "The agent did not come back."
		case <-m.wake:
		case <-time.After(upgradeTick):
		}
	}
}
