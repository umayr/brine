package host

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/dag"
	logger "github.com/umayr/brine/dill/internal/log"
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

// jobBusy refuses a job while one that would be run has a run that has not
// ended. job_start refuses one whose container runs as well; job leaves that to
// its own plan.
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
		if ev.request.Action != JobStart {
			continue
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

func (h *Host) recordedJobs(ctx context.Context, engineID func() string, stack string) context.Context {
	return RecordedJobs(ctx, stack, engineID, h.state.ReadJobs)
}

// RecordedJobs tells core what the records say of the stack's jobs: which
// containers made for a run were never started and never will be, those of a run
// that no records name or that ended, and which jobs have a run that has not
// ended. Records that cannot be read say nothing of the first, so that the
// container stays in the way, and refuse the second. read gives the records as
// the state folder holds them. While engineID is empty nothing is read.
func RecordedJobs(ctx context.Context, stack string, engineID func() string, read func(engineID, stack string) ([]byte, error)) context.Context {
	ctx = core.WithUnstartedRuns(ctx, func(job, run string) bool {
		id := engineID()
		if id == "" {
			return false
		}
		file, err := readJobFile(read, id, stack)
		if err != nil {
			return false
		}
		found := file.entry(job, run)
		return found == nil || found.State.Ended()
	})
	return core.WithPendingRuns(ctx, func(job string) (bool, error) {
		id := engineID()
		if id == "" {
			return false, nil
		}
		file, err := readJobFile(read, id, stack)
		if err != nil {
			return false, fmt.Errorf("the records of the stack's jobs cannot be read: %w", err)
		}
		notes := file.Jobs[job]
		return notes != nil && notes.current() != nil, nil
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
	// Told once the first is started, so that a watcher does not try to.
	defer a.h.runs.send()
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
	hidden := make([]jobHidden, len(prepared))
	for i, p := range prepared {
		hidden[i] = a.hiddenValues(ctx, p)
	}
	asked := time.Now().UTC()
	return a.h.changeJobs(ctx, a.engineID, a.stack, func(f *jobFile) error {
		for i, p := range prepared {
			run := JobRunRecord{ID: p.Run, Job: p.Name, Cause: JobRunAfterJob, State: JobRunWaiting,
				Deploy: a.req.RequestID, Attempts: p.Attempts, Asked: asked, Container: p.Container}
			if p.Name == a.req.Request.JobName {
				run.Cause, run.Actor = cmp.Or(a.req.Cause, JobRunByPerson), a.req.Actor
			}
			if i > 0 {
				run.WaitsFor = &Resource{Kind: JobRun, Name: prepared[i-1].Name}
			}
			f.replaced(p.Name, p.Run)
			if err := f.put(run); err != nil {
				return err
			}
			kept := f.entry(p.Name, p.Run)
			kept.Timeout, kept.SuccessExitCodes = p.Timeout, slices.Clone(p.SuccessExitCodes)
			kept.OnDeploy = cmp.Or(JobOnDeploy(p.OnDeploy), JobAsk)
			kept.Since, kept.jobHidden = asked, hidden[i]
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

// jobReadTimeout bounds each look at the engine for a run.
const jobReadTimeout = 30 * time.Second

func readWithin[T any](ctx context.Context, read func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, jobReadTimeout)
	defer cancel()
	return read(ctx)
}

// startJobRun starts the run, if it still waits, for no other job, nobody has
// stopped it, and every service it needs is ready at one look. A service that is
// starting leaves it waiting for that one, for as long as the need allows; one
// that is stopped or unhealthy fails it, and the runs that wait for it. What the
// engine does not say leaves it waiting. A run that had an attempt has its
// container started again, and one that was started already, which only was not
// recorded, is recorded. The caller holds the stack's lock.
func (h *Host) startJobRun(ctx context.Context, engine orchestrator.Engine, engineID, stack, id string) error {
	file, err := h.readJobs(engineID, stack)
	if err != nil {
		return err
	}
	found := file.run(id)
	if found == nil {
		return nil
	}
	run := *found
	if run.State != JobRunWaiting || run.stopped() || run.waitsForJob() {
		return nil
	}
	fail := func(reason Reason, about *Resource, why string) error {
		return h.failJobRun(ctx, engine, engineID, stack, run, reason, about, why)
	}
	inspect := func(ctx context.Context) (orchestrator.JobState, error) { return engine.InspectJob(ctx, run.Container) }
	// Gone after a start was asked for, it may have run.
	lost := func() error { return h.loseJobRun(ctx, engine, engineID, stack, run) }
	running := func(at time.Time) error {
		err := h.recordRunning(ctx, engineID, stack, run, at)
		atJobPoint("running")
		return err
	}
	// The container comes first: one that was started counts, whatever the
	// services do since.
	state, err := readWithin(ctx, inspect)
	if errors.Is(err, orchestrator.ErrNotFound) {
		if run.Starting {
			return lost()
		}
		return fail(ReasonEngineError, nil, "the run's container is gone")
	}
	if err != nil {
		return err
	}
	if !run.unstarted(state) {
		return running(state.StartedAt)
	}
	needs, err := lookAtNeeds(ctx, engine, stack, run)
	switch {
	case needs.failed != nil:
		return fail(ReasonUnhealthy, needs.failed, needs.why)
	case err != nil:
		return err
	case needs.starting != nil:
		return h.waitsFor(ctx, engineID, stack, run, needs.starting)
	}
	asked, err := h.markStarting(ctx, engineID, stack, run)
	if err != nil || !asked {
		return err
	}
	atJobPoint("starting")
	start, cancel := context.WithTimeout(ctx, changeDeadline)
	startErr := engine.StartJob(start, run.Container)
	cancel()
	atJobPoint("started")
	state, err = readWithin(ctx, inspect)
	switch {
	case errors.Is(err, orchestrator.ErrNotFound):
		return lost()
	case err != nil && startErr != nil:
		return err
	case err != nil:
		// It started, and only its time is not known.
		state = orchestrator.JobState{}
	case run.unstarted(state) && answered(startErr):
		return fail(ReasonEngineError, nil, "the engine did not start its container")
	case run.unstarted(state):
		return startErr
	}
	return running(state.StartedAt)
}

// recordRunning records that the run's next attempt was started.
func (h *Host) recordRunning(ctx context.Context, engineID, stack string, run jobRunEntry, at time.Time) error {
	return h.changeRun(ctx, engineID, stack, run, func(kept *jobRunEntry, r *JobRunRecord) {
		kept.Starting = false
		r.State, r.WaitsFor, r.Attempt, r.Started = JobRunRunning, nil, run.Attempt+1, at
		r.Ended, r.ExitCode = time.Time{}, nil
	})
}

func (e jobRunEntry) waitsForJob() bool { return e.WaitsFor != nil && e.WaitsFor.Kind == JobRun }

// unstarted is whether the container has yet to be started for the run's next
// attempt.
func (e jobRunEntry) unstarted(state orchestrator.JobState) bool {
	return state.Created || e.Attempt > 0 && !state.Running && state.StartedAt.Equal(e.Retried)
}

// markStarting notes, before the engine is asked, that the run's start is under
// way. It reports false when the run is not to be started any more.
func (h *Host) markStarting(ctx context.Context, engineID, stack string, run jobRunEntry) (bool, error) {
	asked := false
	err := h.changeRun(ctx, engineID, stack, run, func(kept *jobRunEntry, r *JobRunRecord) {
		if asked = !r.stopped(); asked {
			kept.Starting = true
		}
	})
	return asked && err == nil, err
}

// waitsFor notes the service that holds the run back, or with nil that none
// does.
func (h *Host) waitsFor(ctx context.Context, engineID, stack string, run jobRunEntry, service *Resource) error {
	if run.WaitsFor == service || run.WaitsFor != nil && service != nil && *run.WaitsFor == *service {
		return nil
	}
	return h.changeRun(ctx, engineID, stack, run, func(_ *jobRunEntry, r *JobRunRecord) { r.WaitsFor = service })
}

// jobNeeds is one look at the services a run needs.
type jobNeeds struct {
	starting *Resource // the first that is not ready yet
	failed   *Resource // one that the run fails for, and why
	why      string
}

// lookAtNeeds looks once at each service the run needs. An error is what the
// engine did not say.
func lookAtNeeds(ctx context.Context, engine orchestrator.Engine, stack string, run jobRunEntry) (jobNeeds, error) {
	var out jobNeeds
	var unsaid error
	for _, need := range run.Needs {
		ready, err := serviceReady(ctx, engine, stack, need)
		service := &Resource{Kind: Container, Name: need.Container, Service: need.Service}
		switch {
		case errors.Is(err, orchestrator.ErrConditionFailed):
			return jobNeeds{failed: service, why: detail(err.Error(), nil)}, nil
		case err != nil:
			unsaid = err
		case !ready && time.Since(run.Since) > need.Limit:
			return jobNeeds{failed: service, why: fmt.Sprintf("service %q was not ready after %s", need.Service, need.Limit)}, nil
		case !ready && out.starting == nil:
			out.starting = service
		}
	}
	return out, unsaid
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

// changeRun changes the record of a run that still waits, for the attempt it was
// read for.
func (h *Host) changeRun(ctx context.Context, engineID, stack string, was jobRunEntry, change func(*jobRunEntry, *JobRunRecord)) error {
	return h.changeJobs(ctx, engineID, stack, func(f *jobFile) error {
		found := f.entry(was.Job, was.ID)
		if found == nil || found.State != JobRunWaiting || found.Attempt != was.Attempt {
			return errUnchanged
		}
		run := found.JobRunRecord
		change(found, &run)
		return f.put(run)
	})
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
