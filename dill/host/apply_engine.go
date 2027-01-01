package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// recorded is the engine a deployment acts through: it records what it does.
type recorded struct {
	orchestrator.Engine
	a *applyRun
}

func (a *applyRun) wrap(engine core.DeployEngine) core.DeployEngine { return recorded{engine, a} }

func (e recorded) PullImage(ctx context.Context, image string, o orchestrator.PullOptions, w io.Writer) error {
	return e.a.pull(ctx, e.Engine, image, o, w)
}
func (e recorded) EnsureNetwork(ctx context.Context, name string) error {
	return e.a.ensure(ctx, Network, name, func(c context.Context) error { return e.Engine.EnsureNetwork(c, name) })
}

// EnsureAddressedNetworks makes one network at a time, so that each is recorded.
func (e recorded) EnsureAddressedNetworks(ctx context.Context, stack string, nets []config.ResolvedNetwork) error {
	for i, n := range nets {
		if err := e.a.ensure(ctx, Network, n.EngineName, func(c context.Context) error {
			return e.Engine.EnsureAddressedNetworks(c, stack, nets[i:i+1])
		}); err != nil {
			return err
		}
	}
	return nil
}

// notingRange puts on a network's result that Dill picked its range, and why.
// A network is made by its own step or with the first container that joins it,
// so this is for every call of an Apply.
func (a *applyRun) notingRange(ctx context.Context) context.Context {
	return orchestrator.ReportNetworkRanges(ctx, func(network, note string) {
		a.with(func() {
			if it := a.byKey[key(Network, network)]; it != nil {
				it.res.Detail = note
			}
		})
	})
}

func (e recorded) EnsureVolume(ctx context.Context, name, stack string) error {
	return e.a.ensure(ctx, Volume, name, func(c context.Context) error { return e.Engine.EnsureVolume(c, name, stack) })
}
func (e recorded) StopService(ctx context.Context, id string) error {
	return e.a.step(ctx, e.Engine, id, "stop", func(c context.Context) error { return e.Engine.StopService(c, id) })
}
func (e recorded) RemoveService(ctx context.Context, id string) error {
	return e.a.step(ctx, e.Engine, id, "remove", func(c context.Context) error { return e.Engine.RemoveService(c, id) })
}
func (e recorded) RenameContainer(ctx context.Context, id, name string) error {
	what := "rename"
	if _, _, aside := orchestrator.ParsePreviousName(name); !aside && !orchestrator.IsTakenName(name) {
		what = "put back"
	}
	return e.a.step(ctx, e.Engine, id, what, func(c context.Context) error { return e.Engine.RenameContainer(c, id, name) })
}
func (e recorded) SetRestartPolicy(ctx context.Context, id, policy string, retries int) error {
	return e.a.step(ctx, e.Engine, id, "restart policy", func(c context.Context) error { return e.Engine.SetRestartPolicy(c, id, policy, retries) })
}
func (e recorded) StopWithin(ctx context.Context, id string, limit time.Duration) error {
	return e.a.step(ctx, e.Engine, id, "stop", func(c context.Context) error { return e.Engine.StopWithin(c, id, limit) })
}
func (e recorded) StartExisting(ctx context.Context, id string) error {
	return e.a.step(ctx, e.Engine, id, "start", func(c context.Context) error { return e.Engine.StartExisting(c, id) })
}
func (e recorded) StartService(ctx context.Context, name string, svc *config.Service, stack string, o orchestrator.StartOptions) (string, error) {
	return e.a.create(ctx, e.Engine, name, svc, stack, o)
}
func (e recorded) CreateJob(ctx context.Context, spec orchestrator.JobSpec) (string, error) {
	return e.a.createJob(ctx, e.Engine, spec, func(c context.Context) (string, error) { return e.Engine.CreateJob(c, spec) })
}
func (e recorded) StartJob(ctx context.Context, id string) error {
	return e.a.startJob(ctx, id, func(c context.Context) error { return e.Engine.StartJob(c, id) })
}
func (e recorded) WaitJob(ctx context.Context, id string) (orchestrator.JobResult, error) {
	return e.a.waitJob(ctx, e.Engine, id, func() (orchestrator.JobResult, error) { return e.Engine.WaitJob(ctx, id) })
}
func (e recorded) IsReady(ctx context.Context, name string, health bool) (bool, error) {
	ready, err := retried(e.a, ctx, func() (bool, error) { return e.Engine.IsReady(ctx, name, health) })
	e.a.waited(ctx, e.Engine, name, health, ready, err)
	return ready, err
}
func (e recorded) ServiceStatus(ctx context.Context, name string) (*orchestrator.ContainerStatus, error) {
	return retried(e.a, ctx, func() (*orchestrator.ContainerStatus, error) { return e.Engine.ServiceStatus(ctx, name) })
}
func (e recorded) InspectConfig(ctx context.Context, name string) (*orchestrator.LiveConfig, error) {
	live, err := retried(e.a, ctx, func() (*orchestrator.LiveConfig, error) { return e.Engine.InspectConfig(ctx, name) })
	if err == nil {
		e.a.needed(name, live)
	}
	return live, err
}

func (a *applyRun) pull(ctx context.Context, inner orchestrator.Engine, image string, o orchestrator.PullOptions, w io.Writer) error {
	res := &Resource{Kind: Image, Name: image}
	a.with(func() { a.did.enter(StepPulling, *res) })
	a.out.emit(EventResourceStarted, res, VerbPull, "", "")
	began := time.Now()
	err := a.signedPull(ctx, image, func(image string, login *orchestrator.Login) error {
		o.Login = login
		return inner.PullImage(ctx, image, o, w)
	})
	a.with(func() {
		// As the deployment's time limit does not count a pull, neither does
		// the time in which its reads are repeated.
		if a.started {
			a.readUntil = a.readUntil.Add(time.Since(began))
		}
		if a.pulled == nil {
			a.pulled = map[string]error{}
		}
		a.pulled[image] = err
		if err == nil {
			a.did.leave(*res, StepDone, "")
		} else {
			a.did.leave(Resource{}, StepDone, "") // it is not a check that failed
			a.did.leave(*res, StepFailed, ReasonImageUnavailable)
		}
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

// Deadlines of the changes to the engine. A change is made on a context that
// the caller's cancellation does not reach, so that one that started is seen
// through; this bounds it. A stop gets the container's own grace period (the
// longer of the old container's and the new recipe's, ten seconds if neither
// is set) and two minutes more; every other change gets two minutes.
const (
	changeDeadline   = 2 * time.Minute
	defaultStopGrace = 10 * time.Second
)

// readRetryInterval is a variable so that tests need not sit through it.
var readRetryInterval = time.Second

// detached is the context of one change.
func detached(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), d)
}

func (a *applyRun) ensure(ctx context.Context, kind ResourceKind, name string, do func(context.Context) error) error {
	// After a cancel no change is started. One that started is seen through.
	if err := ctx.Err(); err != nil {
		return err
	}
	var it *item
	var started error
	a.with(func() {
		it = a.byKey[key(kind, name)]
		started = a.start(it)
	})
	if started != nil {
		return started
	}
	c, cancel := detached(ctx, changeDeadline)
	defer cancel()
	err := do(c)
	a.with(func() {
		switch {
		case err == nil:
			a.done(it)
		case answered(err):
			a.fail(it, ReasonEngineError, err)
		default:
			a.unsure(it, ReasonEngineUnavailable, err)
		}
	})
	return err
}

// stopDeadline is the deadline of stopping the container of an item.
func (a *applyRun) stopDeadline(it *item) time.Duration {
	grace := defaultStopGrace
	if it == nil {
		return grace + changeDeadline
	}
	if a.ev.cfg == nil {
		// Found by its labels: only the container says.
	} else if service := a.ev.cfg.Services[it.res.Resource.Service]; service != nil && service.StopGracePeriod != nil {
		grace = max(grace, time.Duration(*service.StopGracePeriod)*time.Second)
	}
	grace = max(grace, it.grace)
	for _, live := range a.live {
		if live.Name == it.res.Resource.Name && live.Live != nil && live.Live.StopTimeout != nil {
			grace = max(grace, time.Duration(*live.Live.StopTimeout)*time.Second)
		}
	}
	return grace + changeDeadline
}

// step stops, renames, removes or starts a container the review named. A container that
// took the name since is refused: Apply acts on the IDs it read, never on names.
func (a *applyRun) step(ctx context.Context, inner orchestrator.Engine, id, what string, do func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var job bool
	a.with(func() {
		if _, job = a.jobIDs[id]; job && what == "stop" {
			if a.stoppedIDs == nil {
				a.stoppedIDs = map[string]bool{}
			}
			a.stoppedIDs[id] = true
		}
	})
	if job && what == "stop" {
		// A job of this request that is out of time, or a check that is not
		// waited for any more. What became of it is told by what asked.
		c, cancel := detached(ctx, changeDeadline)
		defer cancel()
		err := do(c)
		a.lastWords(ctx, inner, id, ReasonTimeout)
		return err
	}
	var (
		known bool
		it    *item
		mine  bool
		limit time.Duration
	)
	a.with(func() {
		_, known = a.known[id]
		it = a.itemOf(id)
		mine = a.created[id]
		limit = changeDeadline
		if what == "stop" {
			limit = a.stopDeadline(it)
		}
	})
	if !known {
		err := fmt.Errorf("container %s is not one that was reviewed", shortID(id))
		a.with(func() { a.fail(nil, ReasonReviewChanged, err) })
		return err
	}
	if what == "stop" && it != nil && it.res.Verb == VerbRecreate && !mine {
		if err := a.imageUnchanged(ctx, inner, it); err != nil {
			a.with(func() {
				a.reason = ReasonReviewChanged
				a.fail(it, ReasonReviewChanged, err)
			})
			return err
		}
	}
	undo := undoing(it, what, mine)
	if undo != "" {
		a.overdue(ctx, inner, id)
	}
	var started error
	a.with(func() {
		if started = a.start(it); started == nil && undo != "" && a.did.enter(undo, it.res.Resource) && undo == StepReturning {
			a.out.emit(EventResourceStarted, a.resource(it), VerbRestore, "", "")
		}
	})
	if started != nil {
		return started
	}
	c, cancel := detached(ctx, limit)
	defer cancel()
	err := do(c)
	var seen string
	var lookErr error
	if err != nil && answered(err) {
		// An error is not proof of what is there now.
		seen, lookErr = a.look(inner, id)
	}
	a.with(func() {
		if err == nil && it != nil {
			// The rest end with more than one change.
			switch now := a.did.in(it.res.Resource); {
			case what == "remove" && now == StepRemoving, what == "stop" && now == StepStopping, what == "start" && (now == StepStarting || now == StepRestarting):
				a.did.leave(it.res.Resource, StepDone, "")
			}
		}
		switch {
		case err == nil && what == "remove" && it != nil:
			a.removed(it, id, mine)
		case err == nil && what == "start" && it != nil:
			it.started = true
		case err == nil:
		case !answered(err) || lookErr != nil || mine && what == "remove":
			// No answer, an answer that cannot be checked, or the cleanup of a
			// failed deployment that did not work: what is there is not known.
			if seen != "" {
				err = fmt.Errorf("%w (the container is %s)", err, seen)
			}
			a.unsure(it, ReasonEngineUnavailable, err)
		default:
			a.fail(it, ReasonEngineError, fmt.Errorf("%w (the container is %s)", err, seen))
		}
	})
	return err
}

// look says what the engine has under an ID after a change failed. An error
// is one that does not say: the container being gone is an answer.
func (a *applyRun) look(inner orchestrator.Engine, id string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := inner.InspectConfig(ctx, id); errors.Is(err, orchestrator.ErrNotFound) {
		return "gone", nil
	} else if err != nil {
		return "", err
	}
	status, err := inner.ServiceStatus(ctx, id)
	if err != nil || status == nil {
		return "", errors.Join(err, errors.New("no status"))
	}
	return status.State, nil
}

// removed notes that a container is gone. One this run created was removed to
// roll back, so the service has nothing now. One that was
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
	var id string
	if err := a.bounded(ctx, func(ctx context.Context) (err error) {
		id, err = inner.LocalImageID(ctx, service.ImageRef(), service.Platform)
		return err
	}); err != nil {
		return err
	}
	var want string
	a.with(func() { want = a.resolved[imageKey(service.ImageRef(), service.Platform)] })
	if id != want {
		return fmt.Errorf("image %s changed during the deployment; %s keeps running", service.Image, it.res.Resource.Name)
	}
	return nil
}

// errImageChanged fails the start of a container created from an image that is
// not the reviewed one.
var errImageChanged = errors.New("the image changed during the deployment")

// create creates and starts the container of a service.
func (a *applyRun) create(ctx context.Context, inner orchestrator.Engine, service string, svc *config.Service, stack string, o orchestrator.StartOptions) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var it *item
	var started error
	a.with(func() {
		it = a.byService[service]
		started = a.start(it)
	})
	if started != nil {
		return "", started
	}
	// The image the container is created from must be the reviewed one before
	// anything runs. The check is made between the create and the start.
	o.BeforeStart = func(c context.Context, id string) error {
		live, err := retried(a, c, func() (*orchestrator.LiveConfig, error) { return inner.InspectConfig(c, id) })
		if err != nil {
			return err
		}
		var want string
		a.with(func() { want = a.resolved[imageKey(svc.ImageRef(), svc.Platform)] })
		if live.ImageID != want {
			return fmt.Errorf("%w: the tag of %s moved, and nothing was started", errImageChanged, svc.Image)
		}
		return nil
	}
	c, cancel := detached(ctx, changeDeadline)
	defer cancel()
	id, err := inner.StartService(c, service, svc, stack, o)
	var imageID string
	var inspectErr error
	if id != "" {
		// The image ID is what the container runs, whatever the tag does later.
		inspectCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		var live *orchestrator.LiveConfig
		live, inspectErr = retried(a, inspectCtx, func() (*orchestrator.LiveConfig, error) { return inner.InspectConfig(inspectCtx, id) })
		if inspectErr == nil {
			imageID = live.ImageID
		}
		cancel()
	}
	var seen string
	var lookErr error
	var left string
	if err != nil && id == "" && answered(err) {
		// A failed create can leave a container: say what is under the name.
		seen, lookErr = a.look(inner, it.nameOr(service))
		if a.ev != nil && slices.ContainsFunc(a.ev.made, func(m core.Made) bool { return m.Service == service }) {
			// It goes before the old ones start again.
			lookCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			left, _ = orchestrator.OwnedID(lookCtx, inner, it.nameOr(service), a.stack, service)
			cancel()
		}
	}
	a.with(func() {
		if left != "" && it != nil {
			a.known[left], a.created[left] = it.res.Resource.Name, true
		}
		if id != "" && it != nil {
			a.known[id] = it.res.Resource.Name
			a.created[id] = true
			it.res.ContainerID, it.res.ImageID, it.started = id, imageID, true
			if err == nil {
				a.did.leave(it.res.Resource, StepDone, "")
			}
		}
		switch {
		case err != nil && errors.Is(err, errImageChanged):
			a.reason = ReasonReviewChanged
			a.fail(it, ReasonReviewChanged, err)
		case err != nil && answered(err) && lookErr == nil:
			a.fail(it, ReasonEngineError, fmt.Errorf("%w (a container named %s is %s)", err, it.nameOr(service), seen))
		case err != nil:
			a.unsure(it, ReasonEngineUnavailable, err)
		case id != "" && it != nil && (inspectErr != nil || imageID == ""):
			// What the container runs is not known, so neither is the outcome.
			a.unsure(it, ReasonEngineError, errors.New("the image of the new container could not be read"))
		}
	})
	return id, err
}

func (it *item) nameOr(service string) string {
	if it != nil {
		return it.res.Resource.Name
	}
	return service
}

func (a *applyRun) createJob(ctx context.Context, inner orchestrator.JobEngine, spec orchestrator.JobSpec, do func(context.Context) (string, error)) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	name := spec.Labels[orchestrator.JobNameLabel]
	var it *item
	var started error
	a.with(func() {
		it = a.byKey[key(JobRun, name)]
		started = a.start(it)
	})
	if started != nil {
		return "", started
	}
	c, cancel := detached(ctx, changeDeadline)
	defer cancel()
	id, err := do(c)
	// From the container, not the reference, which can move. One that cannot be
	// read leaves the result without it and the job as it is.
	var image string
	if err == nil {
		read, done := context.WithTimeout(context.WithoutCancel(ctx), imageReadDeadline)
		defer done()
		if state, readErr := inner.InspectJob(read, id); readErr == nil {
			image = state.ImageID
		}
	}
	a.with(func() {
		if it != nil {
			it.res.ImageID, it.res.ContainerID = image, "" // of the last attempt
			if err == nil {
				it.res.ContainerID = id
			}
		}
		if err != nil {
			// A create the engine failed may still have left the container.
			a.unsure(it, ReasonJobFailed, err)
			return
		}
		a.jobIDs[id] = name
		if spec.Check {
			if a.checkIDs == nil {
				a.checkIDs = map[string]bool{}
			}
			a.checkIDs[id] = true
		}
	})
	return id, err
}

const imageReadDeadline = 30 * time.Second

// startJob starts a job container. It is a change like any other: not begun
// after a cancel, seen through once begun, and with no answer unknown.
func (a *applyRun) startJob(ctx context.Context, id string, do func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c, cancel := detached(ctx, changeDeadline)
	defer cancel()
	err := do(c)
	if err != nil {
		a.with(func() {
			if a.checkIDs[id] {
				return // told by checked
			}
			// core itself calls a failed start "outcome unknown".
			a.unsure(a.byKey[key(JobRun, a.jobIDs[id])], ReasonEngineUnavailable, fmt.Errorf("start job: %w", err))
		})
	}
	return err
}

func (a *applyRun) waitJob(ctx context.Context, inner orchestrator.Engine, id string, do func() (orchestrator.JobResult, error)) (orchestrator.JobResult, error) {
	// A one-shot service is waited for like a job.
	var res Resource
	var check bool
	a.with(func() {
		check = a.checkIDs[id]
		if it := a.byKey[key(JobRun, a.jobIDs[id])]; it != nil {
			res = it.res.Resource
		} else if it := a.byKey[key(Container, a.known[id])]; it != nil {
			res = it.res.Resource
			a.did.enter(StepJob, res)
		}
	})
	result, err := retried(a, ctx, func() (orchestrator.JobResult, error) { return do() })
	if err == nil && result.Known && result.ExitCode != 0 {
		a.lastWords(ctx, inner, id, ReasonExited)
	}
	if check {
		return result, err // told by checked
	}
	// A cancel stops the wait and leaves the job alone. The step is not unknown
	// if the engine says what the container is: that is what is reported.
	var seen string
	var cancelled bool
	if err != nil && ctx.Err() != nil {
		var lerr error
		if seen, lerr = a.look(inner, id); lerr == nil {
			cancelled = true
		}
	}
	a.with(func() {
		it := a.byKey[key(JobRun, a.jobIDs[id])]
		if it == nil && res.Name != "" {
			how := StepDone
			if cancelled {
				how = StepCancelled
			} else if err != nil || !result.Known {
				how = StepUnknown
			} else if result.ExitCode != 0 {
				how = StepFailed
			}
			a.did.leave(res, how, "")
		}
		switch {
		case cancelled:
			if it != nil {
				it.started, it.seen = true, seen
			}
		case err != nil || !result.Known:
			// What the job did is not known, and neither is the outcome.
			name := id
			if it != nil {
				name = it.res.Resource.Name
			}
			a.unsure(it, ReasonJobFailed, fmt.Errorf("the result of job %s is not known", name))
		case a.hooking && (result.ExitCode != 0 || a.stoppedIDs[id]):
			// What it means for the request is for the hook to say.
			if it != nil {
				a.ended(it, ResourceFailed, ReasonJobFailed, fmt.Errorf("job %s did not succeed: exit %d", it.res.Resource.Name, result.ExitCode))
			}
		case a.stoppedIDs[id] && result.ExitCode == 0:
			// It did not end by itself, so it did not do its work.
			a.jobFailed = true
			if it != nil {
				a.fail(it, ReasonJobFailed, fmt.Errorf("job %s was stopped", it.res.Resource.Name))
			}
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
