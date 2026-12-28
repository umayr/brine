package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"sync"

	"golang.org/x/term"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/log"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
)

func runUp(ctx context.Context, opts commandOptions, args []string) (retErr error) {
	defer func() {
		if opts.secretMode() {
			retErr = fixedSecretError(retErr)
		}
	}()

	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	addActionFlags(fs, &opts)
	addTimeoutFlag(fs, &opts)
	addSecretsDirFlag(fs, &opts)
	fs.BoolVar(&opts.ForceRecreate, "force-recreate", opts.ForceRecreate, "force recreate containers even if nothing changed")
	fs.BoolVar(&opts.allowPrivileged, "allow-privileged", false, "authorize privileged services on an explicitly selected local rootful engine")
	prune := fs.Bool("prune", false, "remove owned containers for omitted services during full-stack up")
	retain := fs.Bool("no-prune", false, "retain omitted services (the default)")
	noDeps := fs.Bool("no-deps", false, "do not include service dependencies when selecting services")
	fs.BoolVar(&opts.rollback, "rollback", false, "keep replaced containers until everything is ready, and put them back if it is not; does not undo data changes")
	skipSnapshots := fs.String("skip-snapshots", "", "comma-separated services with a snapshot block to replace without saving their data")
	pullPolicy := fs.String("pull", "", "temporarily override pull policy: always, missing, or never")
	addHostDefaultFlags(fs, &opts)
	addMinFreeDiskFlag(fs, &opts)
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if *prune && (*retain || opts.NoPrune) {
		return usageError{"--prune conflicts with a retain-only invocation"}
	}
	if *prune && opts.rollback {
		return usageError{"--rollback cannot bring back what --prune removes; run them separately"}
	}
	opts.NoPrune = !*prune
	if *pullPolicy != "" && *pullPolicy != "always" && *pullPolicy != "missing" && *pullPolicy != "never" {
		return usageError{fmt.Sprintf("unknown pull policy %q (supported: always, missing, never)", *pullPolicy)}
	}

	cfg, err := loadConfig(ctx, opts)
	if err != nil {
		return err
	}

	for name := range strings.SplitSeq(*skipSnapshots, ",") {
		if name == "" {
			continue
		}
		if svc := cfg.Services[name]; svc == nil || svc.Snapshot == nil {
			return usageError{fmt.Sprintf("--skip-snapshots: %q is not a service with a snapshot block", name)}
		}
		opts.skipSnapshots = append(opts.skipSnapshots, name)
	}

	return runUpConfig(ctx, opts, cfg, fs.Args(), *noDeps, *pullPolicy, func(ctx context.Context, cfg *config.DillConfig) (orchestrator.Engine, error) {
		return openEngine(ctx, cfg, opts)
	})
}

func runUpConfig(ctx context.Context, opts commandOptions, cfg *config.DillConfig, names []string, noDeps bool, pullPolicy string, open func(context.Context, *config.DillConfig) (orchestrator.Engine, error)) (retErr error) {
	if opts.secretMode() || (hasSecretGrants(cfg) && !opts.acceptsSecretFiles()) {
		return config.ErrSecretUnavailable
	}
	if err := validateTrustedStack(opts, cfg); err != nil {
		return err
	}
	if err := config.ValidateRuntime(cfg); err != nil {
		return err
	}
	if err := resolveSecretFiles(opts, cfg); err != nil {
		return err
	}
	for name, svc := range cfg.Services {
		if svc.RequiresPrivilege() && (!opts.allowPrivileged || !opts.EngineSocketSet) {
			return fmt.Errorf("service %s: %s requires --allow-privileged: %w", name, svc.PrivilegeReason(), orchestrator.ErrPrivilegeDenied)
		}
	}

	logger.Debug("loaded config", "engine", cfg.Engine, "services", len(cfg.Services))

	if _, err := selectServices(cfg.Services, names, !noDeps); err != nil {
		return err
	}
	isTTY := !opts.Quiet && term.IsTerminal(int(os.Stdout.Fd()))
	var pullMu sync.Mutex
	logger.Debug("using stack name", "stack", resolveStackNameWithOptions(cfg, opts))
	held := hostStack{release: func() {}}
	defer func() { held.release() }()
	ordinaryOpen := open
	open = func(ctx context.Context, cfg *config.DillConfig) (orchestrator.Engine, error) {
		engine, err := ordinaryOpen(ctx, cfg)
		if err != nil {
			return nil, err
		}
		stack := resolveStackNameWithOptions(cfg, opts)
		locked, err := lockHostState(ctx, opts, engine, cfg.Engine, stack)
		if err == nil {
			held = locked
			err = held.noteImages(ctx, stack, cfg, false)
		}
		if err == nil {
			err = checkDisk(ctx, opts, engine)
		}
		if err != nil {
			engine.Close()
			return nil, err
		}
		return engine, nil
	}
	taken, err := takeEngine(ctx, cfg, opts)
	if err != nil {
		return err
	}
	if taken != "" && !opts.DryRun && !opts.Quiet {
		fmt.Printf("Engine: %s (the recipe names none)\n", taken)
	}
	// The defaults go in before core.Deploy, which copies the services: what it
	// plans and what it creates both have to carry them.
	given, err := defaultsOfHost(ctx, opts, cfg, ordinaryOpen)
	if err != nil {
		return err
	}
	err = core.Deploy(ctx, cfg, core.DeployOptions{
		Stack: resolveStackNameWithOptions(cfg, opts), Timeout: opts.Timeout, Open: open,
		AllowPrivileged: opts.allowPrivileged, DryRun: opts.DryRun,
		Selection:   core.Selection{Services: names, NoDeps: noDeps, NoPrune: opts.NoPrune},
		Replacement: core.Replacement{PullPolicy: pullPolicy, ForceRecreate: opts.ForceRecreate, Rollback: opts.rollback},
		SavedData:   core.SavedData{SkipSnapshots: opts.skipSnapshots},
		Observer: core.Observer{Progress: opts.progress(), PullSink: newMakePullSink(isTTY, &pullMu), Planned: func(p *core.Plan) {
			if opts.DryRun {
				p.Engine = taken
				plan.Render(p, opts.output())
				printGiven(opts.output(), given)
			}
		}},
	})
	if errors.Is(err, core.ErrSnapshotRequired) {
		return fmt.Errorf("%w; dill up cannot save it: deploy through a host agent, or pass --skip-snapshots with the service names", err)
	}
	if err == nil && len(names) == 0 {
		// The whole stack is up: earlier recipes' images are let go. Failing to
		// keeps more.
		_ = held.noteImages(ctx, resolveStackNameWithOptions(cfg, opts), cfg, true)
	}
	return err
}

// withoutDependencies returns copies of services with dependsOn cleared, so
// `restart --no-deps <service>` can build a graph without the dependencies.
func withoutDependencies(services map[string]*config.Service) map[string]*config.Service {
	out := make(map[string]*config.Service, len(services))
	for name, svc := range services {
		cp := *svc
		cp.DependsOn = nil
		out[name] = &cp
	}
	return out
}

// filterServices returns a copy of services containing only the named services
// and their transitive dependencies (BFS over DependsOn).
func filterServices(all map[string]*config.Service, names []string) map[string]*config.Service {
	included := make(map[string]bool)
	queue := append([]string{}, names...)
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if included[name] {
			continue
		}
		included[name] = true
		if svc, ok := all[name]; ok {
			queue = append(queue, svc.DependsOn...)
		}
	}
	out := make(map[string]*config.Service, len(included))
	for name := range included {
		if svc, ok := all[name]; ok {
			out[name] = svc
		}
	}
	return out
}
