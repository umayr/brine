package host

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/umayr/dill/core"
	"github.com/umayr/dill/internal/config"
	"github.com/umayr/dill/internal/orchestrator"
)

// wrap gives the deployment an engine that records what it does. It embeds the
// concrete engine, so every optional interface the deployment looks for is
// still there.
func (a *applyRun) wrap(engine core.DeployEngine) core.DeployEngine {
	switch e := engine.(type) {
	case *orchestrator.DockerEngine:
		return &dockerRecorded{DockerEngine: e, a: a}
	case *orchestrator.PodmanEngine:
		return &podmanRecorded{PodmanEngine: e, a: a}
	}
	return engine
}

type dockerRecorded struct {
	*orchestrator.DockerEngine
	a *applyRun
}

type podmanRecorded struct {
	*orchestrator.PodmanEngine
	a *applyRun
}

func (e *dockerRecorded) PullImage(ctx context.Context, image string, w io.Writer) error {
	return e.a.pull(ctx, e.DockerEngine, image, w)
}
func (e *dockerRecorded) EnsureNetwork(ctx context.Context, name string) error {
	return e.a.ensure(ctx, Network, name, func() error { return e.DockerEngine.EnsureNetwork(ctx, name) })
}
func (e *dockerRecorded) EnsureVolume(ctx context.Context, name, stack string) error {
	return e.a.ensure(ctx, Volume, name, func() error { return e.DockerEngine.EnsureVolume(ctx, name, stack) })
}
func (e *dockerRecorded) StopService(ctx context.Context, id string) error {
	return e.a.step(ctx, e.DockerEngine, id, "stop", func() error { return e.DockerEngine.StopService(ctx, id) })
}
func (e *dockerRecorded) RemoveService(ctx context.Context, id string) error {
	return e.a.step(ctx, e.DockerEngine, id, "remove", func() error { return e.DockerEngine.RemoveService(ctx, id) })
}
func (e *dockerRecorded) StartExisting(ctx context.Context, id string) error {
	return e.a.step(ctx, e.DockerEngine, id, "start", func() error { return e.DockerEngine.StartExisting(ctx, id) })
}
func (e *dockerRecorded) StartService(ctx context.Context, name string, svc *config.Service, stack string) (string, error) {
	return e.a.create(ctx, e.DockerEngine, name, func() (string, error) { return e.DockerEngine.StartService(ctx, name, svc, stack) })
}
func (e *dockerRecorded) CreateJob(ctx context.Context, spec orchestrator.JobSpec) (string, error) {
	return e.a.createJob(spec, func() (string, error) { return e.DockerEngine.CreateJob(ctx, spec) })
}
func (e *dockerRecorded) WaitJob(ctx context.Context, id string) (orchestrator.JobResult, error) {
	return e.a.waitJob(id, func() (orchestrator.JobResult, error) { return e.DockerEngine.WaitJob(ctx, id) })
}

func (e *podmanRecorded) PullImage(ctx context.Context, image string, w io.Writer) error {
	return e.a.pull(ctx, e.PodmanEngine, image, w)
}
func (e *podmanRecorded) EnsureNetwork(ctx context.Context, name string) error {
	return e.a.ensure(ctx, Network, name, func() error { return e.PodmanEngine.EnsureNetwork(ctx, name) })
}
func (e *podmanRecorded) EnsureVolume(ctx context.Context, name, stack string) error {
	return e.a.ensure(ctx, Volume, name, func() error { return e.PodmanEngine.EnsureVolume(ctx, name, stack) })
}
func (e *podmanRecorded) StopService(ctx context.Context, id string) error {
	return e.a.step(ctx, e.PodmanEngine, id, "stop", func() error { return e.PodmanEngine.StopService(ctx, id) })
}
func (e *podmanRecorded) RemoveService(ctx context.Context, id string) error {
	return e.a.step(ctx, e.PodmanEngine, id, "remove", func() error { return e.PodmanEngine.RemoveService(ctx, id) })
}
func (e *podmanRecorded) StartExisting(ctx context.Context, id string) error {
	return e.a.step(ctx, e.PodmanEngine, id, "start", func() error { return e.PodmanEngine.StartExisting(ctx, id) })
}
func (e *podmanRecorded) StartService(ctx context.Context, name string, svc *config.Service, stack string) (string, error) {
	return e.a.create(ctx, e.PodmanEngine, name, func() (string, error) { return e.PodmanEngine.StartService(ctx, name, svc, stack) })
}
func (e *podmanRecorded) CreateJob(ctx context.Context, spec orchestrator.JobSpec) (string, error) {
	return e.a.createJob(spec, func() (string, error) { return e.PodmanEngine.CreateJob(ctx, spec) })
}
func (e *podmanRecorded) WaitJob(ctx context.Context, id string) (orchestrator.JobResult, error) {
	return e.a.waitJob(id, func() (orchestrator.JobResult, error) { return e.PodmanEngine.WaitJob(ctx, id) })
}

func (a *applyRun) pull(ctx context.Context, inner orchestrator.Engine, image string, w io.Writer) error {
	res := &Resource{Kind: Image, Name: image}
	a.out.emit(EventResourceStarted, res, VerbPull, "", "")
	err := inner.PullImage(ctx, image, w)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pulled == nil {
		a.pulled = map[string]error{}
	}
	a.pulled[image] = err
	it := a.byKey[key(Image, image)]
	if err != nil {
		if it != nil {
			a.fail(it, ReasonImageUnavailable, err)
		} else {
			a.out.emit(EventResourceFailed, res, VerbPull, ReasonImageUnavailable, a.text(err))
		}
		return err
	}
	if it != nil {
		a.done(it)
	} else {
		a.out.emit(EventResourceFinished, res, VerbPull, "", "")
	}
	return nil
}

func (a *applyRun) ensure(_ context.Context, kind ResourceKind, name string, do func() error) error {
	a.mu.Lock()
	it := a.byKey[key(kind, name)]
	a.begin(it)
	a.mu.Unlock()
	err := do()
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		a.fail(it, ReasonEngineError, err)
		return err
	}
	a.done(it)
	return nil
}

// step stops, removes or starts a container the review named. A container that
// took the name since is refused: Apply acts on the IDs it read, never on names.
func (a *applyRun) step(ctx context.Context, inner orchestrator.Engine, id, what string, do func() error) error {
	a.mu.Lock()
	name, known := a.known[id]
	it := a.byKey[key(Container, name)]
	a.mu.Unlock()
	if !known {
		err := fmt.Errorf("container %s is not one that was reviewed", shortID(id))
		a.mu.Lock()
		a.fail(nil, ReasonReviewChanged, err)
		a.mu.Unlock()
		return err
	}
	if what == "stop" && it != nil && it.res.Verb == VerbRecreate {
		if err := a.imageUnchanged(ctx, inner, it); err != nil {
			a.mu.Lock()
			a.fail(it, ReasonEngineError, err)
			a.mu.Unlock()
			return err
		}
	}
	a.mu.Lock()
	a.begin(it)
	a.mu.Unlock()
	err := do()
	if err != nil {
		a.mu.Lock()
		a.fail(it, ReasonEngineError, err)
		a.mu.Unlock()
	}
	return err
}

// imageUnchanged is checked just before the old container is stopped: the
// image its replacement will be created from must still be the one that was
// pulled and reviewed, or the old container stays running.
func (a *applyRun) imageUnchanged(ctx context.Context, inner orchestrator.Engine, it *item) error {
	service := a.ev.cfg.Services[it.res.Resource.Service]
	if service == nil {
		return nil
	}
	id, err := inner.LocalImageID(orchestrator.WithPlatform(ctx, service.Platform), service.Image)
	if err != nil {
		return err
	}
	a.mu.Lock()
	want := a.resolved[service.Image]
	a.mu.Unlock()
	if id != want {
		return fmt.Errorf("image %s changed during the deployment; %s keeps running", service.Image, it.res.Resource.Name)
	}
	return nil
}

// create creates and starts the container of a service.
func (a *applyRun) create(ctx context.Context, inner orchestrator.Engine, service string, do func() (string, error)) (string, error) {
	a.mu.Lock()
	it := a.byService[service]
	a.begin(it)
	a.mu.Unlock()
	id, err := do()
	var imageID string
	if id != "" {
		// The image ID is what the container runs, whatever the tag does later.
		inspectCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		if live, ierr := inner.InspectConfig(inspectCtx, id); ierr == nil {
			imageID = live.ImageID
		}
		cancel()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if id != "" && it != nil {
		a.known[id] = it.res.Resource.Name
		it.res.ContainerID, it.res.ImageID = id, imageID
	}
	if err != nil {
		a.fail(it, ReasonEngineError, err)
	}
	return id, err
}

func (a *applyRun) createJob(spec orchestrator.JobSpec, do func() (string, error)) (string, error) {
	a.mu.Lock()
	it := a.byKey[key(JobRun, spec.Labels[orchestrator.JobNameLabel])]
	a.begin(it)
	a.mu.Unlock()
	id, err := do()
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		a.jobFailed = true
		a.fail(it, ReasonJobFailed, err)
		return id, err
	}
	a.jobIDs[id] = spec.Labels[orchestrator.JobNameLabel]
	return id, nil
}

func (a *applyRun) waitJob(id string, do func() (orchestrator.JobResult, error)) (orchestrator.JobResult, error) {
	result, err := do()
	a.mu.Lock()
	defer a.mu.Unlock()
	it := a.byKey[key(JobRun, a.jobIDs[id])]
	switch {
	case err != nil || !result.Known:
		// What the job did is not known. The deployment fails with it.
		a.jobFailed = true
		if it != nil {
			a.fail(it, ReasonJobFailed, fmt.Errorf("the result of job %s is not known", it.res.Resource.Name))
		}
	case result.ExitCode != 0:
		a.jobFailed = true
		if it != nil {
			a.fail(it, ReasonJobFailed, fmt.Errorf("job %s exited with %d", it.res.Resource.Name, result.ExitCode))
		}
	default:
		a.done(it)
	}
	return result, err
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
