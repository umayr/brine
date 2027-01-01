package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
)

// The jobs of a service's beforeStop hook run before its running container is
// stopped, for the same requests and services as canStop is asked for, and
// those of afterStart after every start of it. Both may change things.

// Around runs the beforeStop and afterStart jobs of a request. The caller holds
// the stack's lock.
type Around struct {
	// Engine is what a job with an image acts through.
	Engine orchestrator.Engine
	Stack  string
	// Config is the recipe of the request. Nil runs nothing.
	Config *Config
	// Anyway names services whose failed beforeStop job stops nothing.
	Anyway []string
	// Hidden is what is left out of what a job says.
	Hidden Hiding
	// Limit bounds each job, without the pulls, where its own limit is longer.
	// Zero is no limit but the job's own.
	Limit time.Duration
	// Begin is told before a job runs, and returns what is told how it ended.
	// An error keeps the job from running. Nil tells nothing.
	Begin func(HookRun) (func(HookEnd), error)
}

// HookRun is one job of a beforeStop or afterStart hook as it is run.
type HookRun struct {
	Phase, Job string
	Service    string // the first whose hook names it
	Anyway     bool   // its failure stops nothing
}

// HookEnd is how a [HookRun] ended.
type HookEnd struct {
	Err error // nil if it succeeded
	// Output is the end of what a job with runIn printed, and Cut says that
	// there was more before it.
	Output []byte
	Cut    bool
}

// HookError is a beforeStop or afterStart job that did not succeed.
type HookError struct {
	Phase, Job, Service string
	Err                 error // names the job
}

func (e *HookError) Error() string {
	return fmt.Sprintf("service %q: %s %v", e.Service, e.Phase, e.Err)
}
func (e *HookError) Unwrap() error { return e.Err }

// AddStarts adds to a plan's afterStart hooks the services that it leaves as
// they are and that do not run: a deployment starts them.
func AddStarts(ctx context.Context, engine orchestrator.Engine, stack string, cfg *Config, p *plan.Plan) error {
	for _, ch := range p.Changes {
		jobs := cfg.HookJobs(ch.Service, "afterStart")
		if ch.Kind != plan.KindNoop || len(jobs) == 0 {
			continue
		}
		status, err := engine.ServiceStatus(ctx, cfg.Services[ch.Service].EffectiveContainerName(stack, ch.Service))
		if errors.Is(err, orchestrator.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if status != nil && slices.Contains([]string{"created", "exited", "stopped"}, status.State) {
			p.AddHook(cfg, "afterStart", ch.Service, jobs...)
		}
	}
	return nil
}

// withAfterStart are the services with something to do after a start.
func withAfterStart(cfg *Config) map[string]*config.Service {
	out := map[string]*config.Service{}
	for name, s := range cfg.Services {
		if len(cfg.HookJobs(name, "afterStart")) > 0 {
			out[name] = s
		}
	}
	return out
}

// Stopping are those services of these containers, which a request is about to
// take down, whose beforeStop jobs it runs. It runs nothing.
func (a *Around) Stopping(ctx context.Context, containers []string) ([]string, error) {
	up, err := running(ctx, a.Engine, a.Config, containers, "beforeStop")
	var out []string
	for _, r := range up {
		out = append(out, r.service)
	}
	return out, err
}

// BeforeStop runs the beforeStop jobs of the services of these containers that
// run. After an error nothing is to be stopped.
func (a *Around) BeforeStop(ctx context.Context, containers []string) error {
	services, err := a.Stopping(ctx, containers)
	if err != nil {
		return err
	}
	return a.run(ctx, "beforeStop", services)
}

// AfterStart runs the afterStart jobs of services that were just started and are
// ready. A start that is seen through after a cancel has them run too.
func (a *Around) AfterStart(ctx context.Context, services []string) error {
	if ctx.Err() != nil {
		// Nothing can cancel these any more, so their limit is a fixed one.
		ctx = context.WithoutCancel(ctx)
		after := *a
		after.Limit = time.Duration(config.ExecTimeout) * time.Second
		a = &after
	}
	services = slices.Clone(services)
	slices.Sort(services)
	return a.run(ctx, "afterStart", slices.Compact(services))
}

// run runs each job of the services' hooks once, in the order of the services
// and then of each list, up to the first failure that is not to be passed over.
func (a *Around) run(ctx context.Context, phase string, services []string) error {
	if a.Config == nil {
		return nil
	}
	var runs []HookRun
	var images []string
	for _, service := range services {
		anyway := phase == "beforeStop" && slices.Contains(a.Anyway, service)
		for _, job := range a.Config.HookJobs(service, phase) {
			switch i := slices.IndexFunc(runs, func(h HookRun) bool { return h.Job == job }); {
			case i < 0:
				runs = append(runs, HookRun{phase, job, service, anyway})
				if a.Config.Jobs[job].RunIn == "" {
					images = append(images, job)
				}
			case runs[i].Anyway && !anyway:
				runs[i].Service, runs[i].Anyway = service, false
			}
		}
	}
	if len(runs) == 0 {
		return nil
	}
	// Each job has its own limit, and one that takes all of it leaves the
	// deployment and the other jobs theirs.
	defer dag.Hold(ctx)()
	var jobs *jobRun // of those with an image, ready before the first of them
	for _, h := range runs {
		if err := ctx.Err(); err != nil {
			return err
		}
		ended := func(HookEnd) {}
		if a.Begin != nil {
			var err error
			if ended, err = a.Begin(h); err != nil {
				return err
			}
		}
		var end HookEnd
		if j := a.Config.Jobs[h.Job]; j.RunIn != "" {
			end = a.exec(ctx, h.Job, j)
		} else {
			bounded, stop := ctx, func() {}
			if a.Limit > 0 {
				bounded, stop = dag.NewClock(ctx, a.Limit)
			}
			if jobs == nil {
				jobs, end.Err = readyJobs(bounded, a.Engine, a.Stack, a.filesNamed(), images, "", false)
			}
			if end.Err == nil {
				end.Err = jobs.run(bounded, []string{h.Job})
			}
			stop()
		}
		if end.Err != nil {
			end.Err = &HookError{h.Phase, h.Job, h.Service, end.Err}
		}
		ended(end)
		// Going ahead passes a failure, not an unknown end or a cancel.
		if end.Err != nil && (!h.Anyway || errors.Is(end.Err, ErrUnknownEnd) || ctx.Err() != nil) {
			return end.Err
		}
	}
	return nil
}

// filesNamed is the recipe as a job runs where no secret file was read.
func (a *Around) filesNamed() *Config {
	if a.Config.Files != nil {
		return a.Config
	}
	cfg := *a.Config
	cfg.Files = &config.SecretFiles{Unread: true}
	return &cfg
}

// exec runs a job in its service. Of what it printed, only the last line is in
// the error. One past its time limit has failed, though it may still run; only
// an end that the engine does not tell is unknown.
func (a *Around) exec(ctx context.Context, name string, j *config.Job) HookEnd {
	limit := jobLimit(j, config.ExecTimeout)
	if a.Limit > 0 {
		limit = min(limit, a.Limit)
	}
	result, err := execJob(ctx, a.Engine, a.Stack, a.Config, j, limit)
	if err == nil && result.ExitCode == 0 {
		return HookEnd{}
	}
	end := HookEnd{Output: result.Output, Cut: result.Cut}
	var said string
	switch {
	case err == nil && result.ExitCode < 0:
		end.Err = fmt.Errorf("job %q %w: the engine lost how it ended", name, ErrUnknownEnd)
		return end
	case ctx.Err() != nil:
		end.Err = fmt.Errorf("job %q did not end: %w", name, ctx.Err())
		return end
	case errors.As(err, new(*orchestrator.UnendedError)):
		end.Err = fmt.Errorf("job %q %w: %s", name, ErrUnknownEnd, a.Hidden.reason(a.Stack, a.Config, err.Error()))
		return end
	case err != nil:
		said = a.Hidden.reason(a.Stack, a.Config, err.Error())
	default:
		said = a.Hidden.said(a.Stack, a.Config, result.Output, result.Cut)
	}
	end.Err = fmt.Errorf("job %q failed: %s", name, cmp.Or(said, fmt.Sprintf("exit %d with no output", result.ExitCode)))
	return end
}
