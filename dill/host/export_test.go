package host

import (
	"context"
	"encoding/json"
	"os"
	"time"

	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// The tests write state thousands of times and keep none of it, and they need
// not sit through the pauses between reads.
func init() {
	readRetryInterval = 20 * time.Millisecond
	// A rescan is long beside a test's waits, so that a change nobody is told of
	// shows.
	jobRescan, jobLook = 500*time.Millisecond, 10*time.Millisecond
	jobRetryFirst, jobRetryMax = 5*time.Millisecond, 50*time.Millisecond
	coordination.Sync = func(*os.File) error { return nil }
}

// KeepMaxBytes is how much previous content one rollback keeps.
const KeepMaxBytes = keepMaxBytes

// SetApplyHook makes Apply call f at its named points, for tests.
func SetApplyHook(f func(point string)) { applyHook = f }

// KeptJobs is what is on the disk of the stack's jobs.
func (h *Host) KeptJobs(stack string) (string, error) {
	engineID, err := h.engineNow(context.Background())
	if err != nil {
		return "", err
	}
	data, err := h.state.ReadJobs(engineID, stack)
	return string(data), err
}

// HoldSecrets takes a stack's secrets lock as a file writer does.
func (h *Host) HoldSecrets(stack string) (func(), error) { return h.state.LockSecrets(stack) }

// HoldQualified takes the locks of the qualified operation journal.
func (h *Host) HoldQualified(ctx context.Context, daemonID, stack string) (func(), error) {
	return h.state.HoldQualified(ctx, daemonID, stack, nil)
}

// RemovalDigest plans a stop, down or teardown against engine, as Plan and
// Apply read it, and returns the plan's digest.
func (h *Host) RemovalDigest(ctx context.Context, request Request, engine orchestrator.Engine) (string, error) {
	ev, err := h.evaluateRemoval(ctx, request)
	if err != nil {
		return "", err
	}
	found, err := h.observeRemoval(ctx, ev, engine, "DAEMON:ONE")
	if err != nil {
		return "", err
	}
	return found.plan.Digest, nil
}

// Ship plans what ShipBinds would do for the request and, when apply is set,
// does it, as the first change of an Apply does. It returns the plan's changes
// and the services it would restart.
func (h *Host) Ship(ctx context.Context, request Request, apply bool) ([]Change, map[string]string, error) {
	return h.ShipBetween(ctx, request, apply, nil)
}

// ShipBetween is Ship with between called after the plan is made and before
// anything is written, as a change on the host would land between the apply
// gate and the write.
func (h *Host) ShipBetween(ctx context.Context, request Request, apply bool, between func()) ([]Change, map[string]string, error) {
	ev, err := h.evaluate(ctx, request)
	if err != nil {
		return nil, nil, err
	}
	if ev.ship, err = h.shipping(ev); err != nil {
		return nil, nil, err
	}
	if between != nil {
		between()
	}
	if apply {
		if err := h.shipOut(ctx, ev.ship, shipStep{}); err != nil {
			return ev.ship.changes(), ev.ship.restarts(), err
		}
	}
	return ev.ship.changes(), ev.ship.restarts(), nil
}

// StateDirForTest is where the host keeps its state.
func (h *Host) StateDirForTest() string { return h.stateDir }

// RemovalPlan is RemovalDigest with the whole plan.
func (h *Host) RemovalPlan(ctx context.Context, request Request, engine orchestrator.Engine) (Plan, error) {
	ev, err := h.evaluateRemoval(ctx, request)
	if err != nil {
		return Plan{}, err
	}
	found, err := h.observeRemoval(ctx, ev, engine, "DAEMON:ONE")
	if err != nil {
		return Plan{}, err
	}
	return found.plan, nil
}

// SetEngine gives the Host an engine in place of the one at its socket.
func (h *Host) SetEngine(engine orchestrator.Engine) {
	h.engines = func(context.Context) (orchestrator.Engine, error) { return engine, nil }
}

// SeedLastImage notes the image a service without a container last ran.
func (h *Host) SeedLastImage(ctx context.Context, request Request, engineID, service, image string) error {
	ev, err := h.evaluate(ctx, request)
	if err != nil {
		return err
	}
	file, err := h.readSnapshots(engineID, ev.stack)
	if err != nil {
		return err
	}
	file.Images = map[string]string{service: image}
	data, err := json.Marshal(file)
	if err != nil {
		return err
	}
	return h.state.WriteSnapshots(engineID, ev.stack, data)
}

// SeedSnapshots records snapshots of a request's stack as saved by its recipe.
func (h *Host) SeedSnapshots(ctx context.Context, request Request, engineID string, records []SnapshotRecord) error {
	ev, err := h.evaluate(ctx, request)
	if err != nil {
		return err
	}
	for i := range records {
		records[i].Place = h.place(ev.cfg, ev.stack, records[i].Service)
	}
	data, err := json.Marshal(snapshotFile{Records: records})
	if err != nil {
		return err
	}
	return h.state.WriteSnapshots(engineID, ev.stack, data)
}

// RemoveSecretFileForTest removes a secret file without the lock that a running
// request holds.
func (h *Host) RemoveSecretFileForTest(stack, name string) (bool, error) {
	return h.secrets.Remove(stack, name)
}

// SetFreeSpace says what the engine's disk has free, and returns how to undo it.
func SetFreeSpace(free func(path string) (uint64, bool)) (undo func()) {
	old := orchestrator.FreeSpace
	orchestrator.FreeSpace = free
	return func() { orchestrator.FreeSpace = old }
}

// SetJobHook makes a run's start and end call f at their named points.
func SetJobHook(f func(point string)) { jobHook = f }

// AgeJobRun makes a waiting run one that could have started d earlier.
func (h *Host) AgeJobRun(stack, job string, d time.Duration) error {
	engineID, err := h.engineNow(context.Background())
	if err != nil {
		return err
	}
	return h.changeJobs(context.Background(), engineID, stack, func(f *jobFile) error {
		for i := range f.Jobs[job].Runs {
			f.Jobs[job].Runs[i].Since = f.Jobs[job].Runs[i].Since.Add(-d)
		}
		return nil
	})
}

// HoldStack takes the stack's lock as a request does.
func (h *Host) HoldStack(stack string) (func(), error) {
	engineID, err := h.engineNow(context.Background())
	if err != nil {
		return nil, err
	}
	lock, err := h.state.TryHoldStack(engineID, stack)
	if err != nil {
		return nil, err
	}
	return func() { lock.Release() }, nil
}

// KeptRuns are the runs on the disk of the stack's jobs, newest last, read
// without asking the engine.
func (h *Host) KeptRuns(stack string) (map[string][]JobRunRecord, error) {
	file, err := h.readJobs(*h.engineSeen.Load(), stack)
	if err != nil {
		return nil, err
	}
	out := map[string][]JobRunRecord{}
	for job, notes := range file.Jobs {
		for _, run := range notes.Runs {
			out[job] = append(out[job], run.JobRunRecord)
		}
	}
	return out, nil
}

// WriteKeptJobs writes what is on the disk of a stack's jobs, and
// ReadKeptJobs reads it.
func (h *Host) WriteKeptJobs(stack string, data []byte) error {
	return h.state.WriteJobs(*h.engineSeen.Load(), stack, data)
}

func (h *Host) ReadKeptJobs(stack string) (string, error) {
	data, err := h.state.ReadJobs(*h.engineSeen.Load(), stack)
	return string(data), err
}

// EngineSeen is the last ID the engine gave.
func (h *Host) EngineSeen() string { return *h.engineSeen.Load() }

// BlockStack leaves the stack with an unknown outcome, as an interrupted
// request does, until the returned function accepts it.
func (h *Host) BlockStack(stack, id string) (accept func() error, err error) {
	ctx := context.Background()
	engineID, err := h.engineNow(ctx)
	if err != nil {
		return nil, err
	}
	pending, _, err := h.state.Admit(ctx, id, "made-up", engineID, stack, "up")
	if err != nil {
		return nil, err
	}
	defer pending.Close()
	if err := pending.Lock(ctx); err != nil {
		return nil, err
	}
	return func() error { _, err := h.state.Accept(ctx, id); return err }, pending.Start()
}

// MarkMoving records that the stack is moving, until the returned function.
func (h *Host) MarkMoving(stack string) (done func() error, err error) {
	engineID, err := h.engineNow(context.Background())
	if err != nil {
		return nil, err
	}
	record := &moveRecord{Version: 1, Stack: stack, MoveState: MoveState{ID: "made-up", State: MoveMarked}}
	finish := func() error {
		record.State = MoveFinished
		return h.writeMove(engineID, record)
	}
	return finish, h.writeMove(engineID, record)
}
