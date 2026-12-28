package main

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/web"
)

// fixtureUpgrades pairs hosts whose agents are a release behind: one that
// upgrades in a few seconds, one that stays upgrading, one that went back and
// one that cannot. Upgrading by itself is off, so that each waits for a test.
func fixtureUpgrades(d *web.Deps) (func(), error) {
	root, err := os.MkdirTemp("", "brine-fixture-upgrades-")
	if err != nil {
		return nil, err
	}
	lab, err := hosttest.NewLab(root, release)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	cleanup := func() { cancel(); lab.Close(); _ = os.RemoveAll(root) }
	started := func() agentapi.UpgradeCode { return agentapi.UpgradeCode_UPGRADE_CODE_STARTED }
	for _, h := range []struct {
		name  string
		said  *agentapi.SelfUpgrade
		comes bool // back as the new release
	}{
		{"cabin", &agentapi.SelfUpgrade{}, true},
		{"porch", &agentapi.SelfUpgrade{}, false},
		{"depot", &agentapi.SelfUpgrade{FailedVersion: release, Failure: agentapi.UpgradeCode_UPGRADE_CODE_NEVER_CONNECTED}, false},
		{"loft", &agentapi.SelfUpgrade{Refusal: agentapi.UpgradeCode_UPGRADE_CODE_MANAGED}, false},
	} {
		description := describe("Debian 13", 4, 8*gib, engDocker, "27.4.0", "eng-"+h.name)
		description.AgentVersion, description.SelfUpgrade = earlier, h.said
		service := &hosttest.Service{Description: description, Upgrades: started}
		var agent *hosttest.Agent
		if h.comes {
			service.Upgrades = func() agentapi.UpgradeCode {
				go func() {
					time.Sleep(4 * time.Second)
					agent.Stop()
					service.Description.AgentVersion = release
					if err := agent.Reconnect(lab.Manager(), h.name); err != nil {
						log.Print(err)
					}
				}()
				return agentapi.UpgradeCode_UPGRADE_CODE_STARTED
			}
		}
		if agent, err = lab.Pair(h.name, deploy, service); err != nil {
			cleanup()
			return nil, err
		}
	}
	d.Paired, d.Pairing = lab.Manager(), lab.Manager()
	// With a place for update checks, for the setting of Settings → Updates.
	d.Deploys, err = deploys.New(deploys.Deps{Stacks: d.Stacks, Requests: hosttest.Requests(nil, hostdeploy.NewStore(filepath.Join(root, "host-deploys"))),
		Hosts: &deploys.Hosts{Paired: lab.Manager()}, Dill: d.Agent.Dill(), Git: d.Git, Timeout: d.DeployTimeout,
		Checks: filepath.Join(root, "update-checks.json")})
	if err != nil {
		cleanup()
		return nil, err
	}
	go lab.Manager().RunUpgrades(ctx, hosts.Upgrades{Auto: func() bool { return false }, Record: func(string, string, string) func(string) { return func(string) {} }})
	return cleanup, nil
}
