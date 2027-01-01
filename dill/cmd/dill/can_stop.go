package main

import (
	"context"
	"flag"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// addStopFlag registers the flag of the commands that stop services.
func addStopFlag(fs *flag.FlagSet, opts *commandOptions) {
	fs.BoolVar(&opts.stopAnyway, "stop-anyway", opts.stopAnyway, "stop services without asking their canStop jobs")
}

// askBeforeStop asks the canStop jobs of the services whose containers the
// command is about to stop, unless --stop-anyway says not to. A dry run asks
// nothing, and a stack found by its labels has no recipe to ask with.
func askBeforeStop(ctx context.Context, opts commandOptions, engine orchestrator.Engine, stack string, cfg *config.DillConfig, containers []string) error {
	if opts.stopAnyway || opts.DryRun || cfg == nil || len(cfg.Asked()) == 0 {
		return nil
	}
	asker := &core.Asker{Engine: engine, Stack: stack, Config: cfg}
	asked, err := asker.Asked(ctx, containers)
	if err != nil {
		return err
	}
	var services []string
	for _, a := range asked {
		services = append(services, a.Service)
	}
	// A job that reads a secret needs its file, and only then is it read.
	if cfg.Files == nil && cfg.CanStopSecrets(services) {
		if err := resolveSecretFiles(opts, cfg); err != nil {
			return err
		}
	}
	return asker.Ask(ctx, containers)
}
