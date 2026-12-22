package host

import (
	"context"
	"errors"
	"fmt"
	"maps"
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

// leftovers looks, for services this request starts or replaces, at what an
// earlier save left: a running container, the marker of a host command, or a
// record of a host command that was never seen to stop, for a marker someone
// removed. A service is looked at whether or not it still has a snapshot block.
// It changes nothing.
func (h *Host) leftovers(ctx context.Context, engine orchestrator.Engine, engineID, stack string, services []string) (map[string]*leftover, error) {
	file, err := h.readSnapshots(engineID, stack)
	if err != nil {
		return nil, err
	}
	found, err := orchestrator.SnapshotLeftovers(ctx, engine, stack, services)
	if err != nil {
		return nil, err
	}
	out := map[string]*leftover{}
	for _, service := range services {
		l := &leftover{service: service}
		switch left := found[service]; {
		case left.Container != nil:
			l.container = left.Container.ID
			l.runID, l.requestID = left.Container.Labels[orchestrator.SnapshotRunLabel], left.Container.Labels[orchestrator.SnapshotRequestLabel]
		case left.Marker != nil:
			l.marker = true
			l.runID, l.requestID = left.Marker[orchestrator.SnapshotRunLabel], left.Marker[orchestrator.SnapshotRequestLabel]
			l.command = left.Marker[orchestrator.SnapshotHostLabel]
		default:
			// Only the latest save of the service can still be running: each
			// one settles those before it.
			i := len(file.Records) - 1
			for i >= 0 && file.Records[i].Service != service {
				i--
			}
			if i < 0 || file.Records[i].Host == "" || file.Records[i].State != SnapshotSaving {
				continue
			}
			record := file.Records[i]
			l.runID, l.requestID, l.command = record.ID, record.RequestID, record.Host
		}
		if l.requestID != "" {
			// A request this host has no record of was acknowledged by nobody.
			if record, err := h.state.Lookup(ctx, l.requestID); err == nil {
				l.acknowledged = record.Acknowledged
			}
		}
		if l.container == "" && h.snapshots != nil {
			if state, err := h.snapshots.Lookup(ctx, l.runID); err == nil {
				l.state = state
				l.stopped = state.Stopped()
			}
		}
		out[service] = l
	}
	return out, nil
}

// blocking refuses the first of the services, by name, that is not to be
// started.
func blocking(left map[string]*leftover, stack string) error {
	for _, service := range slices.Sorted(maps.Keys(left)) {
		if l := left[service]; l.blocks() {
			return l.refusal(stack)
		}
	}
	return nil
}

// clearLeftovers settles what earlier saves of these services left, before any
// of them is started, stopped or replaced. It refuses a service whose command
// may still be writing. saving names those this request saves: the save stops a
// container or a marked command that was left, before it runs. a holds the
// stack's lock.
func (a *applyRun) clearLeftovers(ctx context.Context, engine orchestrator.Engine, services []string, saving map[string]bool) error {
	left, err := a.h.leftovers(ctx, engine, a.engineID, a.stack, services)
	if err != nil {
		return planError(ctx, err, a.valuesOrNil())
	}
	for _, service := range slices.Sorted(maps.Keys(left)) {
		l := left[service]
		switch {
		case saving[service] && l.blocks() && (l.marker || l.container != ""):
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
