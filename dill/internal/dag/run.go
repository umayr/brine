package dag

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/log"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// maxConcurrentStarts bounds how many services Run acts on at once (inspect,
// pull, create, start). It does not cover waiting for dependencies, readiness or
// exit: a service can need a later one to start before it becomes healthy, so
// holding a slot across those waits could deadlock.
const maxConcurrentStarts = 4

// run is one call of Run.
type run struct {
	*Graph
	engine   orchestrator.Engine
	stack    string
	actions  map[string]Action
	progress Progress
	slots    chan struct{}

	ctx     context.Context // over once a service failed
	stop    context.CancelFunc
	through context.Context // outlasts ctx, for what has begun

	mu       sync.Mutex
	started  []string   // immutable container IDs created during this run (for rollback)
	created  []string   // the services they are of
	previous []replaced // with rollback: the containers being replaced, in that order
	failures []error
}

// Run starts all services according to the provided action map. Services with
// no dependency between them start concurrently, up to maxConcurrentStarts;
// each goroutine waits for its dependencies to be ready before acting.
//
// If any service fails to become ready within timeout, the entire deployment
// is aborted. A service that is being replaced then, its container stopped, is
// still created and started (Outlast); no other is touched any more. The
// containers created during this run stay as they are, except with Rollback,
// which removes them and puts the previous ones back.
func (g *Graph) Run(ctx context.Context, engine orchestrator.Engine, stackName string, timeout time.Duration, actions map[string]Action, prog Progress, mkSink MakePullSink) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	for _, n := range g.nodes {
		if n.waitCompletion {
			if _, ok := engine.(exitWaiter); !ok {
				return fmt.Errorf("engine cannot observe dependency completion")
			}
		}
	}
	if !g.preflighted {
		if err := g.Preflight(ctx, engine, stackName, timeout, actions, mkSink); err != nil {
			return err
		}
	}

	r := &run{Graph: g, engine: engine, stack: stackName, actions: actions, progress: prog, slots: make(chan struct{}, maxConcurrentStarts)}
	r.ctx, r.stop = context.WithCancel(ctx)
	defer r.stop()
	through, done := Outlast(r.ctx, 0)
	defer done()
	r.through = through

	first := r.ctx
	if g.need() {
		first = r.through
	}
	if err := engine.EnsureNetwork(first, stackName); err != nil {
		return fmt.Errorf("creating stack network: %w", err)
	}
	// A detached consumer is created anew; until then nothing holds its data.
	for _, n := range g.nodes {
		n.unmoored = actions[n.name] == ActionCreate && len(n.carried) > 0
	}
	var eg errgroup.Group
	for _, n := range g.nodes {
		eg.Go(func() error { return r.settled(n, r.protected(n)) })
	}
	err := eg.Wait()
	// All workers can finish successfully while cancellation arrives after the
	// final readiness check. Do not turn that cancellation into success.
	if err == nil && ctx.Err() != nil {
		err = fmt.Errorf("deployment canceled after readiness: %w", ctx.Err())
		r.failures = append(r.failures, err)
	}
	return r.finish(ctx, err)
}

func (r *run) protected(n *node) (err error) {
	if r.recoverPanics {
		defer Recover(&err)
	}
	return r.service(n)
}

// settled notes how a service ended. What it returns ends the run.
func (r *run) settled(n *node, err error) error {
	if err == nil {
		return nil
	}
	r.mu.Lock()
	r.failures = append(r.failures, err)
	r.mu.Unlock()
	if n.launchedID != "" && errors.Is(err, context.Canceled) && r.ctx.Err() == context.Canceled {
		r.emit(n, Unchecked)
	}
	if errors.Is(err, orchestrator.ErrConditionFailed) && (n.softTarget || errors.Is(err, errBlockedBySoftFailure)) {
		close(n.failed)
		err = nil // reported by finish, but do not cancel successful independent work
	} else {
		// Before its slot is free, or a queued service would start mutating.
		r.stop()
	}
	close(n.ended)
	r.freeSlot(n)
	return err
}

func (r *run) emit(n *node, status string) {
	if r.progress != nil {
		r.progress(n.name, status)
	}
}

// service takes one service from its dependencies to its readiness.
func (r *run) service(n *node) error {
	ctx := r.ctx
	if n.begun || n.needed {
		ctx = r.through
	}
	if err := r.awaitDependencies(ctx, n); err != nil {
		return err
	}
	if err := r.beforeAction(ctx, n); err != nil {
		return err
	}
	if n.begun {
		ctx = r.through // from its BeforeAction function on
	}
	if err := r.takeSlot(ctx, n); err != nil {
		return err
	}
	live, err := r.inspect(ctx, n)
	if err != nil {
		return err
	}
	desired, err := r.desired(ctx, n, live.ID)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("service %q: waiting to start: %w", n.name, err)
	}
	// From a stop on, the service is seen through to its start.
	swap, swapped := Outlast(ctx, StopGrace(n.svc, live))
	defer swapped()
	id, exited, err := r.act(ctx, swap, n, live.ID, desired)
	if err != nil {
		return err
	}
	if a := r.actions[n.name]; r.after != nil && (a == ActionCreate || a == ActionRecreate) {
		if n.begun {
			ctx = swap
		}
		if err := r.after(ctx, n.name); err != nil {
			return err
		}
	}
	n.launchedID = id
	close(n.launched)
	r.freeSlot(n)

	ctx = r.ctx // it runs, and only what has begun may wait for more
	if n.needed {
		ctx = r.through
	}
	if exited {
		return waitSuccessfulExit(ctx, r.engine, id, n)
	}
	return r.awaitReady(ctx, n, id)
}

// awaitDependencies waits until all dependencies are as far as n asks of them.
func (r *run) awaitDependencies(ctx context.Context, n *node) error {
	for _, dep := range n.missingOptional {
		logger.Warn("optional dependency absent", "service", n.name, "dependency", dep)
	}
	for _, dep := range n.deps {
		gate := dep.done
		switch n.svc.Conditions[dep.name] {
		case config.Started:
			gate = dep.launched
		case config.Healthy:
			gate = dep.healthy
		case config.Completed:
			gate = dep.completed
		}
		failed := dep.failed
		if n.begun || n.needed {
			failed = dep.ended // the run being over does not end this wait
		}
		select {
		case <-failed:
			// A started edge remains satisfied even when the service later fails its health/exit gate.
			select {
			case <-gate:
			default:
				switch {
				case n.begun && dep.name == n.svc.NetworkOwner && dep.launchedID == "":
					// The owner was not replaced: back onto the one that is there.
				case n.svc.Policies[dep.name].Optional:
					logger.Warn("optional dependency condition failed", "service", n.name, "dependency", dep.name)
				default:
					return fmt.Errorf("%w: %w: %s blocked by %s", orchestrator.ErrConditionFailed, errBlockedBySoftFailure, n.name, dep.name)
				}
			}
		case <-gate:
			logger.Debug("dependency ready", "service", n.name, "dep", dep.name)
		case <-ctx.Done():
			return fmt.Errorf("service %q: waiting for dependency %q: %w", n.name, dep.name, ctx.Err())
		}
	}
	return nil
}

// beforeAction runs the caller's BeforeAction function, noting first a
// container that it may stop and that rollback has to put back.
func (r *run) beforeAction(ctx context.Context, n *node) error {
	noted := r.rollback && r.actions[n.name] == ActionRecreate && r.observeFirst[n.name]
	if noted {
		live, err := r.inspect(ctx, n)
		if err != nil {
			return err
		}
		if err := r.observe(ctx, n, live.ID); err != nil {
			return err
		}
	}
	if r.before == nil {
		return nil
	}
	err := r.before(ctx, n.name, r.actions[n.name])
	if noted && errors.Is(err, orchestrator.ErrStillWriting) {
		// What may still be written to is not put back.
		r.mu.Lock()
		r.previous = slices.DeleteFunc(r.previous, func(p replaced) bool { return p.service == n.name })
		r.mu.Unlock()
	}
	return err
}

// observe notes a container before it is stopped: from then on, a failure puts
// it back.
func (r *run) observe(ctx context.Context, n *node, id string) error {
	old, err := observeReplaced(ctx, r.engine, n.name, r.container(n), id)
	if err != nil {
		return err
	}
	n.old = &old
	r.mu.Lock()
	r.previous = append(r.previous, old)
	r.mu.Unlock()
	return nil
}

func (r *run) container(n *node) string { return n.svc.EffectiveContainerName(r.stack, n.name) }

// takeSlot is called only once the dependencies are there, so a waiting
// service never holds one.
func (r *run) takeSlot(ctx context.Context, n *node) error {
	select {
	case r.slots <- struct{}{}:
		n.slot = true
	case <-ctx.Done():
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("service %q: waiting to start: %w", n.name, err)
	}
	return nil
}

func (r *run) freeSlot(n *node) {
	if n.slot {
		n.slot = false
		<-r.slots
	}
}

// inspect reads the service's container again just before it is acted on, so
// that changes are bound to its ID and not to a name another may have taken. A
// service that is created has none.
func (r *run) inspect(ctx context.Context, n *node) (*orchestrator.LiveConfig, error) {
	if r.actions[n.name] == ActionCreate {
		return &orchestrator.LiveConfig{}, nil
	}
	name := r.container(n)
	live, err := r.engine.InspectConfig(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("service %q: inspect before reconciliation: %w", n.name, err)
	}
	if err := orchestrator.CheckOwnership(name, r.stack, n.name, live); err != nil {
		return nil, err
	}
	if live.ID == "" {
		return nil, fmt.Errorf("service %q: inspect returned an empty container ID", n.name)
	}
	if bound := r.namespaceOwners[n.name]; bound != "" && bound != live.ID {
		return nil, fmt.Errorf("network owner %q changed during replacement; retained", n.name)
	}
	return live, nil
}

// desired is the service as it is to be created now: on its network owner's
// container, and with the data its previous container holds.
func (r *run) desired(ctx context.Context, n *node, containerID string) (*config.Service, error) {
	desired := *n.svc
	creates := r.actions[n.name] == ActionCreate || r.actions[n.name] == ActionRecreate
	if owner := n.svc.NetworkOwner; owner != "" {
		parent := r.index[owner]
		ownerID, err := orchestrator.OwnedID(ctx, r.engine, r.container(parent), r.stack, owner)
		if err != nil {
			return nil, err
		}
		if ownerID == "" || parent.launchedID != "" && parent.launchedID != ownerID {
			return nil, fmt.Errorf("network owner %s changed before consumer %s", owner, n.name)
		}
		if creates {
			if err := waitOwner(ctx, r.engine, ownerID, owner, parent.svc.Restart); err != nil {
				return nil, fmt.Errorf("service %q: %w", n.name, err)
			}
		} else {
			live, err := r.engine.InspectConfig(ctx, containerID)
			if err != nil {
				return nil, err
			}
			if live.NetworkMode != "container:"+ownerID {
				return nil, fmt.Errorf("service %q: stale network owner; reconcile with up", n.name)
			}
		}
		desired.NamespaceID = ownerID
	}
	if len(n.carried) > 0 {
		desired.CarriedVolumes = n.carried
		desired.CarriedHeld = r.rollback && r.actions[n.name] == ActionRecreate
	}
	return &desired, nil
}

// act makes the service's container what the action asks, and returns its ID.
// swap is the context of what must not be left half done. exited says that the
// container is a one-shot one that has ended already.
func (r *run) act(ctx, swap context.Context, n *node, id string, desired *config.Service) (_ string, exited bool, err error) {
	switch r.actions[n.name] {
	case ActionNoop:
		if n.waitCompletion {
			// Never replay a matching one-shot service just to observe its exit.
			exited, err := r.succeeded(ctx, n, id)
			if err != nil || exited {
				return id, exited, err
			}
		}
		r.emit(n, "unchanged")
		return id, false, r.start(ctx, n, id)

	case ActionRestart:
		r.emit(n, "restarting")
		if err := r.engine.StopService(swap, id); err != nil {
			return "", false, fmt.Errorf("stop for restart %s: %w", n.name, err)
		}
		n.begun = true
		r.emit(n, "starting")
		return id, false, r.start(swap, n, id)

	case ActionStart:
		if n.begun {
			ctx = swap
		}
		r.emit(n, "starting")
		return id, false, r.start(ctx, n, id)

	case ActionRecreate:
		if r.rollback {
			id, err = r.replaceKeeping(ctx, swap, n, id, desired)
			return id, false, err
		}
		r.emit(n, "stopping")
		if err := r.stopOld(swap, n, id); err != nil {
			return "", false, err
		}
		n.begun = true
		if err := r.engine.RemoveService(swap, id); err != nil {
			return "", false, fmt.Errorf("service %q: remove before recreate: %w", n.name, err)
		}
		n.unmoored = len(n.carried) > 0
		r.emit(n, "recreating")
		id, err = r.create(swap, n, desired)
		return id, false, err

	default: // ActionCreate
		r.emit(n, "creating")
		id, err = r.create(ctx, n, desired)
		return id, false, err
	}
}

// succeeded reports whether a one-shot service has ended well. One that failed
// is run again: its failure is all an earlier up left.
func (r *run) succeeded(ctx context.Context, n *node, id string) (bool, error) {
	unknown := fmt.Errorf("unknown state for completion dependency %q", n.name)
	status, err := r.engine.ServiceStatus(ctx, id)
	if err != nil || status == nil || status.State == "" {
		return false, unknown
	}
	if status.State != "exited" && status.State != "stopped" {
		return false, nil
	}
	job, err := r.engine.(exitWaiter).InspectJob(ctx, id)
	if err != nil || !job.Exited {
		return false, unknown
	}
	if job.ExitCode == 0 && n.waitReady {
		return false, fmt.Errorf("dependency %q already exited before readiness", n.name)
	}
	return job.ExitCode == 0, nil
}

func (r *run) start(ctx context.Context, n *node, id string) error {
	if err := r.engine.StartExisting(ctx, id); err != nil {
		return &orchestrator.ResourceError{Operation: "start service " + n.name, Resource: r.container(n), ID: id, Err: err}
	}
	return nil
}

func (r *run) stopOld(ctx context.Context, n *node, id string) error {
	if err := r.engine.StopService(ctx, id); err != nil {
		return &orchestrator.ResourceError{Operation: "stop before recreate", Resource: r.container(n), ID: id, Err: err}
	}
	return nil
}

// create creates and starts the service's container.
func (r *run) create(ctx context.Context, n *node, desired *config.Service) (string, error) {
	id, err := r.engine.StartService(ctx, n.name, desired, r.stack)
	if err != nil {
		var kept *orchestrator.KeptError
		n.unmoored = n.unmoored && !errors.As(err, &kept)
		return "", fmt.Errorf("service %q: %w", n.name, err)
	}
	n.unmoored = false
	r.mu.Lock()
	r.started, r.created = append(r.started, id), append(r.created, n.name)
	r.mu.Unlock()
	return id, nil
}

// replaceKeeping replaces a container and keeps the old one aside for rollback.
func (r *run) replaceKeeping(ctx, swap context.Context, n *node, id string, desired *config.Service) (string, error) {
	if n.old == nil {
		if err := r.observe(ctx, n, id); err != nil {
			return "", err
		}
	}
	r.emit(n, "stopping")
	// Seen through, so that the engine is not still stopping the container when
	// it is put back.
	if err := r.stopOld(swap, n, id); err != nil {
		return "", err
	}
	if err := n.old.setAside(ctx, r.engine); err != nil {
		return "", fmt.Errorf("service %q: set the previous container aside: %w", n.name, err)
	}
	r.emit(n, "recreating")
	return r.create(ctx, n, desired)
}

// awaitReady polls until the container is as far as anything waits for. An
// image HEALTHCHECK gates only "healthy" edges; "ready" edges ignore it.
func (r *run) awaitReady(ctx context.Context, n *node, id string) error {
	if n.waitCompletion && !n.waitReady {
		return waitSuccessfulExit(ctx, r.engine, id, n)
	}
	emit := func(status string) { r.emit(n, status) }
	if err := waitReady(ctx, r.engine, id, n.svc.HasHealthCheck(), n.name, emit); err != nil {
		return err
	}
	close(n.done)
	if n.imageHealth {
		if err := waitReady(ctx, r.engine, id, true, n.name, emit); err != nil {
			return err
		}
	}
	close(n.healthy)
	emit("ready")
	if n.waitCompletion {
		return waitSuccessfulExit(ctx, r.engine, id, n)
	}
	return nil
}

// finish settles the run once every service has ended: err is what ended it
// early, or nil.
func (r *run) finish(ctx context.Context, err error) error {
	if r.rollback {
		return r.finishRollback(ctx, err)
	}
	if err != nil {
		for _, n := range r.nodes {
			if n.unmoored {
				r.failures = append(r.failures, fmt.Errorf("service %q: %s is not attached to any container", n.name, orchestrator.DescribeVolumes(n.carried)))
			}
		}
	}
	if down := r.down(); len(down) > 0 {
		r.failures = append(r.failures, fmt.Errorf("left without a running container: %s", strings.Join(down, ", ")))
	}
	if err == nil {
		if err := errors.Join(r.failures...); err != nil {
			return fmt.Errorf("partial deployment (successful services retained): %w", err)
		}
		return nil
	}
	// The old containers are gone, so the new ones are all the stack has.
	if len(r.created) > 0 {
		slices.Sort(r.created)
		r.failures = append(r.failures, fmt.Errorf("the new containers were left in place: %s", strings.Join(r.created, ", ")))
		for _, n := range r.nodes {
			if len(n.carried) > 0 && slices.Contains(r.created, n.name) {
				r.failures = append(r.failures, fmt.Errorf("service %q: %s", n.name, orchestrator.KeptMessage))
			}
		}
	}
	return errors.Join(r.failures...)
}

func (r *run) finishRollback(ctx context.Context, err error) error {
	if err == nil {
		// A service that failed softly fails the update as a whole.
		err = errors.Join(r.failures...)
	}
	if err == nil {
		return settle(ctx, r.engine, r.stack, r.previous, nil, nil)
	}
	logger.Warn("deployment failed, tearing down started services", "err", err)
	teardownCtx, teardownCancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer teardownCancel()
	// Creation order is prerequisite-first; remove dependents first.
	slices.Reverse(r.started)
	if err := teardown(teardownCtx, r.engine, r.started, nil); err != nil {
		r.failures = append(r.failures, &TeardownError{err})
	}
	return settle(ctx, r.engine, r.stack, r.previous, errors.Join(r.failures...), r.undo)
}
