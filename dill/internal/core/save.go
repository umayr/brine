package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// DataSaver saves the data of services and replaces nothing. It takes one
// service at a time: what [DataSaver.Save] stopped, [DataSaver.PutBack] starts
// again before the next one.
type DataSaver struct {
	run      *snapshotRun
	services map[string]*config.Service
}

var (
	// ErrNotPutBack means a service was stopped for its save and the engine
	// says that it does not run again.
	ErrNotPutBack = errors.New("it was stopped for its save and is not running again")
	// ErrPutBackUnknown means the engine did not say whether it does.
	ErrPutBackUnknown = errors.New("it was stopped for its save, and whether it runs again is not known")
)

// NewDataSaver takes the engine as it is: a save is not a change of the
// deployment.
func NewDataSaver(engine orchestrator.Engine, cfg *Config, stack, requestID string, recorder SnapshotRecorder) *DataSaver {
	return &DataSaver{services: cfg.Services,
		run: &snapshotRun{engine: engine, stack: stack, files: cfg.Files, recorder: recorder, request: requestID, hooked: withAfterStart(cfg),
			needs: map[string]*snapshotNeed{}}}
}

// Prepare pulls the snapshot images of these services and has the engine try
// their containers. It stops nothing and pulls no image of a service. Pulls do
// not count against timeout.
func (s *DataSaver) Prepare(ctx context.Context, names []string, timeout time.Duration) error {
	if len(names) == 0 {
		return nil
	}
	ctx, stop := dag.NewClock(ctx, timeout)
	defer stop()
	if err := s.run.engine.RemoveProbes(ctx, s.run.stack); err != nil {
		return err
	}
	if err := s.run.pull(ctx, s.services, names); err != nil {
		return err
	}
	return s.run.probe(ctx, s.services, names)
}

// read is the save of one service as its container is now.
func (s *DataSaver) read(ctx context.Context, name string) (*snapshotNeed, error) {
	r, svc := s.run, s.services[name]
	need := &snapshotNeed{service: name, spec: svc.Snapshot, container: svc.EffectiveContainerName(r.stack, name), joins: joinedNetworks(svc)}
	live, err := r.engine.InspectConfig(ctx, need.container)
	if err != nil {
		return nil, err
	}
	if err := orchestrator.CheckOwnership(need.container, r.stack, name, live); err != nil {
		return nil, err
	}
	need.containerID, need.current, need.grace = live.ID, live.ImageID, dag.StopGrace(nil, live)
	status, err := r.engine.ServiceStatus(ctx, live.ID)
	if err != nil {
		return nil, err
	}
	if status == nil {
		return nil, errors.New("no status of " + need.container)
	}
	need.running = SavedAsRunning(svc.Snapshot, status.State, live.RestartPolicy)
	return need, nil
}

// SavedAsRunning reports that a save treats a container in this state as
// running: it is stopped for the save and started again. One the engine is
// about to restart would otherwise write while it is saved. A save made while
// the service runs needs it to run now.
func SavedAsRunning(spec *config.Snapshot, state, restartPolicy string) bool {
	return state == "running" || !spec.WhileRunning() && orchestrator.RestartPending(state, restartPolicy)
}

// Save saves the data of one service with the image its container has. A
// running one that is not saved while running is stopped first, after stopping
// is called, which may refuse. It is not started again here, see PutBack.
//
// A save that began is seen through: a cancelled ctx does not end it. Its
// command may run for the block's timeout, or for limit when the block has none.
func (s *DataSaver) Save(ctx context.Context, name string, limit time.Duration, stopping func() error) error {
	ctx = context.WithoutCancel(ctx)
	look, looked := context.WithTimeout(ctx, snapshotStopTimeout)
	defer looked()
	need, err := s.read(look, name)
	if err != nil {
		return alone(saveRefused(name, SnapshotFailed, "cannot look at its container: %v", err))
	}
	if need.spec.WhileRunning() && !need.running {
		return alone(saveRefused(name, SnapshotFailed, "it saves while running and is not running"))
	}
	if !need.spec.WhileRunning() && need.running {
		if err := stopping(); err != nil {
			return err
		}
	}
	if t := need.spec.Timeout; t != nil {
		// saveContainer bounds the command by it. This is past it, with room
		// for the stop before.
		limit = time.Duration(*t)*time.Second + need.grace + snapshotStopTimeout
	}
	ctx, done := context.WithTimeout(ctx, limit)
	defer done()
	s.run.needs[name] = need
	return alone(s.run.save(ctx, name))
}

// Resumed reports that [DataSaver.PutBack] started the service, which has an
// afterStart hook, and saw it ready.
func (s *DataSaver) Resumed(name string) bool { return slices.Contains(s.run.resumed, name) }

// Unhealthy says why a service that [DataSaver.PutBack] started is not ready,
// and that its afterStart jobs do not run. It is nil of any other.
func (s *DataSaver) Unhealthy(name string) error { return s.run.unhealthy[name] }

// alone says of a failure that no replacement was waiting for the save.
func alone(err error) error {
	if failure, ok := errors.AsType[*SnapshotError](err); ok {
		failure.Alone = true
	}
	return err
}

// PutBack starts again what was stopped for the save of this service. stopped
// reports that something was. A service whose snapshot may still be writing
// stays down. The error is [ErrNotPutBack] or [ErrPutBackUnknown] unless the
// engine confirms that the same container runs.
func (s *DataSaver) PutBack(ctx context.Context, name string) (stopped bool, err error) {
	r := s.run
	if r.kept[name] {
		if !r.halted[name] {
			return false, nil // saved while running, so never stopped
		}
		return true, fmt.Errorf("%w: its snapshot container may still be running", ErrNotPutBack)
	}
	need := r.stopped[name]
	if need == nil {
		return false, nil
	}
	failed := r.restart(ctx)
	// The next call starts only what was stopped after this one.
	delete(r.stopped, name)
	return true, r.confirm(ctx, need, failed)
}

// confirm reads whether the container that was stopped runs. failed is what
// starting it said, which an answer that was lost does not decide.
func (r *snapshotRun) confirm(ctx context.Context, need *snapshotNeed, failed error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotStopTimeout)
	defer cancel()
	owner, err := orchestrator.OwnedID(ctx, r.engine, need.container, r.stack, need.service)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPutBackUnknown, errors.Join(failed, err))
	}
	if owner != need.containerID {
		return fmt.Errorf("%w: its container is gone or another one", ErrNotPutBack)
	}
	status, err := r.engine.ServiceStatus(ctx, owner)
	switch {
	case err != nil || status == nil:
		return fmt.Errorf("%w: %w", ErrPutBackUnknown, errors.Join(failed, err))
	case status.State == "running":
		return nil
	case failed != nil:
		return fmt.Errorf("%w: %w", ErrNotPutBack, failed)
	}
	return fmt.Errorf("%w: it is %s", ErrNotPutBack, status.State)
}
