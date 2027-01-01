package core

import (
	"context"
	"fmt"
	"slices"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// running visits, each after those that run before it, the jobs that running
// names runs. A manual job is only checked, unless it is the one named.
func (r *jobRun) running(names []string, visit func(string, *config.Job) error) error {
	seen := map[string]bool{}
	var walk func(string) error
	walk = func(n string) error {
		j := r.cfg.Jobs[n]
		// A job with runIn has no container, and so nothing to make ready.
		if seen[n] || j == nil || j.RunIn != "" || (j.Manual() && n != r.named) {
			return nil
		}
		seen[n] = true
		for _, d := range j.AfterJobs {
			if err := walk(d); err != nil {
				return err
			}
		}
		return visit(n, j)
	}
	for _, n := range names {
		if err := walk(n); err != nil {
			return err
		}
	}
	return nil
}

// onStackNetwork reports whether a job that running names runs joins the
// network named after the stack.
func (r *jobRun) onStackNetwork(names []string) bool {
	on := false
	_ = r.running(names, func(_ string, j *config.Job) error {
		on = on || j.Workload().OnStackNetwork()
		return nil
	})
	return on
}

// checkEngine refuses what the engine cannot do with the job's networks,
// devices and logs, and an external network that is not there or a managed one
// that is not the stack's. It changes nothing.
func (r *jobRun) checkEngine(ctx context.Context, n string, j *config.Job) error {
	if err := validateJobCapabilities(r.cfg, n); err != nil {
		return err
	}
	if len(j.Devices) > 0 {
		if err := r.engine.CheckDevices(ctx, n, j.Devices); err != nil {
			return orchestrator.ForJob(err, n)
		}
	}
	networks, err := j.ResolveNetworks(r.stack)
	if err != nil || len(networks) == 0 {
		return err
	}
	if err := r.engine.CheckNetworkAttachments(n, len(networks)); err != nil {
		return orchestrator.ForJob(err, n)
	}
	if err := r.engine.CheckNetworkAddressing(ctx, n, networks); err != nil {
		return orchestrator.ForJob(err, n)
	}
	for _, network := range networks {
		if network.Implicit {
			continue
		}
		if _, err := r.engine.PlanNetwork(ctx, r.stack, network); err != nil {
			return fmt.Errorf("job %q: %w", n, err)
		}
	}
	return nil
}

// validateJobCapabilities is ValidateCapabilities for a job.
func validateJobCapabilities(cfg *config.DillConfig, name string) error {
	j := cfg.Jobs[name]
	if j == nil {
		return nil // refused where the job is looked up
	}
	err := orchestrator.ValidateCapabilities(cfg.Engine, map[string]*config.Service{name: j.Workload()})
	return orchestrator.ForJob(err, name)
}

// hookedCapabilities refuses, before anything else, a job that a hook of the
// services runs and the engine cannot run.
func hookedCapabilities(cfg *config.DillConfig, services map[string]*config.Service) error {
	var names []string
	for _, s := range services {
		for _, phase := range []string{"beforeStop", "beforeUp", "check", "afterUp", "afterStart"} {
			for _, change := range []string{"create", "replace"} {
				names = append(names, config.MatchedJobs(s.Hooks, phase, change)...)
			}
		}
	}
	slices.Sort(names)
	return (&jobRun{cfg: cfg}).running(names, func(n string, _ *config.Job) error { return validateJobCapabilities(cfg, n) })
}

// makeNetworks has the declared networks that the job joins made, and returns
// its attachments.
func (r *jobRun) makeNetworks(ctx context.Context, j *config.Job) ([]config.ResolvedNetwork, error) {
	networks, err := j.ResolveNetworks(r.stack)
	if err != nil || len(networks) == 0 {
		return nil, err
	}
	ensure := func(ctx context.Context) error { return r.engine.EnsureAddressedNetworks(ctx, r.stack, networks) }
	if err := dag.Whole(ctx, 0, ensure); err != nil {
		return nil, err
	}
	return networks, nil
}

// makeAddressedNetworks creates, before anything is removed or started, the
// networks with a driver or subnets that the jobs join, as a deployment does
// for its services: an engine may refuse one.
func (r *jobRun) makeAddressedNetworks(ctx context.Context, names []string) error {
	var addressed []config.ResolvedNetwork
	if err := r.running(names, func(n string, j *config.Job) error {
		networks, err := j.ResolveNetworks(r.stack)
		for _, network := range networks {
			if network.Settings != nil {
				addressed = append(addressed, network)
			}
		}
		return err
	}); err != nil || len(addressed) == 0 {
		return err
	}
	return r.engine.EnsureAddressedNetworks(ctx, r.stack, addressed)
}
