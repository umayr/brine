package host

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/umayr/dill/core"
	"github.com/umayr/dill/internal/orchestrator"
)

// leftover is a save of an earlier request whose command may still be writing.
type leftover struct {
	service   string
	container string // the ID of a running snapshot container
	runID     string
	requestID string
	command   string // the host command's name
	marker    bool

	stopped      bool // the command is proven to have stopped
	state        HostRunState
	acknowledged bool // the operator accepted the request's unknown outcome
}

// blocks reports that the service is not to be started.
func (l *leftover) blocks() bool { return l != nil && !l.stopped && !l.acknowledged }

func (l *leftover) refusal(stack string) error {
	if l.container != "" {
		return orchestrator.SnapshotContainerRefusal(stack, l.service)
	}
	return orchestrator.SnapshotMarkerRefusal(stack, l.service, l.command, l.runID)
}

// leftover looks for what an earlier save of a service left: its running
// container, the marker of its host command, or a record of a host command
// that was never seen to stop, for a marker someone removed. It changes
// nothing.
func (h *Host) leftover(ctx context.Context, engine orchestrator.Engine, engineID, stack, service string) (*leftover, error) {
	file, err := h.readSnapshots(engineID, stack)
	if err != nil {
		return nil, err
	}
	out := &leftover{service: service}
	running, err := orchestrator.RunningSnapshot(ctx, engine, stack, service)
	if err != nil {
		return nil, err
	}
	var marker map[string]string
	if running == nil {
		if marker, err = orchestrator.SnapshotMarker(ctx, engine, stack, service); err != nil {
			return nil, err
		}
	}
	switch {
	case running != nil:
		out.container = running.ID
		out.runID, out.requestID = running.Labels[orchestrator.SnapshotRunLabel], running.Labels[orchestrator.SnapshotRequestLabel]
	case marker != nil:
		out.marker = true
		out.runID, out.requestID = marker[orchestrator.SnapshotRunLabel], marker[orchestrator.SnapshotRequestLabel]
		out.command = marker[orchestrator.SnapshotHostLabel]
	default:
		// Only the latest save of the service can still be running: each one
		// settles those before it.
		i := len(file.Records) - 1
		for i >= 0 && file.Records[i].Service != service {
			i--
		}
		if i < 0 || file.Records[i].Host == "" || file.Records[i].State != SnapshotSaving {
			return nil, nil
		}
		record := file.Records[i]
		out.runID, out.requestID, out.command = record.ID, record.RequestID, record.Host
	}
	if out.requestID != "" {
		// A request this host has no record of was acknowledged by nobody.
		if record, err := h.state.Lookup(ctx, out.requestID); err == nil {
			out.acknowledged = record.Acknowledged
		}
	}
	if out.container == "" && h.snapshots != nil {
		if state, err := h.snapshots.Lookup(ctx, out.runID); err == nil {
			out.state = state
			out.stopped = state == HostSucceeded || state == HostFailed || state == HostStopped || state == HostNotStarted
		}
	}
	return out, nil
}

// clearLeftovers settles what earlier saves of these services left, before any
// of them is started, stopped or replaced. It refuses a service whose command
// may still be writing. saving names those this request saves: the save stops a
// container or a marked command that was left, before it runs. a holds the
// stack's lock.
func (a *applyRun) clearLeftovers(ctx context.Context, engine orchestrator.Engine, services []string, saving map[string]bool) error {
	for _, service := range slices.Sorted(slices.Values(services)) {
		l, err := a.h.leftover(ctx, engine, a.engineID, a.stack, service)
		if err != nil {
			return planError(ctx, err, a.valuesOrNil())
		}
		switch {
		case l == nil || saving[service] && l.blocks() && (l.marker || l.container != ""):
			continue
		case saving[service] && l.blocks():
			// Only the record names it, which the save does not read.
			err = a.stopRecorded(ctx, l)
		default:
			err = a.clearLeftover(ctx, engine, l)
		}
		if err != nil {
			return &Error{Reason: ReasonSnapshotFailed, Detail: a.text(err)}
		}
	}
	return nil
}

func (a *applyRun) clearLeftover(ctx context.Context, engine orchestrator.Engine, l *leftover) error {
	if l.blocks() {
		return l.refusal(a.stack)
	}
	if l.container != "" {
		return a.stopLeftover(ctx, engine, l)
	}
	state, byWord := l.state, false
	if !l.stopped {
		// Acknowledged, so the run is told to stop.
		runner := a.h.snapshots
		if runner == nil {
			return l.refusal(a.stack)
		}
		last, stopped := core.StopHostRun(ctx, runner, l.runID)
		switch {
		case stopped:
			state = last
		case last == HostRunning:
			return fmt.Errorf("%w: host command %q of service %q is still running after it was told to stop (run %s)",
				orchestrator.ErrSnapshotRunning, l.command, l.service, l.runID)
		default:
			state, byWord = HostUnknown, true
		}
	}
	if err := (&snapshotRecords{a: a}).settleRecord(l.runID, state); err != nil {
		return err
	}
	if l.marker {
		markers, ok := engine.(orchestrator.SnapshotMarkerEngine)
		if !ok {
			return l.refusal(a.stack)
		}
		c, cancel := context.WithTimeout(ctx, a.timeout)
		defer cancel()
		if err := markers.RemoveSnapshotMarker(c, orchestrator.SnapshotContainerName(a.stack, l.service)); err != nil {
			return err
		}
	}
	if byWord {
		a.note(l.service, "started on the operator's word: its host command "+l.command+" (run "+l.runID+") was not seen to stop")
	}
	return nil
}

// stopRecorded stops a host command that only a record names, for a service
// about to be saved again.
func (a *applyRun) stopRecorded(ctx context.Context, l *leftover) error {
	if a.h.snapshots == nil {
		return l.refusal(a.stack)
	}
	state, stopped := core.StopHostRun(ctx, a.h.snapshots, l.runID)
	if !stopped {
		return l.refusal(a.stack)
	}
	return (&snapshotRecords{a: a}).settleRecord(l.runID, state)
}

// stopLeftover stops the snapshot container of an acknowledged request, and
// removes it once the engine confirms that it is not running.
func (a *applyRun) stopLeftover(ctx context.Context, engine orchestrator.Engine, l *leftover) error {
	jobs, ok := engine.(orchestrator.JobEngine)
	if !ok {
		return l.refusal(a.stack)
	}
	c, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	// A stop that reports an error may still have worked, so only what the
	// engine says next decides.
	stopErr := engine.StopService(c, l.container)
	switch state, err := jobs.InspectJob(c, l.container); {
	case errors.Is(err, orchestrator.ErrNotFound):
		return nil
	case err != nil || state.Running || !state.Exited && !state.Created:
		return errors.Join(l.refusal(a.stack), stopErr, err)
	}
	return jobs.RemoveJob(c, l.container)
}

// note is added to what the result says of a service's container.
func (a *applyRun) note(service, text string) {
	a.with(func() {
		if a.notes == nil {
			a.notes = map[string]string{}
		}
		a.notes[service] = text
	})
}
