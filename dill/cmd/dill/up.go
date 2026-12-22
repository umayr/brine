package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sync/errgroup"
	"golang.org/x/term"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/dag"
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
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if *prune && (*retain || opts.NoPrune) {
		return usageError{"--prune conflicts with a retain-only invocation"}
	}
	if *prune && opts.rollback {
		return usageError{"--rollback cannot bring back what --prune removes; run them separately"}
	}
	if opts.rollback && opts.operation != nil {
		return usageError{"--rollback requires ordinary deployment"}
	}
	opts.NoPrune = !*prune
	if *pullPolicy != "" && *pullPolicy != "always" && *pullPolicy != "missing" && *pullPolicy != "never" {
		return usageError{fmt.Sprintf("unknown pull policy %q (supported: always, missing, never)", *pullPolicy)}
	}

	// Cancel on SIGINT/SIGTERM so dag.Run performs bounded failure cleanup.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := loadConfig(ctx, opts)
	if err != nil {
		return err
	}

	for _, name := range strings.Split(*skipSnapshots, ",") {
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
	// Broker evidence is supplied only by the new private qualified dispatcher;
	// ordinary and retired invocations never obtain this in-process capability.
	var brokerAllowed bool
	if opts.operation != nil && opts.operation.coordination != nil && opts.operation.coordination.broker != nil {
		c := opts.operation.coordination
		if c.session == nil || opts.operation.named == nil || !opts.operation.named.compared {
			return errNamedCaptureUnavailable
		}
		if _, _, err := c.broker.References(cfg, true); err != nil {
			return err
		}
		brokerAllowed = true
	}
	if opts.secretMode() || (hasSecretGrants(cfg) && !brokerAllowed && !opts.acceptsSecretFiles()) {
		return config.ErrSecretUnavailable
	}
	if err := validateTrustedStack(opts, cfg); err != nil {
		return err
	}
	if err := config.ValidateRuntime(cfg); err != nil {
		return err
	}
	if !brokerAllowed {
		var err error
		if ctx, err = resolveSecretFiles(ctx, opts, cfg); err != nil {
			return err
		}
	}
	capture, captureErr := opts.checkedCapture("up", resolveStackNameWithOptions(cfg, opts))
	if captureErr != nil {
		return captureErr
	}
	if capture != nil || opts.operation != nil {
		for _, s := range cfg.Services {
			if len(s.Policies) > 0 {
				return errors.New("dependency policies require ordinary deployment")
			}
		}
	}
	if (capture != nil || opts.operation != nil) && config.HasCustomVolumes(cfg.Volumes) {
		return errors.New("declared volumes require ordinary deployment")
	}
	for name, svc := range cfg.Services {
		if svc.RequiresPrivilege() && (!opts.allowPrivileged || !opts.EngineSocketSet || capture != nil || opts.operation != nil) {
			return fmt.Errorf("service %s: %s requires --allow-privileged: %w", name, svc.PrivilegeReason(), orchestrator.ErrPrivilegeDenied)
		}
	}
	if (capture != nil || opts.operation != nil) && len(cfg.Jobs) != 0 {
		return errors.New("jobs require ordinary deploy; checked job execution is unavailable")
	}
	if (capture != nil || opts.operation != nil) && len(cfg.SnapshotServices()) != 0 {
		return errors.New("services with a snapshot block require ordinary deployment")
	}
	if capture != nil {
		if len(names) != 0 || noDeps || opts.DryRun || capture.upPlan == nil || capture.serviceIDs == nil {
			return errNamedCaptureUnavailable
		}
		for _, change := range capture.upPlan.Changes {
			if change.Kind == plan.KindRemove {
				return errNamedCaptureUnavailable
			}
		}
	}

	logger.Debug("loaded config", "engine", cfg.Engine, "services", len(cfg.Services))

	// Checked and operation-controlled paths retain their distinct
	// policy and evidence handling below.
	if capture == nil && opts.operation == nil {
		if _, err := selectServices(cfg.Services, names, !noDeps); err != nil {
			return err
		}
		isTTY := !opts.Quiet && term.IsTerminal(int(os.Stdout.Fd()))
		var pullMu sync.Mutex
		logger.Debug("using stack name", "stack", resolveStackNameWithOptions(cfg, opts))
		release := func() {}
		defer func() { release() }()
		ordinaryOpen := open
		open = func(ctx context.Context, cfg *config.DillConfig) (orchestrator.Engine, error) {
			engine, err := ordinaryOpen(ctx, cfg)
			if err != nil {
				return nil, err
			}
			if release, err = lockHostStack(ctx, opts, engine, cfg.Engine, resolveStackNameWithOptions(cfg, opts)); err != nil {
				release = func() {}
				engine.Close()
				return nil, err
			}
			return engine, nil
		}
		err := core.Deploy(ctx, cfg, core.DeployOptions{
			Stack: resolveStackNameWithOptions(cfg, opts), Services: names,
			AllowPrivileged: opts.allowPrivileged, NoDeps: noDeps, NoPrune: opts.NoPrune, ForceRecreate: opts.ForceRecreate,
			Rollback: opts.rollback, SkipSnapshots: opts.skipSnapshots,
			DryRun: opts.DryRun, PullPolicy: pullPolicy, Timeout: opts.Timeout,
			Open: open, Progress: opts.progress(), PullSink: newMakePullSink(isTTY, &pullMu),
			Planned: func(p *core.Plan) {
				if opts.DryRun {
					plan.Render(p, opts.output())
				}
			},
		})
		if errors.Is(err, core.ErrSnapshotRequired) {
			return fmt.Errorf("%w; dill up cannot save it: deploy through a host agent, or pass --skip-snapshots with the service names", err)
		}
		return err
	}

	// The plan is always computed against the full config so a partial `up`
	// cannot mistake unselected services for orphans. Only the selected subset
	// is planned, pulled, and run.
	var err error
	fullServices := cfg.Services
	selected := fullServices
	subset := len(names) > 0
	if subset {
		selected, err = selectServices(cfg.Services, names, !noDeps)
		if err != nil {
			return err
		}
		if noDeps {
			selected = withoutDependencies(selected)
		}
	}
	if pullPolicy != "" {
		for _, svc := range selected {
			svc.PullPolicy = pullPolicy
		}
	}
	if capture != nil {
		for _, svc := range selected {
			if svc.PullPolicy != "never" {
				return errNamedCaptureUnavailable
			}
		}
	}

	if err := orchestrator.ValidateCapabilities(cfg.Engine, selected); err != nil {
		return fmt.Errorf("capability preflight: %w", err)
	}

	g, err := dag.Build(selected)
	if err != nil {
		return fmt.Errorf("building dependency graph: %w", err)
	}

	engine, err := open(ctx, cfg)
	if err != nil {
		return fmt.Errorf("initialising engine: %w", err)
	}
	defer engine.Close()

	sn := resolveStackNameWithOptions(cfg, opts)
	logger.Debug("using stack name", "stack", sn)

	isTTY := term.IsTerminal(int(os.Stdout.Fd()))
	if opts.Quiet {
		isTTY = false
	}
	var pullMu sync.Mutex
	mkSink := newMakePullSink(isTTY, &pullMu)
	if opts.operation != nil {
		mkSink = secretPullSink
	}

	// Check ownership before pulling images or applying any planned mutations.
	compute := func() (*plan.Plan, error) {
		return plan.Compute(ctx, cfg, engine, sn)
	}
	var p *plan.Plan
	if capture != nil {
		p = cloneNamedPlan(capture.upPlan)
	} else {
		p, err = compute()
		if err != nil {
			return fmt.Errorf("computing plan: %w", err)
		}
	}
	orphanIntent := &orchestrator.RemovalIntent{Stack: sn}
	// Checked Up consumes even an EMPTY compared orphan set. Never relist or
	// add newly discovered targets after the resource comparison.
	if capture == nil && !subset && !opts.NoPrune {
		orphanIntent, err = preflightOrphans(ctx, engine, p, sn)
		if err != nil {
			return err
		}
	}
	if !opts.DryRun {
		for _, svc := range selected {
			if svc.PullPolicy == "always" {
				if err := pullAlwaysImages(ctx, engine, selected, mkSink); err != nil {
					return err
				}
				// Recompute after pulling so moved tags still trigger recreation.
				p, err = compute()
				if err != nil {
					return fmt.Errorf("computing plan after pull: %w", err)
				}
				break
			}
		}
	}
	// A partial up only applies changes for the selected services. Orphan
	// removal remains a full-stack operation.
	p = filterPlan(p, selected, !subset && !opts.NoPrune)

	// Checked capture already includes the force-recreate decision. Do not
	// alter reviewed actions independently after the digest comparison.
	if opts.ForceRecreate && capture == nil {
		for i := range p.Changes {
			if p.Changes[i].Kind == plan.KindNoop {
				p.Changes[i].Kind = plan.KindRecreate
			}
		}
	}

	if opts.operation != nil {
		opts.operation.planned(p, sn)
	}
	if opts.DryRun {
		plan.Render(p, opts.output())
		return nil
	}

	actions := make(map[string]dag.Action, len(selected))
	for _, ch := range p.Changes {
		switch ch.Kind {
		case plan.KindCreate:
			actions[ch.Service] = dag.ActionCreate
		case plan.KindRecreate:
			actions[ch.Service] = dag.ActionRecreate
		case plan.KindNoop:
			actions[ch.Service] = dag.ActionNoop
		}
	}

	if capture == nil {
		if err := plan.CheckPreparedImages(ctx, p, selected, engine); err != nil {
			return err
		}
		if err := g.Preflight(ctx, engine, sn, opts.Timeout, actions, mkSink); err != nil {
			return err
		}
	}

	// Remove orphaned containers first. Do not proceed with deployment if any
	// orphan operation fails, but attempt other independent orphans.
	var orphanErrors []error
	for _, resource := range orphanIntent.Resources {
		display := strings.TrimPrefix(resource.Name, sn+"_")
		if !opts.Quiet {
			printProgress(display, "removing orphan")
		}
		if err := orphanIntent.Remove(ctx, engine, resource); err != nil {
			orphanErrors = append(orphanErrors, err)
		}
	}
	if err := errors.Join(orphanErrors...); err != nil {
		return err
	}

	if capture != nil {
		return g.RunCaptured(ctx, engine, sn, opts.Timeout, actions, opts.progress(), mkSink, capture.serviceIDs)
	}
	return g.Run(ctx, engine, sn, opts.Timeout, actions, opts.progress(), mkSink)
}

// filterPlan keeps changes for the selected services. When keepOrphans is
// false (a partial up), orphan removals are dropped so unselected services are
// never touched.
func filterPlan(p *plan.Plan, selected map[string]*config.Service, keepOrphans bool) *plan.Plan {
	out := &plan.Plan{Changes: make([]plan.Change, 0, len(p.Changes))}
	for _, ch := range p.Changes {
		if ch.Kind == plan.KindRemove {
			if keepOrphans {
				out.Changes = append(out.Changes, ch)
			}
			continue
		}
		if _, ok := selected[ch.Service]; ok {
			out.Changes = append(out.Changes, ch)
		}
	}
	return out
}

// withoutDependencies returns copies of services with dependsOn cleared, so
// `up --no-deps <service>` can build a graph without the dependencies.
func withoutDependencies(services map[string]*config.Service) map[string]*config.Service {
	out := make(map[string]*config.Service, len(services))
	for name, svc := range services {
		cp := *svc
		cp.DependsOn = nil
		out[name] = &cp
	}
	return out
}

// pullAlwaysImages pulls every service with pullPolicy "always" before the
// plan is computed. Once the images are local, the policy is downgraded to
// "missing" so the DAG's create/recreate path does not pull them a second time.
func pullAlwaysImages(ctx context.Context, engine orchestrator.Engine, services map[string]*config.Service, mkSink dag.MakePullSink) error {
	g, gctx := errgroup.WithContext(ctx)
	for name, svc := range services {
		if svc.PullPolicy != "always" {
			continue
		}
		name, svc := name, svc
		g.Go(func() error {
			sink := mkSink(name)
			sink.Begin()
			defer sink.Done()
			if err := engine.PullImage(orchestrator.WithPlatform(gctx, svc.Platform), svc.Image, sink); err != nil {
				return fmt.Errorf("service %q: pulling %s: %w", name, svc.Image, err)
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	for _, svc := range services {
		if svc.PullPolicy == "always" {
			svc.PullPolicy = "missing"
		}
	}
	return nil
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

func preflightOrphans(ctx context.Context, e orchestrator.Engine, p *plan.Plan, stack string) (*orchestrator.RemovalIntent, error) {
	targets := []orchestrator.RemovalTarget{}
	for _, ch := range p.Changes {
		if ch.Kind == plan.KindRemove {
			targets = append(targets, orchestrator.RemovalTarget{Name: ch.Service})
		}
	}
	return orchestrator.CaptureRemovalIntent(ctx, e, stack, targets)
}
