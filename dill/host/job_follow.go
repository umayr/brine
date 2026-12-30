package host

import (
	"context"
	"errors"
	"time"

	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// jobStopWait bounds a stop, which gets the container's own grace period.
const jobStopWait = time.Minute

// jobWait is what a run is left waiting for, besides being told of a change.
type jobWait struct {
	again     time.Duration // look again after this
	container string        // or as soon as this one ends
}

var errNoEnd = errors.New("the engine does not say that the container ended")

// follow looks at one run until it has ended.
func (w *jobWatcher) follow(ctx context.Context, of watchedRun) {
	waiting, leave := context.WithCancel(ctx)
	var ended chan struct{} // closed when the outstanding WaitJob has returned
	defer func() {
		leave()
		if ended != nil {
			<-ended
		}
	}()
	var silent, waits backoff
	attempt := 0
	for ctx.Err() == nil {
		told := w.h.runs.wait()
		file, err := w.h.readJobs(w.engineID, of.stack)
		if err != nil {
			return
		}
		run := file.entry(of.job, of.id)
		if run == nil || run.State.Ended() {
			return
		}
		if run.Attempt != attempt {
			attempt, waits = run.Attempt, 0
		}
		next, err := w.look(ctx, of.stack, *run)
		if err != nil {
			next = jobWait{again: silent.next()}
		} else {
			silent = 0
		}
		if next.container != "" && ended == nil {
			ended = make(chan struct{})
			// A wait that returned while the container still runs is not asked
			// again at once.
			go w.wait(waiting, next.container, time.Duration(waits), ended)
			waits.next()
		}
		timer := time.NewTimer(next.again)
		select {
		case <-ctx.Done():
		case <-told:
		case <-timer.C:
		case <-ended:
			ended = nil
		}
		timer.Stop()
	}
}

// wait returns when the engine says that the container has ended. What it says
// of how is not used: the container is read for that.
func (w *jobWatcher) wait(ctx context.Context, container string, after time.Duration, ended chan<- struct{}) {
	defer close(ended)
	defer w.recovered()
	if pause(ctx, after) {
		_, _ = w.engine.WaitJob(ctx, container)
	}
}

// look does what there is to do about a run now. An error leaves it as it is,
// to be tried again after a pause.
func (w *jobWatcher) look(ctx context.Context, stack string, run jobRunEntry) (jobWait, error) {
	if run.State == JobRunRunning {
		return w.running(ctx, stack, run)
	}
	// A start that was asked for and not recorded is settled before anything
	// else: the container may be running.
	if run.Starting {
		next, settled, err := w.unrecorded(ctx, stack, &run)
		if settled || err != nil {
			return next, err
		}
	}
	switch {
	case run.stopped():
		return jobWait{}, w.h.endStopped(ctx, w.engine, w.engineID, stack, run)
	case run.waitsForJob():
		return jobWait{again: jobRescan}, nil
	}
	return w.start(ctx, stack, run)
}

// inspect reads the run's container. It is nil when the engine says that there
// is none, or that it is not this run's.
func (w *jobWatcher) inspect(ctx context.Context, run jobRunEntry) (*orchestrator.JobState, error) {
	state, err := readWithin(ctx, func(ctx context.Context) (orchestrator.JobState, error) {
		return w.engine.InspectJob(ctx, run.Container)
	})
	switch {
	case errors.Is(err, orchestrator.ErrNotFound) || err == nil && state.Labels[orchestrator.JobRunLabel] != run.ID:
		// Only the engine of these records says that: another would not know it.
		id, err := readWithin(ctx, func(ctx context.Context) (string, error) { return w.h.identify(ctx, w.engine) })
		if err == nil && id != w.engineID {
			err = errors.New("another engine answers")
		}
		return nil, err
	case err != nil:
		return nil, err
	}
	return &state, nil
}

// running looks at a run that runs, and stops it when it was asked to or its
// time is up.
func (w *jobWatcher) running(ctx context.Context, stack string, run jobRunEntry) (jobWait, error) {
	end := func(state *orchestrator.JobState) (jobWait, error) {
		return jobWait{}, w.h.endAttempt(ctx, w.engine, w.engineID, stack, run, state)
	}
	state, err := w.inspect(ctx, run)
	switch {
	case err != nil:
		return jobWait{}, err
	case state == nil || state.Exited:
		return end(state)
	case !state.Running:
		return jobWait{}, errNoEnd
	}
	next := jobWait{again: jobRescan, container: run.Container}
	overdue := false
	if run.Timeout > 0 && !state.StartedAt.IsZero() {
		left := time.Until(state.StartedAt.Add(run.Timeout))
		if overdue = left <= 0; !overdue {
			next.again = min(next.again, left)
		}
	}
	if !run.stopped() && !overdue {
		return next, nil
	}
	atJobPoint("stopping")
	stop, cancel := context.WithTimeout(ctx, jobStopWait)
	defer cancel()
	if err := w.engine.StopService(stop, run.Container); err != nil {
		return jobWait{}, err
	}
	atJobPoint("stopped")
	// Stopped by the watcher or by someone else, the run is read again: a stop
	// that was asked for meanwhile has to be seen.
	if state, err = w.inspect(ctx, run); err != nil {
		return jobWait{}, err
	}
	if state != nil && !state.Exited {
		return jobWait{}, errNoEnd
	}
	return end(state)
}

// unrecorded reads what became of a start that was not recorded. Whoever starts
// a run holds the stack's lock, so with it here that start is over, and the
// container says what came of it. It reports false when the container was not
// started: run is then as it is kept now, and waits as any other.
func (w *jobWatcher) unrecorded(ctx context.Context, stack string, run *jobRunEntry) (jobWait, bool, error) {
	// Blocked or moving, what has happened is still recorded.
	lock, err := w.h.state.TryHoldStack(w.engineID, stack)
	if errors.Is(err, coordination.ErrStackBusy) {
		return jobWait{again: jobLook}, true, nil
	}
	if err != nil {
		return jobWait{}, true, journalError(err)
	}
	defer lock.Release()
	file, err := w.h.readJobs(w.engineID, stack)
	if err != nil {
		return jobWait{}, true, err
	}
	now := file.entry(run.Job, run.ID)
	if now == nil || now.State != JobRunWaiting || !now.Starting {
		return jobWait{}, true, nil
	}
	*run = *now
	settled, err := w.settleStart(ctx, stack, run)
	return jobWait{}, settled, err
}

// settleStart records what the container says of a start that is over and was
// not recorded. It reports false when the container was not started, and the run
// waits as any other. The caller holds the stack's lock.
func (w *jobWatcher) settleStart(ctx context.Context, stack string, run *jobRunEntry) (bool, error) {
	state, err := w.inspect(ctx, *run)
	switch {
	case err != nil:
		return true, err
	case state == nil:
		return true, w.h.loseJobRun(ctx, w.engine, w.engineID, stack, *run)
	case !run.unstarted(*state):
		return true, w.h.recordRunning(ctx, w.engineID, stack, *run, state.StartedAt)
	}
	run.Starting = false
	err = w.h.changeRun(ctx, w.engineID, stack, *run, func(kept *jobRunEntry, _ *JobRunRecord) { kept.Starting = false })
	return false, err
}

// start starts a waiting run if it can be. The stack's lock is taken only for
// the moment of a change: what is still waited for is looked at without it, so
// as not to be in a deploy's way.
func (w *jobWatcher) start(ctx context.Context, stack string, run jobRunEntry) (jobWait, error) {
	later := jobWait{again: jobLook}
	needs, err := lookAtNeeds(ctx, w.engine, stack, run)
	if needs.failed == nil {
		if err != nil {
			return jobWait{}, err
		}
		// Also that none holds it back any more, should the stack be busy.
		if err := w.h.waitsFor(ctx, w.engineID, stack, run, needs.starting); err != nil || needs.starting != nil {
			return later, err
		}
	}
	lock, err := w.h.state.TryLockStack(ctx, w.engineID, stack)
	if blocked := new(coordination.BlockedError); errors.Is(err, coordination.ErrStackBusy) || errors.As(err, &blocked) {
		return later, nil
	}
	if err != nil {
		return jobWait{}, journalError(err)
	}
	defer lock.Release()
	if w.h.kind == Docker {
		release, err := w.h.state.HoldQualified(ctx, w.daemonID, stack, nil)
		if _, inspect := errors.AsType[*coordination.InspectionRequired](err); inspect || errors.Is(err, coordination.ErrStackBusy) {
			return later, nil
		}
		if err != nil {
			return jobWait{}, journalError(err)
		}
		defer release()
	}
	if _, err := readWithin(ctx, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, w.h.notMoving(ctx, w.engine, w.engineID, stack)
	}); err != nil {
		if failure, ok := errors.AsType[*Error](planError(ctx, err, nil)); ok && failure.Reason == ReasonStackMoving {
			return later, nil
		}
		return jobWait{}, err
	}
	if err := w.h.startJobRun(ctx, w.engine, w.engineID, stack, run.ID); err != nil {
		return jobWait{}, err
	}
	file, err := w.h.readJobs(w.engineID, stack)
	if err != nil {
		return jobWait{}, err
	}
	if now := file.entry(run.Job, run.ID); now != nil && now.State == JobRunWaiting && !now.stopped() {
		return later, nil
	}
	return jobWait{}, nil
}
