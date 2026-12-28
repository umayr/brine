package hosts

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/testutil"
)

// upgrades is a Brine at v0.17.0 with agents of v0.16.0 that answer Upgrade.
type upgrades struct {
	t   *testing.T
	m   *Manager
	url string

	mu    sync.Mutex
	asked []string // the hosts asked, in order
	ended []string // "name: problem" of each attempt
}

type upgradeAgent struct {
	engineHost
	u      *upgrades
	name   string
	dir    string
	answer agentapi.UpgradeCode
	stop   func()
	// gaveUp has it say so on the connection it has.
	gaveUp atomic.Bool
}

func (a *upgradeAgent) Describe(ctx context.Context, in *agentapi.DescribeRequest) (*agentapi.DescribeResponse, error) {
	d, err := a.engineHost.Describe(ctx, in)
	if err == nil && a.gaveUp.Load() {
		d.SelfUpgrade = &agentapi.SelfUpgrade{FailedVersion: "v0.17.0", Failure: agentapi.UpgradeCode_UPGRADE_CODE_ENGINE_FAILED}
	}
	return d, err
}

func (a *upgradeAgent) Upgrade(_ context.Context, in *agentapi.UpgradeRequest) (*agentapi.UpgradeResponse, error) {
	a.u.mu.Lock()
	defer a.u.mu.Unlock()
	a.u.asked = append(a.u.asked, a.name+" "+in.GetVersion())
	return &agentapi.UpgradeResponse{Code: a.answer}, nil
}

func newUpgrades(t *testing.T) *upgrades {
	retries, busy, tick := upgradeRetries, upgradeBusy, upgradeTick
	upgradeRetries, upgradeBusy, upgradeTick = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}, time.Millisecond, time.Millisecond
	t.Cleanup(func() { upgradeRetries, upgradeBusy, upgradeTick = retries, busy, tick })
	m, _, url := ownManager(t, OwnEngine{ID: ownID}, "v0.17.0")
	return &upgrades{t: t, m: m, url: url}
}

func (u *upgrades) run(auto bool) {
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		u.m.RunUpgrades(ctx, Upgrades{Auto: func() bool { return auto }, Record: func(_, name, _ string) func(string) {
			return func(problem string) {
				u.mu.Lock()
				defer u.mu.Unlock()
				u.ended = append(u.ended, name+": "+problem)
			}
		}})
	}()
	u.t.Cleanup(func() { cancel(); <-ended })
}

// agent starts the agent of a host, described as change leaves it.
func (u *upgrades) agent(name string, change func(*agentapi.DescribeResponse)) *upgradeAgent {
	a := &upgradeAgent{u: u, name: name, dir: u.t.TempDir(), answer: agentapi.UpgradeCode_UPGRADE_CODE_STARTED}
	d := describing(docker, "docker:"+name, name)
	d.AgentVersion, d.SelfUpgrade = "v0.16.0", &agentapi.SelfUpgrade{}
	if change != nil {
		change(d)
	}
	a.describe = d
	a.start(join(u.t, u.m, u.url, name, deploy))
	testutil.Eventually(u.t, name+" is refused", func() bool { h, _ := hostNamed(u.m, name); return h.Refused != "" })
	return a
}

func (a *upgradeAgent) start(code string) {
	a.stop = startRunning(a.u.t, a.dir, code, a)
}

// replace is the agent coming back as change leaves it.
func (a *upgradeAgent) replace(change func(*agentapi.DescribeResponse)) {
	a.stop()
	d := proto.Clone(a.describe).(*agentapi.DescribeResponse)
	change(d)
	a.describe = d
	a.start("")
}

func current(d *agentapi.DescribeResponse) { d.AgentVersion = "v0.17.0" }

func (u *upgrades) calls() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.asked)
}

func (u *upgrades) host(name string) Host {
	h, _ := hostNamed(u.m, name)
	return h
}

func (u *upgrades) waitCalls(want ...string) {
	u.t.Helper()
	testutil.Eventually(u.t, "the calls", func() bool { return slices.Equal(u.calls(), want) })
}

func TestAgentsAreUpgradedOneAtATime(t *testing.T) {
	u := newUpgrades(t)
	a, b := u.agent("alpha", nil), u.agent("beta", nil)
	u.run(true)
	u.waitCalls("alpha v0.17.0")
	if h := u.host("alpha"); h.Upgrading != "v0.17.0" || h.CanUpgrade || h.Connected {
		t.Fatalf("%+v", h)
	}
	// Beta waits for alpha to be back.
	time.Sleep(20 * time.Millisecond)
	u.waitCalls("alpha v0.17.0")
	a.replace(current)
	u.waitCalls("alpha v0.17.0", "beta v0.17.0")
	b.replace(current)
	testutil.Eventually(t, "both are used", func() bool {
		u.mu.Lock()
		defer u.mu.Unlock()
		return slices.Equal(u.ended, []string{"alpha: ", "beta: "})
	})
	if h := u.host("beta"); h.Refused != "" || h.Upgrading != "" || h.UpgradeFailed != "" || !h.Connected {
		t.Fatalf("%+v", h)
	}
}

func TestAFailedUpgradeIsTriedThreeMoreTimesAndStopsTheQueue(t *testing.T) {
	u := newUpgrades(t)
	a := u.agent("alpha", nil)
	u.agent("beta", nil)
	a.answer = agentapi.UpgradeCode_UPGRADE_CODE_PULL_FAILED
	u.run(true)
	u.waitCalls("alpha v0.17.0", "alpha v0.17.0", "alpha v0.17.0", "alpha v0.17.0")
	time.Sleep(30 * time.Millisecond)
	u.waitCalls("alpha v0.17.0", "alpha v0.17.0", "alpha v0.17.0", "alpha v0.17.0")
	h := u.host("alpha")
	if h.UpgradeFailed != "The host could not pull the new image." || !h.UpgradeRetry.IsZero() || !h.CanUpgrade {
		t.Fatalf("%+v", h)
	}
	// A person can try it again, and another host.
	if err := u.m.UpgradeAgent(u.host("beta").ID); err != nil {
		t.Fatal(err)
	}
	testutil.Eventually(t, "beta is asked", func() bool { return slices.Contains(u.calls(), "beta v0.17.0") })
}

func TestAnAgentThatWentBackIsAFailure(t *testing.T) {
	u := newUpgrades(t)
	upgradeRetries = []time.Duration{time.Hour}
	a := u.agent("alpha", nil)
	u.run(true)
	u.waitCalls("alpha v0.17.0")
	a.replace(func(d *agentapi.DescribeResponse) {
		d.SelfUpgrade = &agentapi.SelfUpgrade{FailedVersion: "v0.17.0", Failure: agentapi.UpgradeCode_UPGRADE_CODE_NEVER_CONNECTED}
	})
	testutil.Eventually(t, "the failure shows", func() bool {
		h := u.host("alpha")
		return h.Upgrading == "" && h.UpgradeFailed != "" && !h.UpgradeRetry.IsZero()
	})
	if h := u.host("alpha"); h.UpgradeFailed != upgradeFailure(agentapi.UpgradeCode_UPGRADE_CODE_NEVER_CONNECTED) {
		t.Fatal(h.UpgradeFailed)
	}
}

func TestAnUpgradeGivenUpWithoutReconnectingIsAFailure(t *testing.T) {
	u := newUpgrades(t)
	upgradeRetries = []time.Duration{time.Hour}
	a := u.agent("alpha", nil)
	u.run(true)
	u.waitCalls("alpha v0.17.0")
	a.gaveUp.Store(true)
	testutil.Eventually(t, "the failure shows", func() bool {
		return u.host("alpha").UpgradeFailed == upgradeFailure(agentapi.UpgradeCode_UPGRADE_CODE_ENGINE_FAILED)
	})
}

func TestABusyHostIsAskedAgainAndIsNoFailure(t *testing.T) {
	u := newUpgrades(t)
	upgradeRetries = nil // a failure would end it
	a := u.agent("alpha", nil)
	a.answer = agentapi.UpgradeCode_UPGRADE_CODE_BUSY
	u.run(true)
	testutil.Eventually(t, "asked again", func() bool { return len(u.calls()) > 3 })
	if h := u.host("alpha"); h.UpgradeFailed != "" {
		t.Fatal(h.UpgradeFailed)
	}
}

func TestWithTheSettingOffOnlyAPersonUpgrades(t *testing.T) {
	u := newUpgrades(t)
	u.agent("alpha", nil)
	u.run(false)
	time.Sleep(20 * time.Millisecond)
	u.waitCalls()
	if !u.host("alpha").CanUpgrade {
		t.Fatal("no button")
	}
	if err := u.m.UpgradeAgent(u.host("alpha").ID); err != nil {
		t.Fatal(err)
	}
	u.waitCalls("alpha v0.17.0")
}

func TestAgentsThatCannotBeAsked(t *testing.T) {
	u := newUpgrades(t)
	off := func(code agentapi.UpgradeCode) func(*agentapi.DescribeResponse) {
		return func(d *agentapi.DescribeResponse) { d.SelfUpgrade.Refusal = code }
	}
	for name, change := range map[string]func(*agentapi.DescribeResponse){
		"older-than-the-call": func(d *agentapi.DescribeResponse) { d.SelfUpgrade = nil },
		"newer":               func(d *agentapi.DescribeResponse) { d.AgentVersion = "v0.18.0" },
		"no-release":          func(d *agentapi.DescribeResponse) { d.AgentVersion = "dev" },
		"off":                 off(agentapi.UpgradeCode_UPGRADE_CODE_OFF),
		"managed":             off(agentapi.UpgradeCode_UPGRADE_CODE_MANAGED),
	} {
		t.Run(name, func(t *testing.T) {
			u.t = t
			u.agent(name, change)
			h := u.host(name)
			if h.CanUpgrade || !errors.Is(u.m.UpgradeAgent(h.ID), ErrNoUpgrade) {
				t.Fatal("it can be asked")
			}
			// Run beside what manages it, the command would add a second agent.
			if (h.Upgrade == "") != (name == "managed") {
				t.Fatalf("command %q", h.Upgrade)
			}
		})
	}
	u.t = t
	u.run(true)
	time.Sleep(20 * time.Millisecond)
	u.waitCalls()
	if err := u.m.UpgradeAgent("0000000000000000"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}
