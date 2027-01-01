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

// The operations a snapshot container's labels and a restore's marker name.
const (
	SnapshotOperationRestore = "restore"
	// SnapshotOperationRemove deletes a stored snapshot, and nothing else. Its
	// command succeeds only when nothing is left of the snapshot, also when it
	// was already gone.
	SnapshotOperationRemove = "remove"
)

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
	// Writing means the snapshot's container could not be confirmed stopped,
	// so the service was left stopped.
	Writing bool
	// Restore means it was a restore that failed, not a save.
	Restore bool
	// Removal reports that an earlier removal of the service's stored
	// snapshots could not be got past. Nothing was saved or restored.
	Removal bool
	// Alone means a save of a [DataSaver], which replaces nothing.
	Alone bool
}

func (e *SnapshotError) Error() string {
	out := fmt.Sprintf("service %q was not replaced: saving its data %s: %s", e.Service, e.State, e.Detail)
	if e.Alone {
		out = fmt.Sprintf("saving the data of service %q %s: %s", e.Service, e.State, e.Detail)
	}
	switch {
	case e.Removal:
		what := "replaced"
		if e.Restore {
			what = "restored"
		}
		if e.Alone {
			what = "saved"
		}
		return fmt.Sprintf("service %q was not %s: an earlier removal of its stored snapshots is not settled: %s", e.Service, what, e.Detail)
	case e.Restore:
		out = fmt.Sprintf("the restore of service %q %s: %s", e.Service, e.State, e.Detail)
	}
	if e.Writing {
		out += "; its snapshot container may still be running, so a service stopped for it is not started"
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
	current     string        // the image ID the data was run with
	grace       time.Duration // of its stop
	joins       *config.Job   // see joinedNetworks
	saved       bool
}

type snapshotRun struct {
	engine   orchestrator.Engine // not wrapped: these are not the deployment's changes
	stack    string
	files    *config.SecretFiles
	request  string // the ID of the request, when it has one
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
	// hooked are the services with an afterStart hook, and resumed those of
	// them that restart started and saw ready.
	hooked  map[string]*config.Service
	resumed []string
	// unhealthy says of those of them that were started again and did not
	// become healthy.
	unhealthy map[string]error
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
		j := snapshotJob(selected[name].Snapshot)
		exists, err := r.engine.ImageExists(ctx, j.Image, "")
		if err != nil {
			return err
		}
		if pullsJob(j, exists) {
			if err := dag.Pull(ctx, r.engine, j.Image, "", io.Discard); err != nil {
				return fmt.Errorf("pull snapshot image of service %q failed", name)
			}
		}
		spec, workload := selected[name].Snapshot, config.SnapshotWorkload(name)
		if !config.HasSecretVariables(spec.Secrets) {
			continue
		}
		_, secrets, err := jobStorage(r.files, workload, &config.Job{Secrets: spec.Secrets})
		if err == nil {
			err = orchestrator.PrepareVariables(ctx, r.engine, spec.Image, nil, spec.Save, secrets)
		}
		if err != nil {
			return fmt.Errorf("service %q snapshot: %w", name, err)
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
		workload := config.SnapshotWorkload(name)
		if err := r.engine.ProbeService(ctx, workload, selected[name].Snapshot.Workload(), r.stack, orchestrator.StartOptions{Files: r.files.ForJob(workload)}); err != nil {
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
		need := &snapshotNeed{service: name, spec: svc.Snapshot, container: svc.EffectiveContainerName(r.stack, name), joins: joinedNetworks(svc)}
		if actions[name] == dag.ActionRecreate {
			live, err := r.engine.InspectConfig(ctx, need.container)
			if err != nil {
				return err
			}
			if err := orchestrator.CheckOwnership(need.container, r.stack, name, live); err != nil {
				return err
			}
			need.containerID, need.current, need.grace = live.ID, live.ImageID, dag.StopGrace(nil, live)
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
		next, err := r.engine.LocalImageID(ctx, svc.ImageRef(), svc.Platform)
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
	if need == nil || need.saved {
		return nil
	}
	err := r.saveNeed(ctx, need)
	need.saved = err == nil
	return err
}

func (r *snapshotRun) saveNeed(ctx context.Context, need *snapshotNeed) error {
	name := need.service
	if err := r.clearEarlier(ctx, name, false); err != nil {
		return err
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
	if err := SettleRemoval(ctx, r.engine, r.recorder, r.stack, name); err != nil {
		e := saveRefused(name, SnapshotFailed, "%v", err)
		e.Removal, e.Restore = true, restoring
		return e
	}
	container := orchestrator.SnapshotContainerName(r.stack, name)
	switch left, err := r.engine.InspectJob(ctx, container); {
	case errors.Is(err, orchestrator.ErrNotFound):
	case err != nil:
		return refuse("cannot look for an earlier snapshot container: %v", err)
	case left.Labels[orchestrator.JobStackLabel] != r.stack || left.Labels[orchestrator.JobNameLabel] != config.SnapshotWorkload(name):
		return refuse("container %s is not this snapshot's", container)
	default:
		if left.Running && !r.stop(ctx, left.ID) {
			return writing("an earlier snapshot container is still running: %s", container)
		}
		if err := r.engine.RemoveJob(ctx, left.ID); err != nil {
			return refuse("cannot remove the earlier snapshot container %s: %v", container, err)
		}
	}
	marker, err := orchestrator.SnapshotMarker(ctx, r.engine, r.stack, name)
	if err != nil {
		return refuse("%v", err)
	}
	// The marker is a restore's: the data is unknown until one succeeds.
	if marker != nil && !restoring {
		return refuse("%v", orchestrator.DataUnknownRefusal(name, marker[orchestrator.SnapshotRunLabel]))
	}
	return nil
}

func (r *snapshotRun) removeMarker(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotStopTimeout)
	defer cancel()
	return r.engine.RemoveSnapshotMarker(ctx, orchestrator.SnapshotContainerName(r.stack, name))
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

// halt stops a service's container and notes that the engine said so. A stop
// that began is seen through: restart must not find the container still running.
func (r *snapshotRun) halt(ctx context.Context, need *snapshotNeed) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	stop, done := dag.Outlast(ctx, need.grace)
	defer done()
	if err := r.engine.StopService(stop, need.containerID); err != nil {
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

// joinedNetworks says, as a job would, what the containers of a save and a
// restore join: the stack's network and the service's, without its aliases and
// addresses. It is nil for a service with no other network than the stack's.
func joinedNetworks(svc *config.Service) *config.Job {
	joins := &config.Job{Networks: []config.NetworkAttachment{{Network: config.DefaultNetwork}}, DeclaredNetworks: svc.DeclaredNetworks}
	for _, a := range svc.Networks {
		if a.Network != config.DefaultNetwork {
			joins.Networks = append(joins.Networks, config.NetworkAttachment{Network: a.Network})
		}
	}
	if len(joins.Networks) == 1 {
		return nil
	}
	return joins
}

// makeNetworks has those made, before anything is stopped, and returns the
// attachments. None leaves a container on the stack's network, which is also all
// it gets on an engine that cannot join several.
func (r *snapshotRun) makeNetworks(ctx context.Context, need *snapshotNeed) ([]config.ResolvedNetwork, error) {
	if need.joins == nil || r.engine.CheckNetworkAttachments(config.SnapshotWorkload(need.service), len(need.joins.Networks)) != nil {
		return nil, nil
	}
	return (&jobRun{engine: r.engine, stack: r.stack}).makeNetworks(ctx, need.joins)
}

func (r *snapshotRun) saveContainer(ctx context.Context, need *snapshotNeed) error {
	name := need.service
	refuse := func(state SnapshotState, format string, args ...any) *SnapshotError {
		return saveRefused(name, state, format, args...)
	}
	container := orchestrator.SnapshotContainerName(r.stack, name)
	workload := config.SnapshotWorkload(name)
	mounts, secrets, err := jobStorage(r.files, workload, &config.Job{Mounts: need.spec.Mounts, Secrets: need.spec.Secrets,
		DeclaredVolumes: need.spec.DeclaredVolumes, BaseDir: need.spec.BaseDir})
	if err != nil {
		return refuse(SnapshotFailed, "%v", err)
	}
	networks, err := r.makeNetworks(ctx, need)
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
	created, err := r.engine.CreateJob(ctx, orchestrator.JobSpec{Name: container, Image: need.spec.Image, Command: need.spec.Save, Env: env,
		User: need.spec.User, Network: r.stack, Networks: networks, Stack: r.stack, Mounts: mounts, Secrets: secrets, Labels: map[string]string{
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
	if err = r.engine.StartJob(wait, created); err == nil {
		result, err = r.engine.WaitJob(wait, created)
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
		if !r.stop(ctx, created) {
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
	_ = r.engine.RemoveJob(cleanup, created)
	return err
}

// stop stops a snapshot's container and reports whether the engine confirms
// that it is not running.
func (r *snapshotRun) stop(ctx context.Context, id string) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotStopTimeout)
	defer cancel()
	// A stop that reports an error may still have worked, so only what the
	// engine says next decides.
	_ = r.engine.StopService(ctx, id)
	state, err := r.engine.InspectJob(ctx, id)
	return errors.Is(err, orchestrator.ErrNotFound) || err == nil && !state.Running && (state.Exited || state.Created)
}

// startPauses are the waits before starting a container is tried again.
var startPauses = []time.Duration{time.Second, 3 * time.Second}

// startAgain starts a container that was stopped for its save. A busy engine can
// refuse once what it takes a moment later, and the service would stay down.
func (r *snapshotRun) startAgain(ctx context.Context, id string, running func(string) bool) error {
	err := r.engine.StartExisting(ctx, id)
	for _, pause := range startPauses {
		if err == nil || errors.Is(err, orchestrator.ErrNotFound) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(pause):
		}
		// The start may have been done although it was answered with an error.
		if running(id) {
			return nil
		}
		err = r.engine.StartExisting(ctx, id)
	}
	return err
}

// restart starts again what was stopped for a save and not replaced. A service
// whose snapshot may still be writing stays down. Once all are started, it
// waits for those with an afterStart hook to be healthy: what comes of that is
// in resumed and unhealthy, and no part of its error.
func (r *snapshotRun) restart(ctx context.Context) error {
	waiting := context.WithoutCancel(ctx)
	ctx, cancel := context.WithTimeout(waiting, snapshotStopTimeout)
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
		if err := r.startAgain(ctx, id, running); err != nil {
			errs = append(errs, fmt.Errorf("service %q was stopped for its save and could not be started again: %w", name, err))
			continue
		}
		if running(id) {
			up[name], started[name] = true, true
		}
	}
	r.report(up, started)
	// Past the bound of the starts, and only now: one service may need another
	// to be healthy.
	for _, name := range slices.Sorted(maps.Keys(started)) {
		svc := r.hooked[name]
		if svc == nil {
			continue
		}
		if err := dag.AwaitHealthy(waiting, r.engine, r.stopped[name].containerID, name, svc); err != nil {
			if r.unhealthy == nil {
				r.unhealthy = map[string]error{}
			}
			r.unhealthy[name] = fmt.Errorf("service %q was started again and did not become healthy, so its afterStart jobs did not run: %w", name, err)
			continue
		}
		r.resumed = append(r.resumed, name)
	}
	return errors.Join(errs...)
}

// cameUpUnhealthy are the errors of unhealthy, in the order of the services.
func (r *snapshotRun) cameUpUnhealthy() error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(r.unhealthy)) {
		errs = append(errs, r.unhealthy[name])
	}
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
