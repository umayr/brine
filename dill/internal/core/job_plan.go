package core

import (
	"context"
	"errors"
	"fmt"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// ErrJobBlocked is matched by the error of a job that must not start: it is
// still running, or its last attempt has no known exit and retry was not asked.
var ErrJobBlocked = errors.New("job cannot start")

type blockedError struct{ error }

func (e blockedError) Is(target error) bool { return target == ErrJobBlocked }
func (e blockedError) Unwrap() error        { return e.error }

// JobStep is one job that running a named job runs, or requires to have
// succeeded, with what the engine shows of its last attempt.
type JobStep struct {
	Name string
	// Manual jobs other than the named one are only required to have succeeded.
	Manual bool
	// ID and Last are the retained container of the last attempt and what it
	// came to; both are empty if the job never ran.
	ID   string
	Last string
}

// PlanJob reads what RunJob would run, in order, and refuses what it would
// refuse before it changes anything. It changes nothing.
func PlanJob(ctx context.Context, engine orchestrator.Engine, stack string, cfg *config.DillConfig, name string, retry bool) ([]JobStep, error) {
	if engine == nil || cfg == nil || stack == "" || cfg.Jobs[name] == nil {
		return nil, errors.New("missing job execution context")
	}
	if err := config.ValidateRuntime(cfg); err != nil {
		return nil, err
	}
	r := jobRun{engine: engine, stack: stack, cfg: cfg, named: name, retry: retry}
	var steps []JobStep
	seen := map[string]bool{}
	var visit func(string) error
	visit = func(n string) error {
		if seen[n] {
			return nil
		}
		seen[n] = true
		j := cfg.Jobs[n]
		if j == nil {
			return fmt.Errorf("unknown job %q", n)
		}
		if j.Manual() && n != name {
			if err := r.requireSuccess(ctx, n, j); err != nil {
				return err
			}
			last, err := r.read(ctx, n, j, "")
			if err != nil {
				return err
			}
			steps = append(steps, JobStep{Name: n, Manual: true, ID: last.id, Last: last.outcome.String()})
			return nil
		}
		for _, d := range j.AfterJobs {
			if err := visit(d); err != nil {
				return err
			}
		}
		if err := r.checkEngine(ctx, n, j); err != nil {
			return err
		}
		last, err := r.read(ctx, n, j, "")
		if err != nil {
			return err
		}
		if err := r.blocked(ctx, n, last, retry && n == name); err != nil {
			return err
		}
		steps = append(steps, JobStep{Name: n, ID: last.id, Last: last.outcome.String()})
		return nil
	}
	if err := visit(name); err != nil {
		return nil, err
	}
	return steps, nil
}
