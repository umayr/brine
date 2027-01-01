package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

func runStop(ctx context.Context, opts commandOptions, services []string) error {
	fs := flag.NewFlagSet("stop", flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	addActionFlags(fs, &opts)
	addStopFlag(fs, &opts)
	if err := fs.Parse(services); err != nil {
		return usageError{err.Error()}
	}
	services = fs.Args()

	st, err := resolveLabelStack(ctx, opts)
	if err != nil {
		return err
	}
	if len(services) > 0 {
		if err := st.requireConfig("stop"); err != nil {
			return err
		}
	}
	if err := config.CheckNamespaceSelection(st.Config, services); err != nil {
		return err
	}
	sn := st.Name
	engine, err := st.open(ctx, opts)
	if err != nil {
		return err
	}
	defer engine.Close()

	held, err := lockHostState(ctx, opts, engine, st.Engine, sn)
	if err != nil {
		return err
	}
	defer held.release()
	ctx = held.recordedJobs(ctx, sn)

	var names []string
	if len(services) > 0 {
		cfg := st.Config
		if _, err := selectServices(cfg.Services, services, false); err != nil {
			return err
		}
		for _, svc := range services {
			names = append(names, cfg.Services[svc].EffectiveContainerName(sn, svc))
		}
	} else {
		names, err = engine.ListStack(ctx, sn)
		if err != nil {
			return fmt.Errorf("listing stack: %w", err)
		}
		if len(names) == 0 {
			if !opts.Quiet {
				fmt.Fprintf(opts.output(), "no containers found for stack %s\n", sn)
			}
			return nil
		}
	}

	// All are asked before any is stopped.
	if err := askBeforeStop(ctx, opts, engine, sn, st.Config, names); err != nil {
		return err
	}
	if err := beforeStop(ctx, opts, engine, sn, st.Config, names); err != nil {
		return err
	}
	order, err := dag.NewRemovalOrder(st.Config, sn)
	if err != nil {
		return err
	}
	order.SortNames(names)
	serviceForName := func(name string) string {
		for _, svc := range services {
			if st.Config.Services[svc].EffectiveContainerName(sn, svc) == name {
				return svc
			}
		}
		return ""
	}
	// A dry run names them in their order, and without a recipe nothing says
	// which may be stopped together.
	together := st.Config != nil && !opts.DryRun
	errs := make([]error, len(names))
	dag.SideBySide(ctx, together, len(names), func(i, j int) bool {
		return order.Waits(order.DeclaredService(names[i]), order.DeclaredService(names[j]))
	}, func(i int) func() error {
		name := names[i]
		if err := order.Check(order.DeclaredService(name)); err != nil {
			errs[i] = err
			return nil
		}
		if opts.DryRun {
			fmt.Fprintf(opts.output(), "would stop %s\n", name)
			return nil
		}
		service := serviceForName(name)
		return func() error {
			if !opts.Quiet {
				display := strings.TrimPrefix(name, sn+"_")
				printProgress(display, "stopping")
			}
			id, err := orchestrator.OwnedID(ctx, engine, name, sn, service)
			if err != nil || id == "" {
				return err
			}
			if err := dag.StopWhole(ctx, engine, id); err != nil && !errors.Is(err, orchestrator.ErrNotFound) {
				return &orchestrator.ResourceError{Operation: "stop", Resource: name, ID: id, Err: err}
			}
			return nil
		}
	}, func(i int, err error) bool {
		if err != nil {
			errs[i] = err
			order.KeepPrerequisites(order.DeclaredService(names[i]))
		}
		return err != nil && ctx.Err() != nil && errors.Is(err, ctx.Err())
	})
	return errors.Join(errs...)
}

func runStart(ctx context.Context, opts commandOptions, args []string) error {
	return runDirectStart(ctx, opts, args, false)
}
func runRestart(ctx context.Context, opts commandOptions, args []string) error {
	return runDirectStart(ctx, opts, args, true)
}

func runDirectStart(ctx context.Context, opts commandOptions, args []string, restart bool) (retErr error) {
	defer func() {
		if opts.secretMode() {
			retErr = fixedSecretError(retErr)
		}
	}()
	name := "start"
	if restart {
		name = "restart"
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	addActionFlags(fs, &opts)
	addTimeoutFlag(fs, &opts)
	noDeps := fs.Bool("no-deps", false, "do not include service dependencies")
	addSecretsDirFlag(fs, &opts)
	addStopFlag(fs, &opts)
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	cfg, err := loadConfig(ctx, opts)
	if err != nil {
		return err
	}
	if hasSecretGrants(cfg) && !opts.acceptsSecretFiles() {
		return config.ErrSecretUnavailable
	}
	if err := resolveSecretFiles(opts, cfg); err != nil {
		return err
	}
	selected, err := selectServices(cfg.Services, fs.Args(), !*noDeps)
	if err != nil {
		return err
	}
	if *noDeps {
		selected = withoutDependencies(selected)
	}
	stack := resolveStackNameWithOptions(cfg, opts)
	engine, err := openEngine(ctx, cfg, opts)
	if err != nil {
		return err
	}
	defer engine.Close()
	held, err := lockHostState(ctx, opts, engine, cfg.Engine, stack)
	if err != nil {
		return err
	}
	defer held.release()
	ctx = held.recordedJobs(ctx, stack)
	if err := orchestrator.CheckNotMoving(ctx, engine, stack); err != nil {
		return err
	}
	selected = maps.Clone(selected)
	sharers, err := core.WithSharers(ctx, engine, stack, cfg, selected, fs.Args(), restart, *noDeps)
	if err != nil {
		return err
	}
	g, err := dag.Build(selected)
	if err != nil {
		return err
	}
	// What is stopped before it is started again: what a restart names, and what
	// shares the network of a service that gets a new one.
	again := map[string]bool{}
	for service := range selected {
		if restart && (len(fs.Args()) == 0 || slices.Contains(fs.Args(), service)) || slices.Contains(sharers, service) {
			again[service] = true
		}
	}
	ids, err := orchestrator.DirectStartIDs(ctx, engine, stack, selected, cfg.Files, len(fs.Args()) == 0)
	if err != nil {
		return config.ErrSecretUnavailable
	}
	if err := orchestrator.CheckSnapshotIdle(ctx, engine, stack, slices.Collect(maps.Keys(selected))...); err != nil {
		return err
	}
	if opts.DryRun {
		for service := range selected {
			verb := name
			if again[service] {
				verb = "restart"
			}
			fmt.Fprintf(opts.output(), "would %s %s\n", verb, service)
		}
		return nil
	}
	actions := map[string]dag.Action{}
	for service := range selected {
		actions[service] = dag.ActionStart
	}
	run := dag.Options{Engine: engine, Stack: stack, Timeout: opts.Timeout, Actions: actions, Progress: opts.progress(),
		PullSink: func(service string) dag.PullSink { return &plainPullSink{service: service} }}
	// Refuse a missing health check before restart stops anything.
	if err := g.Preflight(ctx, run); err != nil {
		return err
	}
	if err := checkStartStorage(ctx, engine, stack, cfg, selected, again); err != nil {
		return err
	}
	var failures []error
	if len(again) > 0 {
		if !restart || len(fs.Args()) > 0 {
			// The dependency/stale-name census is a safety boundary, not the
			// subset restart mutation set.
			requested := map[string]string{}
			for service := range again {
				container := cfg.Services[service].EffectiveContainerName(stack, service)
				requested[container] = ids[container]
			}
			ids = requested
		}
		// Stop dependents first, in the same stable order as stop.
		order, err := dag.NewRemovalOrder(cfg, stack)
		if err != nil {
			return err
		}
		names := slices.Sorted(maps.Keys(ids))
		order.SortNames(names)
		var containers []string
		for _, name := range names {
			containers = append(containers, ids[name])
		}
		if err := askBeforeStop(ctx, opts, engine, stack, cfg, containers); err != nil {
			return err
		}
		if err := beforeStop(ctx, opts, engine, stack, cfg, containers); err != nil {
			return err
		}
		// Use immutable IDs from the pre-mutation ownership/classification pass.
		// Whatever fails or cancels the restart, what was stopped is started again.
		services := map[string]string{}
		for service, svc := range selected {
			services[svc.EffectiveContainerName(stack, service)] = service
		}
		stopped := 0
		for _, name := range names {
			service := services[name]
			if err := ctx.Err(); err != nil {
				failures = append(failures, err)
				break
			}
			if err := order.Check(service); err != nil {
				failures = append(failures, err)
				continue
			}
			whole, done := dag.Outlast(ctx, dag.StopGrace(selected[service], nil))
			err := engine.StopService(whole, ids[name])
			done()
			if err != nil {
				order.KeepPrerequisites(service)
				failures = append(failures, err)
				continue
			}
			g.Begun(service)
			stopped++
		}
		if len(failures) > 0 && stopped == 0 {
			return errors.Join(failures...)
		}
	}
	var started []string
	run.Started = func(service string) { started = append(started, service) }
	failures = append(failures, g.Run(ctx, run))
	return errors.Join(append(failures, hooksAround(opts, engine, stack, cfg).AfterStart(ctx, started))...)
}

// checkStartStorage looks for the storage of what the command starts, before a
// restart stops anything. What runs already, and is not among again, is left out.
func checkStartStorage(ctx context.Context, engine orchestrator.Engine, stack string, cfg *config.DillConfig, selected map[string]*config.Service, again map[string]bool) error {
	starting := map[string]string{}
	for name, service := range selected {
		container := service.EffectiveContainerName(stack, name)
		if !again[name] {
			status, err := engine.ServiceStatus(ctx, container)
			if err != nil {
				return err
			}
			if status.State == "running" {
				continue
			}
		}
		starting[name] = container
	}
	return core.CheckStartStorage(ctx, engine, stack, cfg, starting)
}
