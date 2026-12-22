package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// ErrSnapshotRequired means an update changes the image of a service that
// declares a snapshot, and this deployment has nowhere to record one.
var ErrSnapshotRequired = errors.New("data has to be saved before this update")

// SnapshotState is how a save ended.
type SnapshotState string

// The states of a save.
const (
	SnapshotSaved   SnapshotState = "saved"
	SnapshotFailed  SnapshotState = "failed"
	SnapshotUnknown SnapshotState = "unknown"
)

// SnapshotError is a save that did not succeed, so the service was not
// replaced.
type SnapshotError struct {
	Service string
	State   SnapshotState
	Detail  string
	// Writing means the snapshot's container or host command could not be
	// confirmed stopped, so the service was left stopped.
	Writing bool
	// Host is the name of the host command, when one ran it.
	Host string
	// Restore means it was a restore that failed, not a save.
	Restore bool
	// Removal reports that an earlier removal of the service's stored
	// snapshots could not be got past. Nothing was saved or restored.
	Removal bool
}

func (e *SnapshotError) Error() string {
	out := fmt.Sprintf("service %q was not replaced: saving its data %s: %s", e.Service, e.State, e.Detail)
	switch {
	case e.Removal:
		what := "replaced"
		if e.Restore {
			what = "restored"
		}
		return fmt.Sprintf("service %q was not %s: an earlier removal of its stored snapshots is not settled: %s", e.Service, what, e.Detail)
	case e.Restore:
		out = fmt.Sprintf("the restore of service %q %s: %s", e.Service, e.State, e.Detail)
	}
	if e.Writing {
		ran := "its snapshot container"
		if e.Host != "" {
			ran = fmt.Sprintf("host command %q", e.Host)
		}
		out += "; " + ran + " may still be running, so a service stopped for it is not started"
	}
	return out
}

// Is makes a save that may still be writing keep the service down.
func (e *SnapshotError) Is(target error) bool {
	return e.Writing && target == orchestrator.ErrStillWriting
}

// SnapshotRecorder keeps the records of the saves a deployment runs. A save
// whose record cannot be written did not succeed.
type SnapshotRecorder interface {
	// LastImage is the image ID a service that has no container was last run
	// with, or "" when none is recorded.
	LastImage(service string) (string, error)
	// Saving records a save that is about to start and returns its ID.
	Saving(service, imageID string) (string, error)
	// Saved records how it ended. stopped says that nothing of it still runs.
	Saved(service, id string, state SnapshotState, detail string, stopped bool) error
	// NotNeeded notes a service whose image turned out not to change.
	NotNeeded(service string)
	// Restarted notes, at the end of the deployment, a service that was stopped
	// for its save or restore. back says that the engine confirmed its old
	// container is running again, and everything a restore stopped with it. down
	// are those of the latter that are not. It is told of saves and restores
	// that succeeded too.
	Restarted(service string, back bool, down []string)
}

const snapshotStopTimeout = time.Minute

// snapshotNeed is one save a deployment has to run.
type snapshotNeed struct {
	service     string
	spec        *config.Snapshot
	container   string // the service's own name
	containerID string // "" when the service has none
	running     bool
	current     string // the image ID the data was run with
}

type snapshotRun struct {
	engine   orchestrator.Engine // not wrapped: these are not the deployment's changes
	stack    string
	request  string // the ID of the request, when it has one
	runner   SnapshotRunner
	recorder SnapshotRecorder
	needs    map[string]*snapshotNeed

	restores map[string]Restore
	notes    RestoreRecorder
	step     func(string)
	// restoring are the restores to run, and restored those that succeeded and
	// whose service is still to be created.
	restoring map[string]*restoreNeed

	mu       sync.Mutex
	restored map[string]bool
	stopped  map[string]*snapshotNeed // services stopped for their save
	halted   map[string]bool          // those the engine said it stopped
	kept     map[string]bool          // those that are not to be started again
}

// snapshotCandidates are the services whose replacement may need a save.
func snapshotCandidates(selected map[string]*config.Service, actions map[string]dag.Action, skip []string) []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(actions)) {
		a := actions[name]
		if s := selected[name]; s != nil && s.Snapshot != nil && !slices.Contains(skip, name) &&
			(a == dag.ActionCreate || a == dag.ActionRecreate) {
			out = append(out, name)
		}
	}
	return out
}

// pull pulls the images of the candidates' snapshots.
func (r *snapshotRun) pull(ctx context.Context, selected map[string]*config.Service, names []string) error {
	for _, name := range names {
		if selected[name].Snapshot.Host != "" {
			continue
		}
		j := snapshotJob(selected[name].Snapshot)
		exists, err := r.engine.ImageExists(ctx, j.Image)
		if err != nil {
			return err
		}
		if pullsJob(j, exists) {
			if err := r.engine.PullImage(ctx, j.Image, io.Discard); err != nil {
				return fmt.Errorf("pull snapshot image of service %q failed", name)
			}
		}
	}
	return nil
}

func snapshotJob(s *config.Snapshot) *config.Job {
	return &config.Job{Image: s.Image, PullPolicy: s.PullPolicy}
}

// probe has the engine try their containers, so that one it rejects fails
// before any change.
func (r *snapshotRun) probe(ctx context.Context, selected map[string]*config.Service, names []string) error {
	for _, name := range names {
		if selected[name].Snapshot.Host != "" {
			continue
		}
		workload := config.SnapshotWorkload(name)
		probeCtx := ctx
		if files, ok := config.SecretFilesFrom(ctx); ok {
			probeCtx = config.WithSecretFiles(ctx, files.ForJob(workload))
		}
		if err := r.engine.ProbeService(probeCtx, workload, selected[name].Snapshot.Workload(), r.stack); err != nil {
			if errors.As(err, new(*orchestrator.StorageError)) {
				return storageAs(err, orchestrator.StorageOfSnapshot, name)
			}
			return fmt.Errorf("service %q snapshot: %w", name, err)
		}
	}
	return nil
}

// find settles which candidates have data to save: those whose image ID
// changes. It runs after the pulls and before any change.
func (r *snapshotRun) find(ctx context.Context, selected map[string]*config.Service, actions map[string]dag.Action, names []string) error {
	r.needs = map[string]*snapshotNeed{}
	for _, name := range names {
		svc := selected[name]
		need := &snapshotNeed{service: name, spec: svc.Snapshot, container: svc.EffectiveContainerName(r.stack, name)}
		if actions[name] == dag.ActionRecreate {
			live, err := r.engine.InspectConfig(ctx, need.container)
			if err != nil {
				return err
			}
			if err := orchestrator.CheckOwnership(need.container, r.stack, name, live); err != nil {
				return err
			}
			need.containerID, need.current = live.ID, live.ImageID
			status, err := r.engine.ServiceStatus(ctx, live.ID)
			if err != nil {
				return err
			}
			need.running = status != nil && status.State == "running"
		} else if r.recorder != nil {
			last, err := r.recorder.LastImage(name)
			if err != nil {
				return err
			}
			need.current = last
		}
		if need.current == "" {
			continue
		}
		next, err := r.engine.LocalImageID(orchestrator.WithPlatform(ctx, svc.Platform), svc.ImageRef())
		if err != nil {
			return err
		}
		if strings.TrimPrefix(next, "sha256:") == strings.TrimPrefix(need.current, "sha256:") {
			if r.recorder != nil {
				r.recorder.NotNeeded(name)
			}
			continue
		}
		r.needs[name] = need
	}
	if len(r.needs) == 0 {
		return nil
	}
	all := strings.Join(slices.Sorted(maps.Keys(r.needs)), ", ")
	if r.recorder == nil {
		return fmt.Errorf("%w: %s", ErrSnapshotRequired, all)
	}
	for _, name := range slices.Sorted(maps.Keys(r.needs)) {
		if need := r.needs[name]; need.spec.WhileRunning() && !need.running {
			return &SnapshotError{Service: name, State: SnapshotFailed, Detail: "it saves while running and is not running; start it, or skip its snapshot"}
		}
	}
	return nil
}

func saveRefused(service string, state SnapshotState, format string, args ...any) *SnapshotError {
	return &SnapshotError{Service: service, State: state, Detail: fmt.Sprintf(format, args...)}
}

// save runs one service's save. The service stays stopped after a successful
// one, for its replacement; restart puts back what was not replaced.
func (r *snapshotRun) save(ctx context.Context, name string) error {
	if r.restoring[name] != nil {
		return r.restore(ctx, name)
	}
	need := r.needs[name]
	if need == nil {
		return nil
	}
	return r.saveNeed(ctx, need)
}

func (r *snapshotRun) saveNeed(ctx context.Context, need *snapshotNeed) error {
	name := need.service
	if err := r.clearEarlier(ctx, name, false); err != nil {
		return err
	}
	if need.spec.Host != "" {
		return r.saveHost(ctx, need)
	}
	return r.saveContainer(ctx, need)
}

// clearEarlier stops what an earlier save of the service left behind, so that
// only one thing writes. restoring keeps the mark of an earlier restore, which
// this one takes over.
func (r *snapshotRun) clearEarlier(ctx context.Context, name string, restoring bool) error {
	writing := func(format string, args ...any) error {
		e := saveRefused(name, SnapshotFailed, format, args...)
		e.Writing = true
		return e
	}
	refuse := func(format string, args ...any) error { return saveRefused(name, SnapshotFailed, format, args...) }
	// A removal cannot write the service's data, so one that goes on does not
	// keep the service down.
	if err := SettleRemoval(ctx, r.engine, r.runner, r.recorder, r.stack, name); err != nil {
		e := saveRefused(name, SnapshotFailed, "%v", err)
		e.Removal, e.Restore = true, restoring
		return e
	}
	container := orchestrator.SnapshotContainerName(r.stack, name)
	if jobs, ok := r.engine.(orchestrator.JobEngine); ok {
		switch left, err := jobs.InspectJob(ctx, container); {
		case errors.Is(err, orchestrator.ErrNotFound):
		case err != nil:
			return refuse("cannot look for an earlier snapshot container: %v", err)
		case left.Labels[orchestrator.JobStackLabel] != r.stack || left.Labels[orchestrator.JobNameLabel] != config.SnapshotWorkload(name):
			return refuse("container %s is not this snapshot's", container)
		default:
			if left.Running && !r.stop(ctx, jobs, left.ID) {
				return writing("an earlier snapshot container is still running: %s", container)
			}
			if err := jobs.RemoveJob(ctx, left.ID); err != nil {
				return refuse("cannot remove the earlier snapshot container %s: %v", container, err)
			}
		}
	}
	marker, err := orchestrator.SnapshotMarker(ctx, r.engine, r.stack, name)
	if err != nil {
		return refuse("%v", err)
	}
	if marker == nil {
		return nil
	}
	runID := marker[orchestrator.SnapshotRunLabel]
	if marker[orchestrator.SnapshotOperationLabel] == string(SnapshotOperationRestore) {
		if restoring {
			return nil
		}
		return refuse("%v", orchestrator.DataUnknownRefusal(name, runID))
	}
	if r.runner == nil {
		return writing("%v", orchestrator.SnapshotMarkerRefusal(r.stack, name, marker[orchestrator.SnapshotHostLabel], runID))
	}
	if state, err := r.runner.Lookup(ctx, runID); err != nil || !state.ended() && state != HostNotStarted {
		if _, stopped := StopHostRun(ctx, r.runner, runID); !stopped {
			command := marker[orchestrator.SnapshotHostLabel]
			e := saveRefused(name, SnapshotFailed, "earlier host command %q is not known to have stopped: run %s", command, runID)
			e.Writing, e.Host = true, command
			return e
		}
	}
	if err := r.removeMarker(ctx, name); err != nil {
		return refuse("%v", err)
	}
	return nil
}

func (r *snapshotRun) removeMarker(ctx context.Context, name string) error {
	markers, ok := r.engine.(orchestrator.SnapshotMarkerEngine)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotStopTimeout)
	defer cancel()
	return markers.RemoveSnapshotMarker(ctx, orchestrator.SnapshotContainerName(r.stack, name))
}

// record notes how a save ended and returns its failure, or that it could not
// be recorded.
func (r *snapshotRun) record(name, id string, failure *SnapshotError) error {
	state, detail := SnapshotSaved, ""
	if failure != nil {
		state, detail = failure.State, failure.Detail
	}
	stopped := failure == nil || !failure.Writing
	if err := r.recorder.Saved(name, id, state, detail, stopped); err != nil && failure == nil {
		return saveRefused(name, SnapshotFailed, "cannot record the save: %v", err)
	}
	if failure != nil {
		return failure
	}
	return nil
}

// stopService stops a service that is not saved while running, and notes it so
// that restart starts it again.
func (r *snapshotRun) stopService(ctx context.Context, need *snapshotNeed) error {
	if need.spec.WhileRunning() || !need.running {
		return nil
	}
	r.mu.Lock()
	if r.stopped == nil {
		r.stopped = map[string]*snapshotNeed{}
	}
	// Before the stop: one whose answer is lost is put back too.
	r.stopped[need.service] = need
	r.mu.Unlock()
	return r.halt(ctx, need)
}

// halt stops a service's container and notes that the engine said so.
func (r *snapshotRun) halt(ctx context.Context, need *snapshotNeed) error {
	if err := r.engine.StopService(ctx, need.containerID); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.halted == nil {
		r.halted = map[string]bool{}
	}
	r.halted[need.service] = true
	return nil
}

// keepStopped forgets a service that is not to be started again, because its
// data may still be written.
func (r *snapshotRun) keepStopped(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.stopped, name)
	if r.kept == nil {
		r.kept = map[string]bool{}
	}
	r.kept[name] = true
}

func (r *snapshotRun) within(ctx context.Context, spec *config.Snapshot) (context.Context, context.CancelFunc) {
	if spec.Timeout == nil {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, time.Duration(*spec.Timeout)*time.Second)
}

func (r *snapshotRun) saveContainer(ctx context.Context, need *snapshotNeed) error {
	name := need.service
	refuse := func(state SnapshotState, format string, args ...any) *SnapshotError {
		return saveRefused(name, state, format, args...)
	}
	jobs, ok := r.engine.(orchestrator.JobEngine)
	if !ok {
		return refuse(SnapshotFailed, "the engine cannot run the command")
	}
	container := orchestrator.SnapshotContainerName(r.stack, name)
	workload := config.SnapshotWorkload(name)
	mounts, secrets, err := jobStorage(ctx, workload, &config.Job{Mounts: need.spec.Mounts, Secrets: need.spec.Secrets,
		DeclaredVolumes: need.spec.DeclaredVolumes, BaseDir: need.spec.BaseDir})
	if err != nil {
		return refuse(SnapshotFailed, "%v", err)
	}
	id, err := r.recorder.Saving(name, need.current)
	if err != nil {
		return refuse(SnapshotFailed, "cannot start the save: %v", err)
	}
	if err := r.stopService(ctx, need); err != nil {
		return r.record(name, id, refuse(SnapshotFailed, "cannot stop the service: %v", err))
	}
	env := []string{"DILL_SNAPSHOT_ID=" + id, "DILL_SNAPSHOT_OPERATION=save", "DILL_SNAPSHOT_STACK=" + r.stack, "DILL_SNAPSHOT_SERVICE=" + name}
	for k, v := range need.spec.Environment {
		env = append(env, k+"="+v)
	}
	sort.Strings(env)
	created, err := jobs.CreateJob(ctx, orchestrator.JobSpec{Name: container, Image: need.spec.Image, Command: need.spec.Save, Env: env,
		User: need.spec.User, Network: r.stack, Stack: r.stack, Mounts: mounts, Secrets: secrets, Labels: map[string]string{
			orchestrator.JobStackLabel:        r.stack,
			orchestrator.JobNameLabel:         workload,
			orchestrator.JobStartedLabel:      time.Now().UTC().Format(time.RFC3339Nano),
			orchestrator.SnapshotRunLabel:     id,
			orchestrator.SnapshotRequestLabel: r.request,
		}})
	if err != nil {
		return r.record(name, id, refuse(SnapshotFailed, "cannot create the snapshot container: %v", err))
	}
	wait, cancel := r.within(ctx, need.spec)
	defer cancel()
	var result orchestrator.JobResult
	if err = jobs.StartJob(wait, created); err == nil {
		result, err = jobs.WaitJob(wait, created)
	}
	var failure *SnapshotError
	switch {
	case err == nil && result.Known && result.ExitCode == 0:
	case err == nil && result.Known:
		failure = refuse(SnapshotFailed, "the command exited %d", result.ExitCode)
	default:
		if errors.Is(wait.Err(), context.DeadlineExceeded) {
			failure = refuse(SnapshotFailed, "the command timed out")
		} else {
			failure = refuse(SnapshotUnknown, "how the command ended is not known")
		}
		if !r.stop(ctx, jobs, created) {
			failure.State, failure.Writing = SnapshotUnknown, true
			r.keepStopped(name)
			return r.record(name, id, failure)
		}
	}
	err = r.record(name, id, failure)
	// The record is what stays; a container that cannot be removed now is
	// removed before the next save.
	cleanup, done := context.WithTimeout(context.WithoutCancel(ctx), snapshotStopTimeout)
	defer done()
	_ = jobs.RemoveJob(cleanup, created)
	return err
}

// saveHost has the host run the command the recipe names. The service is not
// started again, and the marker stays, unless the runner proves the run has
// stopped.
func (r *snapshotRun) saveHost(ctx context.Context, need *snapshotNeed) error {
	name := need.service
	refuse := func(state SnapshotState, format string, args ...any) *SnapshotError {
		e := saveRefused(name, state, format, args...)
		e.Host = need.spec.Host
		return e
	}
	command := need.spec.Host
	markers, ok := r.engine.(orchestrator.SnapshotMarkerEngine)
	if r.runner == nil || !ok {
		return refuse(SnapshotFailed, "nothing here can run host command %q", command)
	}
	id, err := r.recorder.Saving(name, need.current)
	if err != nil {
		return refuse(SnapshotFailed, "cannot start the save: %v", err)
	}
	// Before the service is stopped: without a marker, the dill command could
	// start it beside the command.
	if err := markers.CreateSnapshotMarker(ctx, orchestrator.SnapshotContainerName(r.stack, name), map[string]string{
		orchestrator.JobStackLabel:        r.stack,
		orchestrator.JobNameLabel:         config.SnapshotWorkload(name),
		orchestrator.SnapshotRunLabel:     id,
		orchestrator.SnapshotRequestLabel: r.request,
		orchestrator.SnapshotHostLabel:    need.spec.Host,
	}); err != nil {
		return r.record(name, id, refuse(SnapshotFailed, "cannot create the snapshot marker: %v", err))
	}
	// The marker of a run that has stopped. One that stays is settled later.
	unmark := func() { _ = r.removeMarker(ctx, name) }
	if err := r.stopService(ctx, need); err != nil {
		unmark()
		return r.record(name, id, refuse(SnapshotFailed, "cannot stop the service: %v", err))
	}
	wait, cancel := r.within(ctx, need.spec)
	defer cancel()
	state, err := HostUnknown, wait.Err()
	if err == nil {
		state, err = r.runner.Run(wait, HostRun{ID: id, SnapshotID: id, RequestID: r.request, Name: need.spec.Host,
			Stack: r.stack, Service: name, Operation: SnapshotOperationSave})
	}
	var failure *SnapshotError
	switch {
	case err == nil && state == HostSucceeded:
	case err == nil && state == HostFailed:
		failure = refuse(SnapshotFailed, "host command %q failed", command)
	case err == nil && state == HostStopped:
		failure = refuse(SnapshotFailed, "host command %q ended without a result", command)
	case err == nil && state == HostNotStarted:
		failure = refuse(SnapshotFailed, "host command %q never started", command)
	default:
		timedOut := errors.Is(wait.Err(), context.DeadlineExceeded)
		switch {
		case timedOut:
			failure = refuse(SnapshotFailed, "host command %q timed out", command)
		case ctx.Err() != nil:
			failure = refuse(SnapshotFailed, "the save was cancelled")
		default:
			// The runner's own error is not copied: it may hold anything.
			failure = refuse(SnapshotUnknown, "how host command %q ended is not known", command)
		}
		last, stopped := StopHostRun(ctx, r.runner, id)
		if !stopped {
			failure.State, failure.Writing = SnapshotUnknown, true
			r.keepStopped(name)
			// The record stays "saving": it is looked up again later.
			return failure
		}
		if last != HostSucceeded && last != HostUnknown {
			failure.State = SnapshotFailed
		}
	}
	err = r.record(name, id, failure)
	unmark()
	return err
}

// stop stops a snapshot's container and reports whether the engine confirms
// that it is not running.
func (r *snapshotRun) stop(ctx context.Context, jobs orchestrator.JobEngine, id string) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotStopTimeout)
	defer cancel()
	// A stop that reports an error may still have worked, so only what the
	// engine says next decides.
	_ = r.engine.StopService(ctx, id)
	state, err := jobs.InspectJob(ctx, id)
	return errors.Is(err, orchestrator.ErrNotFound) || err == nil && !state.Running && (state.Exited || state.Created)
}

// restart starts again what was stopped for a save and not replaced. A service
// whose snapshot may still be writing stays down.
func (r *snapshotRun) restart(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotStopTimeout)
	defer cancel()
	// What depends on a restored service that was not created stays stopped.
	for name := range r.restored {
		r.keepDown(r.restoring[name])
	}
	var errs []error
	// up are those the engine says are running, and started those of them that
	// this call started.
	up, started := map[string]bool{}, map[string]bool{}
	running := func(id string) bool {
		status, err := r.engine.ServiceStatus(ctx, id)
		return err == nil && status != nil && status.State == "running"
	}
	for name, need := range r.stopped {
		id := need.containerID
		// Only while it is still the service's container. One that was set
		// aside and not removed stays stopped: its replacement has its data.
		owner, err := orchestrator.OwnedID(ctx, r.engine, need.container, r.stack, name)
		if err != nil {
			errs = append(errs, fmt.Errorf("service %q was stopped for its save and was not started again: %w", name, err))
			continue
		}
		if owner != id {
			continue
		}
		if running(id) {
			up[name] = true
			continue
		}
		if err := r.engine.StartExisting(ctx, id); err != nil {
			errs = append(errs, fmt.Errorf("service %q was stopped for its save and could not be started again: %w", name, err))
			continue
		}
		if running(id) {
			up[name], started[name] = true, true
		}
	}
	r.report(up, started)
	return errors.Join(errs...)
}

// report tells the recorder which services with a save or restore are back.
// One that was running all along, and that the engine never said it stopped,
// does not count.
func (r *snapshotRun) report(up, started map[string]bool) {
	if r.recorder == nil {
		return
	}
	names := map[string]bool{}
	for name := range r.needs {
		names[name] = true
	}
	for name := range r.restoring {
		names[name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		var down []string
		if need := r.restoring[name]; need != nil && !r.kept[name] {
			for _, d := range need.halting {
				if !up[d] {
					down = append(down, d)
				}
			}
		}
		back := up[name] && (started[name] || r.halted[name]) && len(down) == 0
		if back || len(down) > 0 {
			r.recorder.Restarted(name, back, down)
		}
	}
}
