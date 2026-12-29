package host

import (
	"context"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// maxStoppedByBytes bounds who a run is said to be stopped by.
const maxStoppedByBytes = 200

// StopJobRun stops a run of a job that waits or runs, and records by, at most
// 200 bytes, as its [JobRunRecord.StoppedBy]. The runs that wait for it are
// stopped with it. A waiting run is stopped when the call returns, unless it is
// just being started. For one that runs, the container is stopped, and
// [Host.WatchJobs] records the end. A run that has ended is
// [ReasonInvalidRequest], and an unknown one [ReasonNotFound]. It takes no lock
// of the stack. An error of the engine leaves the wish recorded, and the watcher
// tries again.
func (h *Host) StopJobRun(ctx context.Context, stack, run, by string) error {
	if stack == "" || by == "" || len(by) > maxStoppedByBytes {
		return &Error{Reason: ReasonInvalidRequest, Detail: "StopJobRun needs a stack, and who stops it in at most 200 bytes"}
	}
	engine, engineErr := readWithin(ctx, h.connect)
	engineID := ""
	if engineErr == nil {
		defer engine.Close()
		engineID, engineErr = readWithin(ctx, func(ctx context.Context) (string, error) { return h.identify(ctx, engine) })
	}
	// An engine that does not answer now was known when this Host was opened.
	if seen := h.engineSeen.Load(); engineID == "" && seen != nil {
		engineID = *seen
	}
	if engineID == "" {
		return planError(ctx, engineErr, nil)
	}
	var found jobRunEntry
	err := h.changeJobs(ctx, engineID, stack, func(f *jobFile) error {
		kept := f.run(run)
		switch {
		case kept == nil:
			return &Error{Reason: ReasonNotFound}
		case kept.State.Ended():
			return &Error{Reason: ReasonInvalidRequest, Detail: "the run has ended"}
		}
		// The first to ask is the one who stopped it.
		if kept.StoppedBy == "" {
			kept.StoppedBy = by
		}
		found = *kept
		return nil
	})
	if err != nil {
		return err
	}
	defer h.runs.send()
	// One that is being started is left to whoever starts it, and the watcher.
	if found.State == JobRunWaiting && found.Starting {
		return nil
	}
	if found.State == JobRunWaiting && found.Attempt == 0 {
		var reached orchestrator.Engine
		if engineErr == nil {
			reached = engine
		}
		return h.endStopped(ctx, reached, engineID, stack, found)
	}
	if engineErr != nil {
		return planError(ctx, engineErr, nil)
	}
	if found.State == JobRunWaiting {
		err = h.endStopped(ctx, engine, engineID, stack, found)
	} else {
		stop, cancel := context.WithTimeout(ctx, jobStopWait)
		defer cancel()
		err = engine.StopService(stop, found.Container)
	}
	if err != nil {
		return planError(ctx, err, nil)
	}
	return nil
}
