package host

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// leftover is what an earlier request left of a service: a snapshot container
// that may still be writing, or a restore that left its data unknown.
type leftover struct {
	service   string
	container string // the ID of a running snapshot container
	runID     string
	requestID string
	marker    bool

	// restore marks a service whose data is unknown, whatever still runs.
	restore    bool
	recorded   bool // this host has a note of the restore, not only the mark
	restored   bool // its command succeeded
	exists     bool // the service has a container
	snapshotID string
	safety     string // the save made before the restore

	acknowledged bool // the operator accepted the request's unknown outcome
}

// blocks reports that the service is not to be started.
func (l *leftover) blocks() bool {
	return l != nil && (l.restore || l.container != "" && !l.acknowledged)
}

func (l *leftover) refusal(stack string) error {
	if l.restore {
		if l.exists {
			_, text, _ := unknownCheck(Request{}, l)
			return fmt.Errorf("%w: %s", orchestrator.ErrDataUnknown, text)
		}
		return orchestrator.DataUnknownRefusal(l.service, l.runID)
	}
	return orchestrator.SnapshotContainerRefusal(stack, l.service)
}

// leftovers looks, for services this request starts or replaces, at what an
// earlier save or restore left: a running container, or the mark or note of a
// restore. A service is looked at whether or not it still has a snapshot block.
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
		left := found[service]
		note, marked := file.Restores[service], left.Marker[orchestrator.SnapshotOperationLabel] == core.SnapshotOperationRestore
		if note != nil && !note.Marked && !marked {
			note = nil
		}
		switch {
		case note != nil || marked:
			if err := h.restoreLeftover(ctx, engine, stack, l, note, left); err != nil {
				return nil, err
			}
		case left.Container != nil:
			l.container = left.Container.ID
			l.runID, l.requestID = left.Container.Labels[orchestrator.SnapshotRunLabel], left.Container.Labels[orchestrator.SnapshotRequestLabel]
			h.acknowledged(ctx, l)
		default:
			continue
		}
		out[service] = l
	}
	return out, nil
}

// acknowledged reads whether the operator accepted the request's unknown
// outcome. A request this host has no record of was acknowledged by nobody.
func (h *Host) acknowledged(ctx context.Context, l *leftover) {
	if l.requestID == "" {
		return
	}
	if record, err := h.state.Lookup(ctx, l.requestID); err == nil {
		l.acknowledged = record.Acknowledged
	}
}

// restoreLeftover reads what an earlier restore left. The note says which run;
// without one, of another host's state, the mark does.
func (h *Host) restoreLeftover(ctx context.Context, engine orchestrator.Engine, stack string, l *leftover, note *restoreNote,
	left orchestrator.SnapshotLeft) error {
	l.restore, l.marker = true, left.Marker != nil
	if note != nil {
		l.runID, l.requestID, l.snapshotID = note.RunID, note.RequestID, note.SnapshotID
		l.recorded, l.restored, l.safety = true, note.Restored, note.Safety
	} else {
		l.runID, l.requestID = left.Marker[orchestrator.SnapshotRunLabel], left.Marker[orchestrator.SnapshotRequestLabel]
	}
	if left.Container != nil {
		l.container = left.Container.ID
	}
	h.acknowledged(ctx, l)
	// Without a note, whether the command succeeded is not known, and so a
	// container may hold what it wrote since.
	if l.restored || !l.recorded {
		var err error
		if l.exists, err = serviceExists(ctx, engine, stack, l.service); err != nil {
			return fmt.Errorf("service %q: look for its container: %w", l.service, err)
		}
	}
	return nil
}

// serviceExists reports a container of the service, whatever its name is or was,
// running, stopped or set aside: the list is of all that carry its labels.
func serviceExists(ctx context.Context, engine orchestrator.Engine, stack, service string) (bool, error) {
	names, err := engine.ListStack(ctx, stack)
	if err != nil {
		return false, err
	}
	for _, name := range names {
		live, err := engine.InspectConfig(ctx, name)
		if errors.Is(err, orchestrator.ErrNotFound) {
			continue
		}
		if err != nil {
			return false, err
		}
		if live.SystemLabels["dill.stack"] == stack && live.SystemLabels["dill.service"] == service {
			return true, nil
		}
	}
	return false, nil
}

// blocking refuses the first of the services, by name, that is not to be
// started.
func blocking(left map[string]*leftover, stack string) error {
	for _, service := range slices.Sorted(maps.Keys(left)) {
		if l := left[service]; l.blocks() {
			if l.restore {
				return &Error{Reason: ReasonDataUnknown, Detail: cut(l.refusal(stack).Error(), MaxDetailBytes), DataUnknown: dataUnknown(left)}
			}
			return l.refusal(stack)
		}
	}
	return nil
}

// clearing says what a request does about the services it clears leftovers of.
type clearing struct {
	// saving and restoring stop a command that was left before they run.
	saving, restoring map[string]bool
	accepting         map[string]bool
}

// clearLeftovers settles what earlier saves and restores of these services
// left, before any of them is started, stopped or replaced. It refuses a
// service whose command may still be writing, and one whose data is unknown
// unless the request restores or accepts it. a holds the stack's lock.
func (a *applyRun) clearLeftovers(ctx context.Context, engine orchestrator.Engine, services []string, c clearing) error {
	var left map[string]*leftover
	if err := a.bounded(ctx, func(ctx context.Context) (err error) {
		left, err = a.h.leftovers(ctx, engine, a.engineID, a.stack, services)
		return err
	}); err != nil {
		return planError(ctx, err, a.valuesOrNil())
	}
	for _, service := range slices.Sorted(maps.Keys(left)) {
		l := left[service]
		saving := c.saving[service] || c.restoring[service]
		var err error
		switch {
		case l.restore:
			err = a.clearRestore(ctx, engine, l, c)
		case saving && l.blocks():
			continue
		case l.blocks():
			err = l.refusal(a.stack)
		default:
			err = a.stopLeftover(ctx, engine, l)
		}
		if err != nil {
			reason := ReasonSnapshotFailed
			if errors.Is(err, orchestrator.ErrDataUnknown) {
				reason = ReasonDataUnknown
			}
			failure := &Error{Reason: reason, Detail: a.text(err)}
			if reason == ReasonDataUnknown {
				failure.DataUnknown = dataUnknown(left)
			}
			return failure
		}
	}
	return nil
}

// clearRestore gets past an unfinished restore, for a request that restores the
// data again or accepts it, and only once nothing of the earlier run is left
// running.
func (a *applyRun) clearRestore(ctx context.Context, engine orchestrator.Engine, l *leftover, c clearing) error {
	if !c.restoring[l.service] && !c.accepting[l.service] || c.restoring[l.service] && l.exists {
		return l.refusal(a.stack)
	}
	if l.container != "" {
		if !l.acknowledged {
			return l.refusal(a.stack)
		}
		if err := a.stopLeftover(ctx, engine, l); err != nil {
			return err
		}
	}
	if !c.accepting[l.service] {
		return nil
	}
	if err := a.accept(ctx, engine, l); err != nil {
		return err
	}
	a.note(l.service, "its data was accepted as it is")
	return nil
}

func (a *applyRun) removeMark(ctx context.Context, engine any, l *leftover) error {
	if !l.marker {
		return nil
	}
	markers, ok := orchestrator.Unwrap(engine).(orchestrator.SnapshotMarkerEngine)
	if !ok {
		return l.refusal(a.stack)
	}
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	return markers.RemoveSnapshotMarker(ctx, orchestrator.SnapshotContainerName(a.stack, l.service))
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
