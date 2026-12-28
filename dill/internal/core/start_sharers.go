package core

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// WithSharers completes what a start or restart of existing containers acts on,
// for services that share the network of another one. That one gets a new
// network when it is restarted, or started while it does not run, and what runs
// in its old one is left without any: it is restarted after it.
//
// selected is the services of the request, with their dependencies unless
// noDeps, and is added to. asked are the services the request names, all when
// empty. It returns those to restart besides the ones that a restart asks for.
func WithSharers(ctx context.Context, engine orchestrator.Engine, stack string, cfg *config.DillConfig,
	selected map[string]*config.Service, asked []string, restart, noDeps bool) ([]string, error) {
	runs := func(name string) (bool, error) {
		status, err := engine.ServiceStatus(ctx, cfg.Services[name].EffectiveContainerName(stack, name))
		if errors.Is(err, orchestrator.ErrNotFound) {
			return false, nil
		}
		if err == nil && status == nil {
			err = errors.New("no status of " + name)
		}
		if err != nil {
			return false, err
		}
		return status.State == "running" || status.State == "restarting", nil
	}
	// only is a service without what it depends on, but for its network.
	only := func(name string) *config.Service {
		copied := *cfg.Services[name]
		copied.DependsOn = nil
		if copied.NetworkOwner != "" {
			copied.DependsOn = []string{copied.NetworkOwner}
		}
		return &copied
	}
	// With noDeps a service that shares a network still needs the one it shares,
	// which is left as it is and so has to run.
	for _, name := range slices.Sorted(maps.Keys(selected)) {
		owner := cfg.Services[name].NetworkOwner
		if owner == "" || !noDeps {
			continue
		}
		if selected[owner] == nil {
			up, err := runs(owner)
			if err != nil {
				return nil, err
			}
			if !up {
				return nil, fmt.Errorf("%w: %s", ErrNetworkOwnerStopped, owner)
			}
			selected[owner] = only(owner)
		}
		selected[name] = only(name)
	}
	var restarted []string
	for _, owner := range slices.Sorted(maps.Keys(selected)) {
		var sharers []string
		for name, service := range cfg.Services {
			if service.NetworkOwner == owner {
				sharers = append(sharers, name)
			}
		}
		if len(sharers) == 0 {
			continue
		}
		if !restart || len(asked) > 0 && !slices.Contains(asked, owner) {
			up, err := runs(owner)
			if err != nil {
				return nil, err
			}
			if up {
				continue // it keeps its network
			}
		}
		slices.Sort(sharers)
		for _, name := range sharers {
			up, err := runs(name)
			if err != nil {
				return nil, err
			}
			if !up {
				continue // nothing to take with it
			}
			if selected[name] == nil {
				selected[name] = only(name)
			}
			restarted = append(restarted, name)
		}
	}
	return restarted, nil
}

// ErrNetworkOwnerStopped refuses to start a service without its dependencies
// while the one whose network it shares does not run.
var ErrNetworkOwnerStopped = errors.New("the service whose network is shared does not run")
