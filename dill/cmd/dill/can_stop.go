package main

import (
	"context"
	"flag"
	"maps"
	"slices"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	logger "github.com/umayr/brine/dill/internal/log"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/secretfiles"
)

// addStopFlag registers the flag of the commands that stop services.
func addStopFlag(fs *flag.FlagSet, opts *commandOptions) {
	fs.BoolVar(&opts.stopAnyway, "stop-anyway", opts.stopAnyway, "stop services without asking their canStop jobs, and also when a beforeStop job fails")
}

// askBeforeStop asks the canStop jobs of the services whose containers the
// command is about to stop, unless --stop-anyway says not to. A dry run asks
// nothing, and a stack found by its labels has no recipe to ask with.
func askBeforeStop(ctx context.Context, opts commandOptions, engine orchestrator.Engine, stack string, cfg *config.DillConfig, containers []string) error {
	if opts.stopAnyway || opts.DryRun || cfg == nil || len(cfg.Asked()) == 0 {
		return nil
	}
	asker := &core.Asker{Engine: engine, Stack: stack, Config: cfg, Hidden: hiding(opts)}
	asked, err := asker.Asked(ctx, containers)
	if err != nil {
		return err
	}
	var services []string
	for _, a := range asked {
		services = append(services, a.Service)
	}
	if err := readHookSecrets(opts, cfg, "canStop", services); err != nil {
		return err
	}
	return asker.Ask(ctx, containers)
}

// beforeStop runs the beforeStop jobs of the services whose containers the
// command is about to stop. With --stop-anyway a failure stops nothing.
func beforeStop(ctx context.Context, opts commandOptions, engine orchestrator.Engine, stack string, cfg *config.DillConfig, containers []string) error {
	if opts.DryRun || cfg == nil || !cfg.HasHook("beforeStop") {
		return nil
	}
	around := hooksAround(opts, engine, stack, cfg)
	services, err := around.Stopping(ctx, containers)
	if err != nil {
		return err
	}
	if err := readHookSecrets(opts, cfg, "beforeStop", services); err != nil {
		return err
	}
	return around.BeforeStop(ctx, containers)
}

// A job that reads a secret needs its file, and only then is it read.
func readHookSecrets(opts commandOptions, cfg *config.DillConfig, phase string, services []string) error {
	if (cfg.Files == nil || cfg.Files.Unread) && cfg.HookSecrets(phase, services) {
		return resolveSecretFiles(opts, cfg)
	}
	return nil
}

// hiding is what no line that an app said is shown with: the variables the
// recipe reads, and what the stack's secret files hold.
func hiding(opts commandOptions) core.Hiding {
	// A folder that is refused reads nothing, so lines are left out.
	root, _ := secretfiles.NewRoot(opts.secretsRoot())
	return core.Hiding{Values: config.KnownValues(config.ReadVariables(opts.ConfigFile, nil), nil), Secrets: root}
}

// hooksAround runs the beforeStop and afterStart jobs of a command.
func hooksAround(opts commandOptions, engine orchestrator.Engine, stack string, cfg *config.DillConfig) *core.Around {
	return &core.Around{Engine: engine, Stack: stack, Config: cfg, Anyway: stoppedAnyway(opts, cfg), Hidden: hiding(opts), Limit: opts.Timeout, Begin: printedHook(opts)}
}

// stoppedAnyway are the services that --stop-anyway names: all of them.
func stoppedAnyway(opts commandOptions, cfg *config.DillConfig) []string {
	if !opts.stopAnyway || cfg == nil {
		return nil
	}
	return slices.Collect(maps.Keys(cfg.Services))
}

// printedHook prints each beforeStop and afterStart job as it runs, and a
// failure that is passed over.
func printedHook(opts commandOptions) func(core.HookRun) (func(core.HookEnd), error) {
	return func(h core.HookRun) (func(core.HookEnd), error) {
		if !opts.Quiet {
			printProgress(h.Job, h.Phase)
		}
		return func(end core.HookEnd) {
			if end.Err != nil && h.Anyway {
				logger.Warn("the job failed, and the service is stopped anyway", "err", end.Err)
			}
		}, nil
	}
}
