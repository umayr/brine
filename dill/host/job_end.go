package host

import (
	"context"
	"fmt"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// endRun records, in one change, how a run ended and what becomes of the runs
// that wait for it, and then removes the containers that were never started.
// change makes the new record of the run as it is kept, or leaves it alone. One
// that it keeps waiting, for another attempt, has not ended. engine may be nil.
func (h *Host) endRun(ctx context.Context, engine orchestrator.Engine, engineID, stack string, was jobRunEntry, change func(*jobRunEntry) (JobRunRecord, bool)) error {
	var ended []JobRunRecord
	changed := false
	err := h.changeJobs(ctx, engineID, stack, func(f *jobFile) error {
		found := f.entry(was.Job, was.ID)
		if found == nil || found.State.Ended() {
			return errUnchanged
		}
		run, ok := change(found)
		if !ok {
			return errUnchanged
		}
		next := found.Next
		if err := f.put(run); err != nil {
			return err
		}
		changed = true
		if !run.State.Ended() {
			return nil
		}
		followers, err := f.follow(run, next, noLaterThanNow(run.Ended))
		ended = append(followers, run)
		return err
	})
	if err != nil || !changed {
		return err
	}
	atJobPoint("recorded")
	for _, run := range ended {
		if run.Attempt == 0 && engine != nil {
			removeUnstarted(ctx, engine, stack, run.Job, run.ID)
		}
	}
	h.runs.send()
	return nil
}

// noLaterThanNow is the engine's time of an end, or now where it has none or its
// clock is ahead.
func noLaterThanNow(at time.Time) time.Time {
	if now := time.Now().UTC(); at.IsZero() || at.After(now) {
		return now
	}
	return at
}

// failJobRun records that a waiting run could not start, and that the runs which
// wait for it did not either. Their containers are then removed: left there they
// would look like jobs that may have run. A run that had an attempt keeps its
// log.
func (h *Host) failJobRun(ctx context.Context, engine orchestrator.Engine, engineID, stack string, was jobRunEntry, reason Reason, about *Resource, why string) error {
	log := JobLogNone
	if was.Attempt > 0 {
		var err error
		if log, err = h.keepRunLog(ctx, engine, engineID, stack, was); err != nil {
			return err
		}
	}
	return h.endRun(ctx, engine, engineID, stack, was, func(found *jobRunEntry) (JobRunRecord, bool) {
		run := found.JobRunRecord
		// One that was stopped meanwhile ends as stopped.
		if run.State != JobRunWaiting || run.Attempt != was.Attempt || run.StoppedBy != "" {
			return run, false
		}
		run.State, run.WaitsFor, run.Log = JobRunFailed, nil, log
		run.Reason, run.About, run.Detail = reason, about, why
		return run, true
	})
}

// loseJobRun records that the container of a run that may have run is gone.
func (h *Host) loseJobRun(ctx context.Context, engine orchestrator.Engine, engineID, stack string, was jobRunEntry) error {
	return h.endRun(ctx, engine, engineID, stack, was, func(found *jobRunEntry) (JobRunRecord, bool) {
		run := found.JobRunRecord
		run.State, run.WaitsFor, run.Log = JobRunUnknown, nil, JobLogUnavailable
		run.Detail = "the run's container is gone"
		return run, true
	})
}

// endStopped ends a waiting run that was stopped, with the log of the attempts
// it had. engine may be nil for one that had none.
func (h *Host) endStopped(ctx context.Context, engine orchestrator.Engine, engineID, stack string, was jobRunEntry) error {
	log := JobLogNone
	if was.Attempt > 0 {
		var err error
		if log, err = h.keepRunLog(ctx, engine, engineID, stack, was); err != nil {
			return err
		}
	}
	return h.endRun(ctx, engine, engineID, stack, was, func(found *jobRunEntry) (JobRunRecord, bool) {
		run := found.JobRunRecord
		if run.State != JobRunWaiting || run.Attempt != was.Attempt || run.StoppedBy == "" || found.Starting {
			return run, false
		}
		run.State, run.WaitsFor, run.Log = JobRunStopped, nil, log
		return run, true
	})
}

// endAttempt records what became of a running run's attempt, as its container
// says, which is nil when it is gone. A failed one with attempts left leaves the
// run waiting to be started again.
func (h *Host) endAttempt(ctx context.Context, engine orchestrator.Engine, engineID, stack string, was jobRunEntry, state *orchestrator.JobState) error {
	// The log comes first: ended and then cut off, the run would have none.
	log := JobLogUnavailable
	if state != nil {
		var err error
		if log, err = h.keepRunLog(ctx, engine, engineID, stack, was); err != nil {
			return err
		}
	}
	atJobPoint("logged")
	return h.endRun(ctx, engine, engineID, stack, was, func(found *jobRunEntry) (JobRunRecord, bool) {
		run := found.JobRunRecord
		if run.State != JobRunRunning || run.Attempt != was.Attempt {
			return run, false
		}
		run.State, run.Reason, run.Detail = outcome(found, state)
		if state != nil {
			run.Started, run.Ended = state.StartedAt, state.FinishedAt
			if state.ExitCode >= 0 {
				code := state.ExitCode
				run.ExitCode = &code
			}
		}
		if run.State == JobRunFailed && run.Attempt < run.Attempts {
			run.State, run.Reason, run.Detail = JobRunWaiting, "", ""
			found.Retried, found.Since = state.StartedAt, noLaterThanNow(state.FinishedAt)
			return run, true
		}
		run.Log = log
		return run, true
	})
}

// outcome is how an attempt ended, by the same rules as a job that is waited
// for. One that someone stopped is stopped, whatever its exit code says.
func outcome(run *jobRunEntry, state *orchestrator.JobState) (JobRunState, Reason, string) {
	switch {
	case state == nil:
		return JobRunUnknown, "", "the run's container is gone"
	case run.StoppedBy != "":
		return JobRunStopped, "", ""
	case state.ExitCode < 0:
		return JobRunUnknown, "", "the engine lost how it ended"
	case run.Timeout > 0 && core.Overran(*state, run.Timeout):
		return JobRunFailed, ReasonTimeout, fmt.Sprintf("it ran as long as its timeout of %s", run.Timeout)
	}
	succeeded := (&config.Job{SuccessExitCodes: run.SuccessExitCodes}).Succeeded(state.ExitCode)
	switch {
	case succeeded:
		return JobRunSucceeded, "", ""
	case state.OutOfMemory:
		return JobRunFailed, ReasonOutOfMemory, "the engine says that it ran out of memory"
	}
	return JobRunFailed, ReasonExited, fmt.Sprintf("exit code %d", state.ExitCode)
}
