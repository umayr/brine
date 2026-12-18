package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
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
	// Not an engine Apply knows: nothing would be recorded and no ID checked.
	a.wrapErr = &Error{Reason: ReasonInternal}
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
	a.with(func() {
		if a.pulled == nil {
			a.pulled = map[string]error{}
		}
		a.pulled[image] = err
		it := a.byKey[key(Image, image)]
		switch {
		case err != nil && it != nil:
			a.fail(it, ReasonImageUnavailable, err)
		case err != nil:
			a.out.emit(EventResourceFailed, res, VerbPull, ReasonImageUnavailable, a.text(err))
		case it != nil:
			a.done(it)
		default:
			a.out.emit(EventResourceFinished, res, VerbPull, "", "")
		}
	})
	return err
}

func (a *applyRun) ensure(_ context.Context, kind ResourceKind, name string, do func() error) error {
	var it *item
	a.with(func() {
		it = a.byKey[key(kind, name)]
		a.begin(it)
	})
	err := do()
	a.with(func() {
		if err != nil {
			a.fail(it, ReasonEngineError, err)
			return
		}
		a.done(it)
	})
	return err
}

// step stops, removes or starts a container the review named. A container that
// took the name since is refused: Apply acts on the IDs it read, never on names.
func (a *applyRun) step(ctx context.Context, inner orchestrator.Engine, id, what string, do func() error) error {
	var (
		name  string
		known bool
		it    *item
		mine  bool
	)
	a.with(func() {
		name, known = a.known[id]
		it = a.byKey[key(Container, name)]
		mine = a.created[id]
	})
	if !known {
		err := fmt.Errorf("container %s is not one that was reviewed", shortID(id))
		a.with(func() { a.fail(nil, ReasonReviewChanged, err) })
		return err
	}
	if what == "stop" && it != nil && it.res.Verb == VerbRecreate && !mine {
		if err := a.imageUnchanged(ctx, inner, it); err != nil {
			a.with(func() { a.fail(it, ReasonEngineError, err) })
			return err
		}
	}
	a.with(func() { a.begin(it) })
	err := do()
	a.with(func() {
		switch {
		case err != nil:
			a.fail(it, ReasonEngineError, err)
		case what == "remove" && it != nil:
			a.removed(it, id, mine)
		}
	})
	return err
}

// removed notes that a container is gone. One this run created was removed
// because the deployment failed, so the service has nothing now. One that was
// there before is replaced, so the result must not name it any more. a.mu is
// held.
func (a *applyRun) removed(it *item, id string, created bool) {
	delete(a.known, id)
	delete(a.created, id)
	if it.res.ContainerID != id {
		return
	}
	// The image a created container ran stays in the result.
	it.res.ContainerID = ""
	if !created {
		it.res.ImageID = ""
		return
	}
	const text = "removed after the deployment failed"
	it.res.Detail = strings.TrimPrefix(it.res.Detail+"; "+text, "; ")
	if it.res.State != ResourceUnknown {
		it.res.State = ResourceFailed
	}
	if it.res.Reason == "" {
		it.res.Reason = ReasonEngineError
	}
	a.out.emit(EventResourceFailed, a.resource(it), it.res.Verb, it.res.Reason, it.res.Detail)
	a.save()
}

// imageKey names an image as one service asks for it: the platform picks the
// image.
func imageKey(image, platform string) string { return image + "\x00" + platform }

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
	var want string
	a.with(func() { want = a.resolved[imageKey(service.Image, service.Platform)] })
	if id != want {
		return fmt.Errorf("image %s changed during the deployment; %s keeps running", service.Image, it.res.Resource.Name)
	}
	return nil
}

// create creates and starts the container of a service.
func (a *applyRun) create(ctx context.Context, inner orchestrator.Engine, service string, do func() (string, error)) (string, error) {
	var it *item
	a.with(func() {
		it = a.byService[service]
		a.begin(it)
	})
	id, err := do()
	var imageID string
	var inspectErr error
	if id != "" {
		// The image ID is what the container runs, whatever the tag does later.
		inspectCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		var live *orchestrator.LiveConfig
		if live, inspectErr = inner.InspectConfig(inspectCtx, id); inspectErr == nil {
			imageID = live.ImageID
		}
		cancel()
	}
	a.with(func() {
		if id != "" && it != nil {
			a.known[id] = it.res.Resource.Name
			a.created[id] = true
			it.res.ContainerID, it.res.ImageID = id, imageID
		}
		if err != nil {
			a.fail(it, ReasonEngineError, err)
			return
		}
		if id == "" || it == nil {
			return
		}
		svc := a.ev.cfg.Services[service]
		switch {
		case inspectErr != nil || imageID == "":
			// What the container runs is not known, so neither is the outcome.
			a.unsure(it, ReasonEngineError, errors.New("the image of the new container could not be read"))
		case svc != nil && imageID != a.resolved[imageKey(svc.Image, svc.Platform)]:
			err = fmt.Errorf("the new container runs an image that was not reviewed; the tag of %s changed during the deployment", svc.Image)
			a.reason = ReasonReviewChanged
			a.fail(it, ReasonReviewChanged, err)
		}
	})
	return id, err
}

func (a *applyRun) createJob(spec orchestrator.JobSpec, do func() (string, error)) (string, error) {
	name := spec.Labels[orchestrator.JobNameLabel]
	var it *item
	a.with(func() {
		it = a.byKey[key(JobRun, name)]
		a.begin(it)
	})
	id, err := do()
	a.with(func() {
		if err != nil {
			// A create the engine failed may still have left the container.
			a.unsure(it, ReasonJobFailed, err)
			return
		}
		a.jobIDs[id] = name
	})
	return id, err
}

func (a *applyRun) waitJob(id string, do func() (orchestrator.JobResult, error)) (orchestrator.JobResult, error) {
	result, err := do()
	a.with(func() {
		it := a.byKey[key(JobRun, a.jobIDs[id])]
		switch {
		case err != nil || !result.Known:
			// What the job did is not known, and neither is the outcome.
			name := id
			if it != nil {
				name = it.res.Resource.Name
			}
			a.unsure(it, ReasonJobFailed, fmt.Errorf("the result of job %s is not known", name))
		case result.ExitCode != 0:
			a.jobFailed = true
			if it != nil {
				a.fail(it, ReasonJobFailed, fmt.Errorf("job %s exited with %d", it.res.Resource.Name, result.ExitCode))
			}
		default:
			a.done(it)
		}
	})
	return result, err
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
