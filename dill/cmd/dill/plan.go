package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
)

func runPlan(ctx context.Context, opts commandOptions, args []string) error {
	return runPlanNamed(ctx, opts, args, "plan")
}

func runDiff(ctx context.Context, opts commandOptions, args []string) error {
	err := runPlanNamed(ctx, opts, args, "diff")
	// diff is for humans and exits successfully when it renders drift.
	// plan keeps the CI-oriented non-zero exit for changes.
	if errors.Is(err, errPlanHasChanges) {
		return nil
	}
	return err
}

func runPlanNamed(ctx context.Context, opts commandOptions, args []string, name string) (retErr error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	addSecretsDirFlag(fs, &opts)
	prune := fs.Bool("prune", false, "include owned containers for omitted services in the removal plan")
	format := fs.String("format", "text", "output format: text or json")
	addHostDefaultFlags(fs, &opts)
	// Once JSON mode is selected, failures before rendering still produce one
	// JSON document. Successful plan output and drift exits remain unchanged.
	defer func() {
		if opts.secretMode() {
			retErr = fixedSecretError(retErr)
		}
		if *format == "json" && retErr != nil && !errors.Is(retErr, errPlanHasChanges) {
			if err := json.NewEncoder(os.Stdout).Encode(failureObject(retErr, nil)); err != nil {
				retErr = fmt.Errorf("rendering failure: %w", err)
			}
		}
	}()
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if err := validateFormat(*format, "text", "json"); err != nil {
		return err
	}

	if err := ensureNoArgs(fs.Args(), name); err != nil {
		return err
	}

	if opts.secretMode() {
		return config.ErrSecretUnavailable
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
	noteSchedules(cfg)
	taken, err := takeEngine(ctx, cfg, opts)
	if err != nil {
		return err
	}
	engine, err := openEngine(ctx, cfg, opts)
	if err != nil {
		return fmt.Errorf("initialising engine: %w", err)
	}
	defer engine.Close()

	given, err := giveHostDefaults(ctx, opts, engine, cfg)
	if err != nil {
		return err
	}
	sn := resolveStackNameWithOptions(cfg, opts)
	result, err := core.ComputePlan(ctx, cfg, engine, sn)
	if err != nil {
		return fmt.Errorf("computing plan: %w", err)
	}
	result.Engine = taken
	if err := planAsks(ctx, engine, sn, cfg, result, *prune || name != "plan"); err != nil {
		return fmt.Errorf("computing plan: %w", err)
	}

	// Without --prune, up keeps the containers of omitted services: name them,
	// without counting them as changes.
	var orphans []string
	if !*prune && name == "plan" {
		changes := result.Changes[:0]
		for _, change := range result.Changes {
			if change.Kind != plan.KindRemove {
				changes = append(changes, change)
			} else {
				orphans = append(orphans, change.Service)
			}
		}
		result.Changes = changes
	}
	switch *format {
	case "json":
		if err := plan.RenderJSON(result, os.Stdout, orphans...); err != nil {
			return fmt.Errorf("rendering plan: %w", err)
		}
	default:
		printGiven(os.Stdout, given)
		if err := plan.Render(result, os.Stdout, orphans...); err != nil {
			return fmt.Errorf("rendering plan: %w", err)
		}
		if err := plan.RenderCommands(plan.Commands(cfg), os.Stdout); err != nil {
			return fmt.Errorf("rendering plan: %w", err)
		}
	}

	for _, ch := range result.Changes {
		if ch.Kind != plan.KindNoop {
			return errPlanHasChanges
		}
	}
	return nil
}

// planAsks lists in a plan the services that an up of it would ask, and has its
// beforeStop and afterStart hooks list what an up would run them for.
func planAsks(ctx context.Context, engine orchestrator.Engine, stack string, cfg *config.DillConfig, result *plan.Plan, removes bool) error {
	var containers []string
	for _, ch := range result.Changes {
		switch {
		case ch.Kind == plan.KindRecreate || ch.Kind == plan.KindRestart:
			containers = append(containers, cfg.Services[ch.Service].EffectiveContainerName(stack, ch.Service))
		case ch.Kind == plan.KindRemove && removes:
			containers = append(containers, ch.Service) // the container's name
		}
	}
	stopping, err := (&core.Around{Engine: engine, Stack: stack, Config: cfg}).Stopping(ctx, containers)
	if err != nil {
		return err
	}
	result.OnlyStopping(stopping)
	// A removed container of a service of the recipe has its jobs too.
	for _, service := range stopping {
		result.AddHook(cfg, "beforeStop", service, cfg.HookJobs(service, "beforeStop")...)
	}
	if err := core.AddStarts(ctx, engine, stack, cfg, result); err != nil {
		return err
	}
	asked, err := (&core.Asker{Engine: engine, Stack: stack, Config: cfg}).Asked(ctx, containers)
	for _, a := range asked {
		result.Asks = append(result.Asks, plan.Ask(a))
	}
	return err
}

// failureObject is the JSON failure document: error and kind always, valid when
// given, and diagnostics only for evaluator failures that yielded locations.
func failureObject(err error, valid *bool) map[string]any {
	out := map[string]any{"error": err.Error(), "kind": failureKind(err)}
	if valid != nil {
		out["valid"] = *valid
	}
	var evaluator *config.EvaluatorError
	if errors.As(err, &evaluator) && len(evaluator.Diagnostics) > 0 {
		out["diagnostics"] = evaluator.Diagnostics
	}
	return out
}

func failureKind(err error) string {
	if _, ok := errors.AsType[usageError](err); ok {
		return "invalid_input"
	}
	if _, ok := errors.AsType[*config.EvaluatorError](err); ok {
		return "evaluator_failure"
	}
	if _, ok := errors.AsType[*config.InvalidError](err); ok {
		return "invalid_input"
	}
	return "operational_failure"
}

// errPlanHasChanges is returned by runPlan when drift is detected.
// The caller exits with code 1 without printing an error message —
// the rendered plan output already communicates the situation.
var errPlanHasChanges = errors.New("plan has changes")
