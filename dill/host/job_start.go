package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/log"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// jobRunID is the ID of the run that the request makes of a job: its own for the
// job it names, and one made of it for a job that runs before that.
func jobRunID(request Request, requestID, job string) string {
	if job == request.JobName {
		return requestID
	}
	sum := sha256.Sum256([]byte(requestID + "\x00" + job))
	return hex.EncodeToString(sum[:])[:32]
}

// jobBusy refuses to start a job while one that would be started has a run that
// has not ended, or runs.
func (h *Host) jobBusy(ctx context.Context, engine orchestrator.Engine, engineID string, ev *evaluated) error {
	file, err := h.readJobs(engineID, ev.stack)
	if err != nil {
		return err
	}
	name := ev.request.JobName
	for _, job := range append(jobChain(ev.cfg, ev.cfg.Jobs[name].AfterJobs), name) {
		if notes := file.Jobs[job]; notes != nil && notes.current() != nil {
			return &Error{Reason: ReasonJobRunning, Detail: detail(fmt.Sprintf("job %q has a run that has not ended", job), ev.values)}
		}
		state, err := engine.InspectJob(ctx, core.JobContainerName(ev.stack, job))
		switch {
		case errors.Is(err, orchestrator.ErrNotFound):
		case err != nil:
			return err
		case state.Running:
			return &Error{Reason: ReasonJobRunning, Detail: detail(fmt.Sprintf("job %q is still running", job), ev.values)}
		}
	}
	return nil
}

// unstartedRuns tells core which containers made for a run were never started
// and never will be: those of a run that no records name, or that ended. Records
// that cannot be read say nothing, and the container then stays in the way.
func (h *Host) unstartedRuns(ctx context.Context, engineID func() string, stack string) context.Context {
	return core.WithUnstartedRuns(ctx, func(job, run string) bool {
		id := engineID()
		if id == "" {
			return false
		}
		file, err := h.readJobs(id, stack)
		if err != nil {
			return false
		}
		found := file.entry(job, run)
		return found == nil || found.State.Ended()
	})
}

// startJobs is what Apply of job_start does once the request runs: it makes the
// containers of the jobs, records their runs and starts the first. It fails only
// while nothing is recorded, and then removes the containers it made.
func (a *applyRun) startJobs(ctx context.Context) error {
	r := a.req.Request
	runID := func(job string) string { return jobRunID(r, a.req.RequestID, job) }
	// The clock stands still while an image is pulled.
	clock, done := dag.NewClock(ctx, a.timeout)
	defer done()
	prepared, err := core.PrepareJobs(clock, a.wrap(a.engine), a.stack, a.ev.cfg, r.JobName, r.RetryJob, runID)
	if applyHook != nil {
		applyHook("prepared")
	}
	switch {
	case ctx.Err() != nil:
		err = ctx.Err()
	case err != nil && clock.Err() != nil:
		a.with(func() { a.reason = ReasonEngineUnavailable })
	case err == nil:
		err = a.recordRuns(ctx, prepared)
		if failure, ok := errors.AsType[*Error](err); ok {
			a.with(func() { a.reason = failure.Reason })
		}
	}
	if err != nil {
		for _, change := range a.jobbing.plan.Changes {
			if job := change.Resource.Name; change.Verb == VerbRun {
				removeUnstarted(ctx, a.engine, a.stack, job, runID(job))
			}
		}
		return err
	}
	if applyHook != nil {
		applyHook("recorded")
	}
	// The runs are accepted: a cancel no longer holds the first one back, and
	// what became of it is in its record.
	if err := a.h.startJobRun(context.WithoutCancel(ctx), a.engine, a.engineID, a.stack, prepared[0].Run); err != nil {
		logger.Warn("a run of a job stays waiting", "id", prepared[0].Run, "stack", a.stack, "err", err)
	}
	return nil
}

// recordRuns records, in one change, that every run waits: each for the one
// before it.
func (a *applyRun) recordRuns(ctx context.Context, prepared []core.PreparedJob) error {
	asked := time.Now().UTC()
	return a.h.changeJobs(ctx, a.engineID, a.stack, func(f *jobFile) error {
		for i, p := range prepared {
			run := JobRunRecord{ID: p.Run, Job: p.Name, Cause: JobRunByPerson, State: JobRunWaiting,
				Deploy: a.req.RequestID, Attempts: p.Attempts, Asked: asked, Container: p.Container}
			if p.Name != a.req.Request.JobName {
				run.Cause = JobRunAfterJob
			}
			if i > 0 {
				run.WaitsFor = &Resource{Kind: JobRun, Name: prepared[i-1].Name}
			}
			if err := f.put(run); err != nil {
				return err
			}
			kept := f.entry(p.Name, p.Run)
			kept.Timeout, kept.SuccessExitCodes = p.Timeout, slices.Clone(p.SuccessExitCodes)
			for _, need := range p.Needs {
				kept.Needs = append(kept.Needs, jobNeed(need))
			}
			if i+1 < len(prepared) {
				kept.Next = prepared[i+1].Run
			}
		}
		return nil
	})
}

// jobReadTimeout bounds each look at the engine as a run is started.
const jobReadTimeout = 30 * time.Second

func readWithin[T any](ctx context.Context, read func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, jobReadTimeout)
	defer cancel()
	return read(ctx)
}

// startJobRun starts the run, if it still waits, for no other job, and every
// service it needs is ready at one look. A service that is starting leaves it
// waiting for that one; one that is stopped or unhealthy fails it, and the runs
// that wait for it. What the engine does not say leaves it waiting. The caller
// holds the stack's lock.
func (h *Host) startJobRun(ctx context.Context, engine orchestrator.Engine, engineID, stack, id string) error {
	file, err := h.readJobs(engineID, stack)
	if err != nil {
		return err
	}
	run := file.run(id)
	if run == nil || run.State != JobRunWaiting || run.WaitsFor != nil && run.WaitsFor.Kind == JobRun {
		return nil
	}
	fail := func(reason Reason, about *Resource, why string) error {
		return h.failJobRun(ctx, engine, engineID, stack, run.Job, id, reason, about, why)
	}
	var starting *Resource
	var unsaid error
	for _, need := range run.Needs {
		ready, err := serviceReady(ctx, engine, stack, need)
		service := &Resource{Kind: Container, Name: need.Container, Service: need.Service}
		switch {
		case errors.Is(err, orchestrator.ErrConditionFailed):
			return fail(ReasonUnhealthy, service, detail(err.Error(), nil))
		case err != nil:
			unsaid = err
		case !ready && starting == nil:
			starting = service
		}
	}
	switch {
	case unsaid != nil:
		return unsaid
	case starting != nil:
		return h.changeRun(ctx, engineID, stack, run.Job, id, func(r *JobRunRecord) { r.WaitsFor = starting })
	}

	inspect := func(ctx context.Context) (orchestrator.JobState, error) { return engine.InspectJob(ctx, run.Container) }
	gone := func() error { return fail(ReasonEngineError, nil, "the run's container is gone") }
	state, err := readWithin(ctx, inspect)
	if errors.Is(err, orchestrator.ErrNotFound) {
		return gone()
	}
	if err != nil {
		return err
	}
	// One that is no longer created was started, and that was not recorded.
	if state.Created {
		start, cancel := context.WithTimeout(ctx, changeDeadline)
		startErr := engine.StartJob(start, run.Container)
		cancel()
		state, err = readWithin(ctx, inspect)
		switch {
		case errors.Is(err, orchestrator.ErrNotFound):
			return gone()
		case err != nil && startErr != nil:
			return err
		case err != nil:
			// It started, and only its time is not known.
			state = orchestrator.JobState{}
		case state.Created && answered(startErr):
			return fail(ReasonEngineError, nil, "the engine did not start its container")
		case state.Created:
			return startErr
		}
	}
	return h.changeRun(ctx, engineID, stack, run.Job, id, func(r *JobRunRecord) {
		r.State, r.WaitsFor, r.Attempt, r.Started = JobRunRunning, nil, 1, state.StartedAt
	})
}

// serviceReady looks once at a service that a job needs. One that is stopped,
// unhealthy or without a container is [orchestrator.ErrConditionFailed]: nothing
// starts it.
func serviceReady(ctx context.Context, engine orchestrator.Engine, stack string, need jobNeed) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, jobReadTimeout)
	defer cancel()
	failed := func(why string) error {
		return fmt.Errorf("%w: service %q %s", orchestrator.ErrConditionFailed, need.Service, why)
	}
	live, err := engine.InspectConfig(ctx, need.Container)
	if errors.Is(err, orchestrator.ErrNotFound) {
		return false, failed("has no container")
	}
	if err != nil {
		return false, err
	}
	if orchestrator.CheckOwnership(need.Container, stack, need.Service, live) != nil {
		return false, failed("has no container of this stack")
	}
	ready, err := engine.IsReady(ctx, live.ID, need.HealthCheck)
	if err != nil || ready {
		return ready, err
	}
	state, err := engine.InspectJob(ctx, live.ID)
	switch {
	case errors.Is(err, orchestrator.ErrNotFound):
		return false, failed("has no container any more")
	case err != nil:
		return false, err
	case state.Exited || state.Created:
		return false, failed("is stopped")
	}
	return false, nil
}

// changeRun changes the record of a run that still waits.
func (h *Host) changeRun(ctx context.Context, engineID, stack, job, id string, change func(*JobRunRecord)) error {
	return h.changeJobs(ctx, engineID, stack, func(f *jobFile) error {
		found := f.entry(job, id)
		if found == nil || found.State != JobRunWaiting {
			return nil
		}
		run := found.JobRunRecord
		change(&run)
		return f.put(run)
	})
}

// failJobRun records that a waiting run could not start, and that the runs which
// wait for it did not either. Their containers are then removed: left there they
// would look like jobs that may have run.
func (h *Host) failJobRun(ctx context.Context, engine orchestrator.Engine, engineID, stack, job, id string, reason Reason, about *Resource, why string) error {
	var failed []JobRunRecord
	err := h.changeJobs(ctx, engineID, stack, func(f *jobFile) error {
		for next := f.entry(job, id); next != nil && next.State == JobRunWaiting; next = f.run(next.Next) {
			run := next.JobRunRecord
			run.State, run.WaitsFor = JobRunFailed, nil
			run.Reason, run.About, run.Detail = reason, about, why
			if run.ID != id {
				run.Reason, run.About = ReasonJobFailed, &Resource{Kind: JobRun, Name: job}
				run.Detail = fmt.Sprintf("job %s was not started", job)
			}
			if err := f.put(run); err != nil {
				return err
			}
			failed = append(failed, run)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, run := range failed {
		removeUnstarted(ctx, engine, stack, run.Job, run.ID)
	}
	return nil
}

// removeUnstarted removes the job's container if it was made for this run and
// never started. It is best effort: one that stays blocks nothing.
func removeUnstarted(ctx context.Context, engine orchestrator.Engine, stack, job, run string) {
	ctx, cancel := detached(ctx, jobReadTimeout)
	defer cancel()
	state, err := engine.InspectJob(ctx, core.JobContainerName(stack, job))
	if err == nil && state.Created && state.Labels[orchestrator.JobRunLabel] == run {
		// Not forced: the engine refuses one that was started meanwhile.
		_ = engine.RemoveJob(ctx, state.ID)
	}
}
