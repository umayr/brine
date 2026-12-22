package core

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Restore is a snapshot an up puts back for one service.
type Restore struct {
	SnapshotID string
	// SkipSafety leaves out the save of the data that is there now.
	SkipSafety bool
}

// RestoreRecorder keeps what is known of the data of restored services. From
// Restoring until Created or Abandoned the data is unknown.
type RestoreRecorder interface {
	// Unknown reports a service whose data is unknown already.
	Unknown(service string) (bool, error)
	// Restoring notes, before anything may touch the data, that a restore is
	// about to run on data last run with imageID, and returns the ID of the
	// run.
	Restoring(service, snapshotID, imageID string) (string, error)
	// Marked notes that the mark is on the engine. Until then nothing has been
	// touched, and a process that ends leaves the data known.
	Marked(service string) error
	// Restored notes that the command succeeded, before the service is created.
	Restored(service string) error
	// Created notes that the service was created on the restored data.
	Created(service string) error
	// Abandoned is a restore that provably changed nothing. known says the data
	// was not unknown before it.
	Abandoned(service, detail string, known bool) error
	// Failed is a restore that leaves the data unknown. stopped says that
	// nothing of it still runs.
	Failed(service string, state SnapshotState, detail string, stopped bool)
}

// restoreNeed is one restore a deployment has to run.
type restoreNeed struct {
	snapshotNeed
	restore    Restore
	unknown    bool // the data was unknown before this request
	dependents []*snapshotNeed
	halting    []string // the dependents this run went to stop
}

func (r *snapshotRun) at(point string) {
	if r.step != nil {
		r.step(point)
	}
}

// findRestores reads what each restore acts on. It runs before any change.
func (r *snapshotRun) findRestores(ctx context.Context, cfg *Config, selected map[string]*config.Service, names []string) error {
	r.restoring = map[string]*restoreNeed{}
	if len(names) == 0 {
		return nil
	}
	if r.notes == nil || r.recorder == nil {
		return errors.New("a restore needs somewhere to record it")
	}
	// container reads a service's own, when it has one.
	container := func(need *snapshotNeed, svc *config.Service) error {
		need.container = svc.EffectiveContainerName(r.stack, need.service)
		live, err := r.engine.InspectConfig(ctx, need.container)
		if errors.Is(err, orchestrator.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := orchestrator.CheckOwnership(need.container, r.stack, need.service, live); err != nil {
			return err
		}
		need.containerID, need.current = live.ID, live.ImageID
		status, err := r.engine.ServiceStatus(ctx, live.ID)
		if err != nil {
			return err
		}
		need.running = status != nil && status.State == "running"
		return nil
	}
	for _, name := range names {
		svc := selected[name]
		if svc == nil || svc.Snapshot == nil {
			return fmt.Errorf("service %q has nothing to restore", name)
		}
		need := &restoreNeed{snapshotNeed: snapshotNeed{service: name, spec: svc.Snapshot}, restore: r.restores[name]}
		if err := container(&need.snapshotNeed, svc); err != nil {
			return err
		}
		if need.containerID == "" {
			last, err := r.recorder.LastImage(name)
			if err != nil {
				return err
			}
			need.current = last
		}
		var err error
		if need.unknown, err = r.notes.Unknown(name); err != nil {
			return err
		}
		marker, err := orchestrator.SnapshotMarker(ctx, r.engine, r.stack, name)
		if err != nil {
			return err
		}
		need.unknown = need.unknown || marker[orchestrator.SnapshotOperationLabel] == string(SnapshotOperationRestore)
		if !need.unknown && !need.restore.SkipSafety && need.spec.WhileRunning() && !need.running {
			return &SnapshotError{Service: name, State: SnapshotFailed, Detail: "its current data is saved while running and it is not running; start it, or skip its snapshot"}
		}
		for _, other := range dependents(cfg.Services, name) {
			d := &snapshotNeed{service: other, spec: &config.Snapshot{}}
			if err := container(d, cfg.Services[other]); err != nil {
				return err
			}
			if d.running {
				need.dependents = append(need.dependents, d)
			}
		}
		r.restoring[name] = need
	}
	return nil
}

// dependents are the services that depend on one, directly or through others.
func dependents(services map[string]*config.Service, name string) []string {
	found := map[string]bool{name: true}
	for again := true; again; {
		again = false
		for other, s := range services {
			if !found[other] && slices.ContainsFunc(s.DependsOn, func(d string) bool { return found[d] }) {
				found[other], again = true, true
			}
		}
	}
	delete(found, name)
	return slices.Sorted(maps.Keys(found))
}

// restore saves the current data, stops the service and what depends on it,
// removes its container and runs the restore once. The service is left without
// a container for the deployment to create.
func (r *snapshotRun) restore(ctx context.Context, name string) error {
	need := r.restoring[name]
	if err := r.clearEarlier(ctx, name, true); err != nil {
		return err
	}
	if !need.unknown && !need.restore.SkipSafety {
		if err := r.saveNeed(ctx, &need.snapshotNeed); err != nil {
			return err
		}
	}
	r.at("restore-saved")
	refuse := func(state SnapshotState, format string, args ...any) *SnapshotError {
		e := saveRefused(name, state, format, args...)
		e.Restore, e.Host = true, need.spec.Host
		return e
	}
	markers, ok := r.engine.(orchestrator.SnapshotMarkerEngine)
	jobs, isJobs := r.engine.(orchestrator.JobEngine)
	if !ok || !isJobs || need.spec.Host != "" && r.runner == nil {
		return refuse(SnapshotFailed, "nothing here can run it")
	}
	runID, err := r.notes.Restoring(name, need.restore.SnapshotID, need.current)
	if err != nil {
		return refuse(SnapshotFailed, "cannot record it: %v", err)
	}
	r.at("restore-noted")
	made := false // the mark, by this request
	// abandon is a restore that provably changed nothing: what was stopped for
	// it is started again.
	abandon := func(format string, args ...any) error {
		failure := refuse(SnapshotFailed, format, args...)
		if made && !need.unknown {
			if err := r.removeMarker(ctx, name); err != nil {
				r.keepDown(need)
				return errors.Join(failure, err)
			}
		}
		if need.unknown {
			r.keepDown(need)
		}
		if err := r.notes.Abandoned(name, failure.Detail, !need.unknown); err != nil {
			r.keepDown(need)
			return errors.Join(failure, err)
		}
		return failure
	}
	marker, err := orchestrator.SnapshotMarker(ctx, r.engine, r.stack, name)
	if err != nil {
		return abandon("%v", err)
	}
	if marker == nil {
		if err := markers.CreateSnapshotMarker(ctx, orchestrator.SnapshotContainerName(r.stack, name), map[string]string{
			orchestrator.JobStackLabel:          r.stack,
			orchestrator.JobNameLabel:           config.SnapshotWorkload(name),
			orchestrator.SnapshotOperationLabel: string(SnapshotOperationRestore),
			orchestrator.SnapshotRunLabel:       runID,
			orchestrator.SnapshotRequestLabel:   r.request,
			orchestrator.SnapshotHostLabel:      need.spec.Host,
		}); err != nil {
			return abandon("cannot create the mark: %v", err)
		}
		made = true
	}
	if err := r.notes.Marked(name); err != nil {
		return abandon("cannot record the mark: %v", err)
	}
	r.at("restore-marked")
	// Dependents first: they use what is about to be replaced.
	for _, d := range need.dependents {
		r.stopLater(d)
		need.halting = append(need.halting, d.service)
		if err := r.halt(ctx, d); err != nil {
			return abandon("cannot stop service %q, which depends on it: %v", d.service, err)
		}
	}
	if need.containerID != "" && need.running {
		r.stopLater(&need.snapshotNeed)
		if err := r.halt(ctx, &need.snapshotNeed); err != nil {
			return abandon("cannot stop the service: %v", err)
		}
	}
	r.at("restore-stopped")
	// remove takes the service's container away before the data is touched, so
	// that no restart policy starts it on half of it.
	remove := func() error {
		if need.containerID == "" {
			return nil
		}
		if err := r.engine.RemoveService(ctx, need.containerID); err != nil {
			return err
		}
		r.mu.Lock()
		delete(r.stopped, name)
		r.mu.Unlock()
		return nil
	}
	var failure error
	if need.spec.Host != "" {
		failure = r.restoreHost(ctx, need, runID, remove, abandon, refuse)
	} else {
		failure = r.restoreContainer(ctx, need, jobs, runID, remove, abandon, refuse)
	}
	if failure != nil {
		return failure
	}
	r.at("restore-ran")
	if err := r.notes.Restored(name); err != nil {
		r.keepDown(need)
		r.notes.Failed(name, SnapshotFailed, "cannot record that it succeeded", true)
		return refuse(SnapshotFailed, "cannot record that it succeeded: %v", err)
	}
	r.at("restore-restored")
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.restored == nil {
		r.restored = map[string]bool{}
	}
	r.restored[name] = true
	return nil
}

func (r *snapshotRun) stopLater(need *snapshotNeed) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped == nil {
		r.stopped = map[string]*snapshotNeed{}
	}
	r.stopped[need.service] = need
}

// keepDown forgets the service and its dependents, which are not to be started
// on data that is unknown.
func (r *snapshotRun) keepDown(need *restoreNeed) {
	r.keepStopped(need.service)
	for _, d := range need.dependents {
		r.keepStopped(d.service)
	}
}

// lost ends a restore that leaves the data unknown.
func (r *snapshotRun) lost(need *restoreNeed, failure *SnapshotError) error {
	r.keepDown(need)
	r.notes.Failed(need.service, failure.State, failure.Detail, !failure.Writing)
	return failure
}

type restoreRefusal = func(SnapshotState, string, ...any) *SnapshotError

func (r *snapshotRun) restoreContainer(ctx context.Context, need *restoreNeed, jobs orchestrator.JobEngine, runID string,
	remove func() error, abandon func(string, ...any) error, refuse restoreRefusal) error {
	name := need.service
	workload := config.SnapshotWorkload(name)
	mounts, secrets, err := jobStorage(ctx, workload, &config.Job{Mounts: need.spec.Mounts, Secrets: need.spec.Secrets,
		DeclaredVolumes: need.spec.DeclaredVolumes, BaseDir: need.spec.BaseDir})
	if err != nil {
		return abandon("%v", err)
	}
	env := []string{"DILL_SNAPSHOT_ID=" + need.restore.SnapshotID, "DILL_SNAPSHOT_OPERATION=restore",
		"DILL_SNAPSHOT_STACK=" + r.stack, "DILL_SNAPSHOT_SERVICE=" + name}
	for k, v := range need.spec.Environment {
		env = append(env, k+"="+v)
	}
	sort.Strings(env)
	created, err := jobs.CreateJob(ctx, orchestrator.JobSpec{Name: orchestrator.SnapshotContainerName(r.stack, name), Image: need.spec.Image,
		Command: need.spec.Restore, Env: env, User: need.spec.User, Network: r.stack, Stack: r.stack, Mounts: mounts, Secrets: secrets,
		Labels: map[string]string{
			orchestrator.JobStackLabel:        r.stack,
			orchestrator.JobNameLabel:         workload,
			orchestrator.JobStartedLabel:      time.Now().UTC().Format(time.RFC3339Nano),
			orchestrator.SnapshotRunLabel:     runID,
			orchestrator.SnapshotRequestLabel: r.request,
		}})
	if err != nil {
		return abandon("cannot create its container: %v", err)
	}
	discard := func() {
		cleanup, done := context.WithTimeout(context.WithoutCancel(ctx), snapshotStopTimeout)
		defer done()
		_ = jobs.RemoveJob(cleanup, created)
	}
	if err := remove(); err != nil {
		discard()
		return abandon("cannot remove the service's container: %v", err)
	}
	r.at("restore-removed")
	wait, cancel := r.within(ctx, need.spec)
	defer cancel()
	var result orchestrator.JobResult
	if err = wait.Err(); err == nil {
		if err = jobs.StartJob(wait, created); err == nil {
			result, err = jobs.WaitJob(wait, created)
		}
	}
	switch {
	case err == nil && result.Known && result.ExitCode == 0:
		discard()
		return nil
	case err == nil && result.Known:
		discard()
		return r.lost(need, refuse(SnapshotFailed, "the command exited %d", result.ExitCode))
	}
	failure := refuse(SnapshotUnknown, "how the command ended is not known")
	if errors.Is(wait.Err(), context.DeadlineExceeded) {
		failure = refuse(SnapshotFailed, "the command timed out")
	}
	// One that the engine says was never started changed nothing.
	check, done := context.WithTimeout(context.WithoutCancel(ctx), snapshotStopTimeout)
	defer done()
	if state, err := jobs.InspectJob(check, created); err == nil && state.Created && !state.Running && !state.Exited {
		discard()
		return abandon("the command never started")
	}
	if !r.stop(ctx, jobs, created) {
		failure.State, failure.Writing = SnapshotUnknown, true
		return r.lost(need, failure)
	}
	discard()
	return r.lost(need, failure)
}

// restoreHost has the host run the restore. Only the runner's own success is
// one: stopped says nothing of the data.
func (r *snapshotRun) restoreHost(ctx context.Context, need *restoreNeed, runID string,
	remove func() error, abandon func(string, ...any) error, refuse restoreRefusal) error {
	if err := remove(); err != nil {
		return abandon("cannot remove the service's container: %v", err)
	}
	r.at("restore-removed")
	command := need.spec.Host
	wait, cancel := r.within(ctx, need.spec)
	defer cancel()
	if wait.Err() != nil {
		return abandon("it was cancelled before host command %q ran", command)
	}
	state, err := r.runner.Run(wait, HostRun{ID: runID, SnapshotID: need.restore.SnapshotID, RequestID: r.request,
		Name: need.spec.Host, Stack: r.stack, Service: need.service, Operation: SnapshotOperationRestore})
	switch {
	case err == nil && state == HostSucceeded:
		return nil
	case err == nil && state == HostFailed:
		return r.lost(need, refuse(SnapshotFailed, "host command %q failed", command))
	case err == nil && state == HostStopped:
		return r.lost(need, refuse(SnapshotUnknown, "host command %q ended without a result", command))
	case err == nil && state == HostNotStarted:
		return abandon("host command %q never started", command)
	}
	failure := refuse(SnapshotUnknown, "how host command %q ended is not known", command)
	if errors.Is(wait.Err(), context.DeadlineExceeded) {
		failure = refuse(SnapshotFailed, "host command %q timed out", command)
	}
	last, stopped := StopHostRun(ctx, r.runner, runID)
	switch {
	case !stopped:
		failure.State, failure.Writing = SnapshotUnknown, true
	case last == HostNotStarted:
		return abandon("host command %q never started", command)
	case last == HostFailed:
		failure.State = SnapshotFailed
	}
	return r.lost(need, failure)
}

// created removes the mark of a restored service, once its container exists.
func (r *snapshotRun) created(ctx context.Context, name string) error {
	r.mu.Lock()
	restored := r.restored[name]
	delete(r.restored, name)
	r.mu.Unlock()
	if !restored {
		return nil
	}
	r.at("restore-created")
	if err := r.removeMarker(ctx, name); err != nil {
		return fmt.Errorf("service %q runs on the restored data, and its mark could not be removed; accept its data: %w", name, err)
	}
	r.at("restore-unmarked")
	if err := r.notes.Created(name); err != nil {
		return fmt.Errorf("service %q runs on the restored data, which could not be recorded; accept its data: %w", name, err)
	}
	return nil
}
