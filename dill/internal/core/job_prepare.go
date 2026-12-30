package core

import (
	"context"
	"fmt"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// PreparedJob is a job's container, made and not started, with what starting
// and watching it takes without the recipe.
type PreparedJob struct {
	Name, Run, Container string
	Needs                []JobNeed
	Timeout              time.Duration // 0 for none
	SuccessExitCodes     []int         // nil for 0 alone
	Attempts             int
	OnDeploy             string // "" is "ask"
}

// JobNeed is a service that a job needs ready before it starts.
type JobNeed struct {
	Container, Service string
	HealthCheck        bool
	Limit              time.Duration // how long it may take to be ready
}

// PrepareJobs makes, in order, the containers of the jobs that [RunJob] would
// run, each marked with the ID that run gives its job, and starts none. On an
// error it returns those it made.
func PrepareJobs(ctx context.Context, engine orchestrator.Engine, stack string, cfg *config.DillConfig, name string, retry bool, run func(job string) string) ([]PreparedJob, error) {
	r, err := readyJobs(ctx, engine, stack, cfg, []string{name}, name, retry)
	if err != nil {
		return nil, err
	}
	var out []PreparedJob
	r.instead = func(ctx context.Context, n string, j *config.Job) error {
		prepared, err := r.prepare(ctx, n, j, run(n))
		if err == nil {
			out = append(out, prepared)
		}
		return err
	}
	err = r.run(ctx, []string{name})
	return out, err
}

func (r *jobRun) prepare(ctx context.Context, n string, j *config.Job, run string) (PreparedJob, error) {
	out := PreparedJob{Name: n, Run: run, SuccessExitCodes: j.SuccessExitCodes, Attempts: max(1, j.Attempts), OnDeploy: j.OnDeploy}
	if j.Timeout != nil {
		out.Timeout = time.Duration(*j.Timeout) * time.Second
	}
	last, err := r.read(ctx, n, j, "")
	if err != nil {
		return out, err
	}
	if err := r.blocked(ctx, n, last, r.retry && n == r.named); err != nil {
		return out, err
	}
	for _, d := range j.DependsOn {
		s, _, err := r.need(ctx, d)
		if err != nil {
			return out, fmt.Errorf("job %q: %w", n, err)
		}
		out.Needs = append(out.Needs, JobNeed{Container: s.EffectiveContainerName(r.stack, d), Service: d,
			HealthCheck: s.HasHealthCheck(), Limit: dag.HealthWait(s) + needSpare})
	}
	spec, err := r.spec(ctx, n, j)
	if err != nil {
		return out, err
	}
	spec.Labels[orchestrator.JobRunLabel] = run
	out.Container, err = r.create(ctx, n, last.id, spec)
	return out, err
}

type unstartedKey struct{}

// WithUnstartedRuns has a job's container that was made for a recorded run and
// never started count for nothing where f says that nothing is to start it: it
// is removed as the job's next run is made, and blocks nothing.
func WithUnstartedRuns(ctx context.Context, f func(job, run string) bool) context.Context {
	return context.WithValue(ctx, unstartedKey{}, f)
}

func unstarted(ctx context.Context, job, run string) bool {
	f, ok := ctx.Value(unstartedKey{}).(func(string, string) bool)
	return ok && run != "" && f(job, run)
}

type pendingKey struct{}

// WithPendingRuns has a job of which f says that a recorded run has not ended
// refused as one that runs: its container may be waiting to be started, or to
// be started again.
func WithPendingRuns(ctx context.Context, f func(job string) (bool, error)) context.Context {
	return context.WithValue(ctx, pendingKey{}, f)
}

func pending(ctx context.Context, job string) (bool, error) {
	f, ok := ctx.Value(pendingKey{}).(func(string) (bool, error))
	if !ok {
		return false, nil
	}
	return f(job)
}

type stoppingKey struct{}

// WithStoppingRuns says that the caller, before the first change, stops the runs
// that are in its way or refuses over them. f names the recorded run of a job
// that has not ended, or "". The hooks' preflight, which comes before that, does
// not refuse the job for it.
func WithStoppingRuns(ctx context.Context, f func(job string) (run string, err error)) context.Context {
	return context.WithValue(ctx, stoppingKey{}, f)
}

func stopping(ctx context.Context, job string) (string, error) {
	f, ok := ctx.Value(stoppingKey{}).(func(string) (string, error))
	if !ok {
		return "", nil
	}
	return f(job)
}
