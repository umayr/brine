package core

import (
	"context"
	"errors"
	"fmt"
	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// ErrDownHooksUnavailable is matched by the error of a removal that cannot run
// its down hooks: the service changed since it was read, or the definition of
// its hooks is not the one that was applied.
var ErrDownHooksUnavailable = errors.New("down hooks unavailable")

// PrepareDownHooks verifies the reviewed definitions against the immutable
// service identities captured for removal before executing any beforeDown job.
// The continuation must only be invoked after successful container removal.
func PrepareDownHooks(ctx context.Context, e DownEngine, intent *orchestrator.RemovalIntent, cfg *Config) (func() error, error) {
	before, after, err := PlanDownHooks(ctx, e, intent, cfg)
	if err != nil || len(before)+len(after) == 0 {
		return nil, err
	}
	eng := e.(orchestrator.Engine)
	// The afterDown jobs too: they run when nothing is left to fall back on.
	if err := (&jobRun{cfg: cfg, engine: eng, stack: intent.Stack}).probe(ctx, append(append([]string(nil), before...), after...)); err != nil {
		return nil, err
	}
	if err := RunHookJobs(ctx, eng, intent.Stack, cfg, before); err != nil {
		return nil, err
	}
	return func() error {
		if err := RunHookJobs(ctx, eng, intent.Stack, cfg, after); err != nil {
			return fmt.Errorf("removed; afterDown failed: %w", err)
		}
		return nil
	}, nil
}

// PlanDownHooks verifies the definitions as PrepareDownHooks does and returns
// the beforeDown and afterDown jobs that removal runs, after checking that each
// can run. It changes nothing.
func PlanDownHooks(ctx context.Context, e DownEngine, intent *orchestrator.RemovalIntent, cfg *Config) (before, after []string, err error) {
	for _, r := range intent.Resources {
		if intent.DownHookDigests[r.ID] == "" && (cfg == nil || cfg.Services[r.Service] == nil || cfg.Services[r.Service].Hooks == nil) {
			continue
		}
		live, err := e.InspectConfig(ctx, r.Name)
		if err != nil {
			return nil, nil, err
		}
		if err = orchestrator.CheckOwnership(r.Name, intent.Stack, r.Service, live); err != nil {
			return nil, nil, err
		}
		if live.ID != r.ID {
			return nil, nil, fmt.Errorf("%w: down target %q changed", ErrDownHooksUnavailable, r.Name)
		}
		want := ""
		if cfg != nil && cfg.Services[r.Service] != nil {
			want, err = config.DownHookDigest(cfg, r.Service)
			if err != nil {
				return nil, nil, err
			}
		}
		if want != live.SystemLabels[config.DownHookLabel] {
			return nil, nil, fmt.Errorf("%w: down hook definition unavailable or changed for %q; supply applied project", ErrDownHooksUnavailable, r.Service)
		}
		if want != "" {
			h := cfg.Services[r.Service].Hooks
			before = append(before, config.MatchedJobs(h, "beforeDown", "")...)
			after = append(after, config.MatchedJobs(h, "afterDown", "")...)
		}
	}
	if len(before)+len(after) == 0 {
		return nil, nil, nil
	}
	eng, ok := e.(orchestrator.Engine)
	if !ok {
		return nil, nil, fmt.Errorf("down job engine unavailable")
	}
	if err := (&jobRun{cfg: cfg, engine: eng, stack: intent.Stack}).preflight(ctx, append(append([]string(nil), before...), after...)); err != nil {
		return nil, nil, err
	}
	return before, after, nil
}
