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

	"github.com/umayr/dill/internal/config"
	"github.com/umayr/dill/internal/dag"
	"github.com/umayr/dill/internal/orchestrator"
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
	// Writing means the snapshot's container could not be confirmed stopped,
	// so the service was left stopped.
	Writing bool
}

func (e *SnapshotError) Error() string {
	out := fmt.Sprintf("service %q was not replaced: saving its data %s: %s", e.Service, e.State, e.Detail)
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
	// Saved records how it ended.
	Saved(service, id string, state SnapshotState, detail string) error
	// NotNeeded notes a service whose image turned out not to change.
	NotNeeded(service string)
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
	recorder SnapshotRecorder
	needs    map[string]*snapshotNeed

	mu      sync.Mutex
	stopped map[string]*snapshotNeed // services stopped for their save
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
		workload := config.SnapshotWorkload(name)
		probeCtx := ctx
		if files, ok := config.SecretFilesFrom(ctx); ok {
			probeCtx = config.WithSecretFiles(ctx, files.ForJob(workload))
		}
		if err := r.engine.ProbeService(probeCtx, workload, selected[name].Snapshot.Workload(), r.stack); err != nil {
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

// save runs one service's save. The service stays stopped after a successful
// one, for its replacement; restart puts back what was not replaced.
func (r *snapshotRun) save(ctx context.Context, name string) error {
	need := r.needs[name]
	if need == nil {
		return nil
	}
	refuse := func(state SnapshotState, format string, args ...any) *SnapshotError {
		return &SnapshotError{Service: name, State: state, Detail: fmt.Sprintf(format, args...)}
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
	// What an earlier run left behind must not still be writing.
	switch left, err := jobs.InspectJob(ctx, container); {
	case errors.Is(err, orchestrator.ErrNotFound):
	case err != nil:
		return refuse(SnapshotFailed, "cannot look for an earlier snapshot container: %v", err)
	case left.Labels[orchestrator.JobStackLabel] != r.stack || left.Labels[orchestrator.JobNameLabel] != workload:
		return refuse(SnapshotFailed, "container %s is not this snapshot's", container)
	default:
		if left.Running && !r.stop(ctx, jobs, left.ID) {
			e := refuse(SnapshotFailed, "an earlier snapshot container is still running: %s", container)
			e.Writing = true
			return e
		}
		if err := jobs.RemoveJob(ctx, left.ID); err != nil {
			return refuse(SnapshotFailed, "cannot remove the earlier snapshot container %s: %v", container, err)
		}
	}
	id, err := r.recorder.Saving(name, need.current)
	if err != nil {
		return refuse(SnapshotFailed, "cannot record the save: %v", err)
	}
	record := func(failure *SnapshotError) error {
		state, detail := SnapshotSaved, ""
		if failure != nil {
			state, detail = failure.State, failure.Detail
		}
		if err := r.recorder.Saved(name, id, state, detail); err != nil && failure == nil {
			return refuse(SnapshotFailed, "cannot record the save: %v", err)
		}
		if failure != nil {
			return failure
		}
		return nil
	}
	if !need.spec.WhileRunning() && need.running {
		r.mu.Lock()
		if r.stopped == nil {
			r.stopped = map[string]*snapshotNeed{}
		}
		// Before the stop: one whose answer is lost is put back too.
		r.stopped[name] = need
		r.mu.Unlock()
		if err := r.engine.StopService(ctx, need.containerID); err != nil {
			return record(refuse(SnapshotFailed, "cannot stop the service: %v", err))
		}
	}
	env := []string{"DILL_SNAPSHOT_ID=" + id, "DILL_SNAPSHOT_OPERATION=save", "DILL_SNAPSHOT_STACK=" + r.stack, "DILL_SNAPSHOT_SERVICE=" + name}
	for k, v := range need.spec.Environment {
		env = append(env, k+"="+v)
	}
	sort.Strings(env)
	created, err := jobs.CreateJob(ctx, orchestrator.JobSpec{Name: container, Image: need.spec.Image, Command: need.spec.Save, Env: env,
		User: need.spec.User, Network: r.stack, Stack: r.stack, Mounts: mounts, Secrets: secrets, Labels: map[string]string{
			orchestrator.JobStackLabel:   r.stack,
			orchestrator.JobNameLabel:    workload,
			orchestrator.JobStartedLabel: time.Now().UTC().Format(time.RFC3339Nano),
		}})
	if err != nil {
		return record(refuse(SnapshotFailed, "cannot create the snapshot container: %v", err))
	}
	wait := ctx
	if need.spec.Timeout != nil {
		var cancel context.CancelFunc
		wait, cancel = context.WithTimeout(ctx, time.Duration(*need.spec.Timeout)*time.Second)
		defer cancel()
	}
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
			// Not to be started again while it may be written to.
			r.mu.Lock()
			delete(r.stopped, name)
			r.mu.Unlock()
			return record(failure)
		}
	}
	err = record(failure)
	// The record is what stays; a container that cannot be removed now is
	// removed before the next save.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotStopTimeout)
	defer cancel()
	_ = jobs.RemoveJob(cleanup, created)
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
	var errs []error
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
		if status, err := r.engine.ServiceStatus(ctx, id); err == nil && status != nil && status.State == "running" {
			continue
		}
		if err := r.engine.StartExisting(ctx, id); err != nil {
			errs = append(errs, fmt.Errorf("service %q was stopped for its save and could not be started again: %w", name, err))
		}
	}
	return errors.Join(errs...)
}
