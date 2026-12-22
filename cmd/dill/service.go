package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/umayr/dill/internal/config"
	"github.com/umayr/dill/internal/dag"
	"github.com/umayr/dill/internal/orchestrator"
)

func runStop(ctx context.Context, opts commandOptions, services []string) error {
	fs := flag.NewFlagSet("stop", flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	addActionFlags(fs, &opts)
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
	capture, captureErr := opts.checkedCapture("stop", sn)
	if captureErr != nil {
		return captureErr
	}
	if capture != nil && (len(services) != 0 || opts.DryRun || capture.stopIDs == nil) {
		return errNamedCaptureUnavailable
	}
	engine, err := newEngine(ctx, st.Engine, opts)
	if err != nil {
		return err
	}
	defer engine.Close()

	release, err := lockHostStack(ctx, opts, engine, st.Engine, sn)
	if err != nil {
		return err
	}
	defer release()

	var names []string
	if capture != nil {
		for name, id := range capture.stopIDs {
			if id == "" {
				return errNamedCaptureUnavailable
			}
			names = append(names, name)
		}
		sort.Strings(names)
	} else if len(services) > 0 {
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
	// Operation receipts require a whole-target ownership census before the
	// first stop. Bind the intent to immutable IDs so a later name reuse cannot
	// redirect it. Legacy stop retains independent best-effort behavior.
	captured := map[string]string{}
	if capture != nil {
		for name, id := range capture.stopIDs {
			captured[name] = id
		}
	} else if opts.operation != nil {
		for _, name := range names {
			id, err := orchestrator.OwnedID(ctx, engine, name, sn, serviceForName(name))
			if err != nil {
				return err
			}
			captured[name] = id
		}
	}

	var errs []error
	for _, name := range names {
		if err := order.Check(order.DeclaredService(name)); err != nil {
			errs = append(errs, err)
			continue
		}
		if opts.DryRun {
			fmt.Fprintf(opts.output(), "would stop %s\n", name)
			continue
		}
		if !opts.Quiet {
			display := strings.TrimPrefix(name, sn+"_")
			printProgress(display, "stopping")
		}
		id := captured[name]
		if opts.operation == nil {
			var err error
			id, err = orchestrator.OwnedID(ctx, engine, name, sn, serviceForName(name))
			if err != nil {
				order.KeepPrerequisites(order.DeclaredService(name))
				errs = append(errs, err)
				continue
			}
		}
		if id == "" {
			continue
		}
		if err := engine.StopService(ctx, id); err != nil && !errors.Is(err, orchestrator.ErrNotFound) {
			order.KeepPrerequisites(order.DeclaredService(name))
			errs = append(errs, &orchestrator.ResourceError{Operation: "stop", Resource: name, ID: id, Err: err})
		}
	}
	return errors.Join(errs...)
}

// Direct start/restart never substitutes a prior plan for checked up.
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
	if ctx, err = resolveSecretFiles(ctx, opts, cfg); err != nil {
		return err
	}
	selected, err := selectServices(cfg.Services, fs.Args(), !*noDeps)
	if err != nil {
		return err
	}
	for n, s := range cfg.Services {
		if s.NetworkOwner != "" && (selected[n] != nil || selected[s.NetworkOwner] != nil) {
			return fmt.Errorf("use ordinary up to reconcile managed network owner %q and its consumers", s.NetworkOwner)
		}
	}
	if *noDeps {
		selected = withoutDependencies(selected)
	}
	g, err := dag.Build(selected)
	if err != nil {
		return err
	}
	stack := resolveStackNameWithOptions(cfg, opts)
	capture, captureErr := opts.checkedCapture(name, stack)
	if captureErr != nil {
		return captureErr
	}
	if capture != nil && (len(fs.Args()) != 0 || *noDeps || opts.DryRun || capture.serviceIDs == nil || len(capture.serviceIDs) != len(selected)) {
		return errNamedCaptureUnavailable
	}
	engine, err := openEngine(ctx, cfg, opts)
	if err != nil {
		return err
	}
	defer engine.Close()
	release, err := lockHostStack(ctx, opts, engine, cfg.Engine, stack)
	if err != nil {
		return err
	}
	defer release()
	ids := map[string]string{}
	if capture != nil {
		for service, svc := range selected {
			id, ok := capture.serviceIDs[service]
			if !ok || id == "" {
				return errNamedCaptureUnavailable
			}
			ids[svc.EffectiveContainerName(stack, service)] = id
		}
	} else {
		ids, err = orchestrator.DirectStartIDs(ctx, engine, stack, selected, len(fs.Args()) == 0)
		if err != nil {
			return config.ErrSecretUnavailable
		}
	}
	for service, svc := range selected {
		if svc.Snapshot == nil {
			continue
		}
		if err := orchestrator.CheckSnapshotIdle(ctx, engine, stack, service); err != nil {
			return err
		}
	}
	if opts.DryRun {
		for service := range selected {
			fmt.Fprintf(opts.output(), "would %s %s\n", name, service)
		}
		return nil
	}
	actions := map[string]dag.Action{}
	for service := range selected {
		actions[service] = dag.ActionStart
	}
	mkSink := dag.MakePullSink(func(service string) dag.PullSink { return &plainPullSink{service: service} })
	// Refuse a missing health check before restart stops anything.
	if err := g.Preflight(ctx, engine, stack, opts.Timeout, actions, mkSink); err != nil {
		return err
	}
	if restart {
		if len(fs.Args()) > 0 {
			// The dependency/stale-name census is a safety boundary, not the
			// subset restart mutation set. Preserve explicitly requested names.
			requested := map[string]string{}
			for _, service := range fs.Args() {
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
		// Use immutable IDs from the pre-mutation ownership/classification pass.
		// Any stop failure aborts rather than proceeding with an uncertain restart.
		var failures []error
		for _, name := range names {
			service := order.DeclaredService(name)
			if err := order.Check(service); err != nil {
				failures = append(failures, err)
				continue
			}
			if err := engine.StopService(ctx, ids[name]); err != nil {
				order.KeepPrerequisites(service)
				failures = append(failures, err)
			}
		}
		if err := errors.Join(failures...); err != nil {
			return err
		}
	}
	if capture != nil {
		return g.RunCaptured(ctx, engine, stack, opts.Timeout, actions, opts.progress(), mkSink, capture.serviceIDs)
	}
	return g.Run(ctx, engine, stack, opts.Timeout, actions, opts.progress(), mkSink)
}
