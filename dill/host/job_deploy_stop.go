package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// What a request that changes a stack does with the runs in its way. All of it
// runs under the stack's lock, so no run is started meanwhile.

// maxStopRuns bounds the runs a request can name.
const maxStopRuns = 100

func checkStopRuns(ids []string) error {
	if len(ids) > maxStopRuns || slices.ContainsFunc(ids, func(id string) bool { return !requestIDPattern.MatchString(id) }) {
		return &Error{Reason: ReasonInvalidRequest, Detail: "StopRuns names at most 100 runs by their IDs"}
	}
	return nil
}

// stoppingRuns tells core that the hooks' preflight need not refuse a job for
// its recorded run: the request stops it or is declined.
func (h *Host) stoppingRuns(ctx context.Context, engineID, stack string) context.Context {
	return core.WithStoppingRuns(ctx, func(job string) (string, error) {
		file, err := h.readJobs(engineID, stack)
		if err != nil || file.Jobs[job] == nil {
			return "", err
		}
		if run := file.Jobs[job].current(); run != nil {
			return run.ID, nil
		}
		return "", nil
	})
}

// holdRuns returns the runs that what is planned is in the way of and may stop,
// and declines the request when one may not be. It changes nothing but the
// records of runs that had ended by themselves.
func (a *applyRun) holdRuns(ctx context.Context, plan Plan, bindRoot string) ([]PlanRun, error) {
	var runs []PlanRun
	err := a.bounded(ctx, func(ctx context.Context) (err error) {
		if err = a.h.settleRuns(ctx, a.engine, a.engineID, a.stack); err != nil {
			return err
		}
		runs, err = a.h.runsInWay(ctx, a.engine, a.engineID, a.stack, plan, a.ev.cfg, bindRoot)
		return err
	})
	if err != nil {
		return nil, err
	}
	return runs, mayStop(runs, a.req.StopRuns, a.ev.values)
}

// mayStop declines a request that is in the way of a run it may not stop, and
// names each such job.
func mayStop(runs []PlanRun, agreed, values []string) error {
	var held []string
	for _, run := range runs {
		switch {
		case run.Unstarted || run.OnDeploy == JobRestart:
		case run.OnDeploy != JobAsk:
			held = append(held, fmt.Sprintf("job %q has a run that is never stopped for this: wait until it has ended", run.Job))
		case !slices.Contains(agreed, run.Run):
			held = append(held, fmt.Sprintf("job %q has a run in the way that was not agreed to be stopped", run.Job))
		}
	}
	if len(held) == 0 {
		return nil
	}
	return &Error{Reason: ReasonJobRunning, Detail: detail(strings.Join(held, "; "), values)}
}

// settleRuns records what the engine says has become of the stack's runs, as
// the watcher does, so that one which ended by itself is not taken for one to
// stop.
func (h *Host) settleRuns(ctx context.Context, engine orchestrator.Engine, engineID, stack string) error {
	file, err := h.readJobs(engineID, stack)
	if err != nil {
		return err
	}
	w := &jobWatcher{h: h, engine: engine, engineID: engineID}
	for _, chain := range file.chains() {
		run := chain[0]
		if run.Starting {
			if _, err := w.settleStart(ctx, stack, &run); err != nil {
				return err
			}
			if file, err = h.readJobs(engineID, stack); err != nil {
				return err
			}
			now := file.entry(run.Job, run.ID)
			if now == nil {
				continue
			}
			run = *now
		}
		if run.State != JobRunRunning {
			continue
		}
		state, err := w.inspect(ctx, run)
		if err != nil {
			return err
		}
		if state != nil && !state.Exited {
			continue
		}
		if err := h.endAttempt(ctx, engine, engineID, stack, run, state); err != nil {
			return err
		}
	}
	return nil
}

// stopRuns stops the runs that may be stopped, before the request's first other
// change. The journal says that it is running.
func (a *applyRun) stopRuns(ctx context.Context, runs []PlanRun) error {
	// What takes the stack away leaves nothing to start again for.
	replace := !removes(a.req.Request.Action)
	for _, run := range runs {
		if err := ctx.Err(); err != nil {
			return err
		}
		// One that was told to stop is seen through.
		if err := a.h.stopChain(context.WithoutCancel(ctx), a.engine, a.engineID, a.stack, run.Run, a.req.RequestID, replace); err != nil {
			reason := ReasonEngineUnavailable
			if failure, ok := errors.AsType[*Error](err); ok {
				reason = failure.Reason
			} else if answered(err) || errors.Is(err, errNoEnd) {
				reason = ReasonEngineError
			}
			a.with(func() { a.reason = reason })
			return fmt.Errorf("job %q: its run could not be stopped: %w", run.Job, err)
		}
	}
	return nil
}

// stopChain ends the chain that begins with the run with this ID: what is
// current of it is stopped, and those that follow end with it.
func (h *Host) stopChain(ctx context.Context, engine orchestrator.Engine, engineID, stack, id, by string, replace bool) error {
	w := &jobWatcher{h: h, engine: engine, engineID: engineID}
	for {
		file, err := h.readJobs(engineID, stack)
		if err != nil {
			return err
		}
		run := file.run(id)
		for run != nil && run.State.Ended() {
			run = file.run(run.Next)
		}
		if run == nil {
			return nil
		}
		if err := w.stopForRequest(ctx, stack, *run, by, replace); err != nil {
			return err
		}
	}
}

// stopForRequest takes a run that has not ended a step further towards it: its
// caller looks again until it has ended. It records the wish, stops the
// container and then records the end with its log, with what the watcher uses,
// so that it works without a watcher and beside one.
func (w *jobWatcher) stopForRequest(ctx context.Context, stack string, run jobRunEntry, by string, replace bool) error {
	if run.Starting {
		_, err := w.settleStart(ctx, stack, &run)
		return err
	}
	if run.State == JobRunWaiting {
		if err := w.h.tellStop(ctx, w.engineID, stack, &run, by, replace); err != nil {
			return err
		}
		return w.h.endStopped(ctx, w.engine, w.engineID, stack, run)
	}
	state, err := w.inspect(ctx, run)
	if err != nil {
		return err
	}
	// One that ended by itself before it was told to stop is not stopped.
	if !run.stopped() && (state == nil || state.Exited) {
		return w.h.endAttempt(ctx, w.engine, w.engineID, stack, run, state)
	}
	if err := w.h.tellStop(ctx, w.engineID, stack, &run, by, replace); err != nil {
		return err
	}
	if state != nil && !state.Exited {
		stop, cancel := context.WithTimeout(ctx, jobStopWait)
		stopErr := w.engine.StopService(stop, run.Container)
		cancel()
		atJobPoint("stopped")
		if state, err = w.inspect(ctx, run); err != nil {
			return cmp.Or(stopErr, err)
		}
		if state != nil && !state.Exited {
			return cmp.Or(stopErr, errNoEnd)
		}
	}
	return w.h.endAttempt(ctx, w.engine, w.engineID, stack, run, state)
}

// tellStop records that the request stops the run, and with replace that the job
// of the chain's last run is to be started again, in one change. The first to
// ask is the one who stopped it. run becomes what is kept of it.
func (h *Host) tellStop(ctx context.Context, engineID, stack string, run *jobRunEntry, by string, replace bool) error {
	err := h.changeJobs(ctx, engineID, stack, func(f *jobFile) error {
		found := f.entry(run.Job, run.ID)
		if found == nil {
			return errUnchanged
		}
		if found.State.Ended() || found.stopped() {
			*run = *found
			return errUnchanged
		}
		found.StoppedByDeploy = by
		if replace {
			last := found
			for next := f.run(last.Next); next != nil && !next.State.Ended(); next = f.run(next.Next) {
				last = next
			}
			last.ReplacementDue = true
		}
		*run = *found
		return nil
	})
	if err != nil {
		return err
	}
	atJobPoint("told")
	h.runs.send()
	return nil
}
