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
	Options
	slots chan struct{}

	ctx     context.Context // over once a service failed
	stop    context.CancelFunc
	through context.Context // outlasts ctx, for what has begun

	mu       sync.Mutex
	fresh    []string   // services with afterStart that it started and saw ready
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
func (g *Graph) Run(ctx context.Context, o Options) error {
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()

	if !g.preflighted {
		if err := g.Preflight(ctx, o); err != nil {
			return err
		}
	}

	r := &run{Graph: g, Options: o, slots: make(chan struct{}, maxConcurrentStarts)}
	r.ctx, r.stop = context.WithCancel(ctx)
	defer r.stop()
	through, done := Outlast(r.ctx, 0)
	defer done()
	r.through = through

	first := r.ctx
	if g.need() {
		first = r.through
	}
	if o.StackNetwork || slices.ContainsFunc(g.nodes, func(n *node) bool { return n.svc.OnStackNetwork() }) {
		if err := o.Engine.EnsureNetwork(first, o.Stack); err != nil {
			return fmt.Errorf("creating stack network: %w", err)
		}
	}
	// Everything that can refuse has, and the images are here.
	if len(o.TakeOver) > 0 {
		if err := r.takeOver(r.ctx); err != nil {
			r.failures = append(r.failures, err)
			return r.end(ctx, err)
		}
	}
	// A detached consumer is created anew; until then nothing holds its data.
	for _, n := range g.nodes {
		n.unmoored = o.Actions[n.name] == ActionCreate && len(n.carried) > 0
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
	if err == nil && len(r.failures) == 0 && len(o.TakeOver) > 0 {
		if err = r.stayedUp(ctx); err != nil {
			r.failures = append(r.failures, err)
		}
	}
	if err == nil && len(r.failures) == 0 && o.Check != nil {
		if err = o.Check(ctx); err != nil {
			r.failures = append(r.failures, err)
		}
	}
	return r.end(ctx, err)
}

func (r *run) protected(n *node) (err error) {
	if r.RecoverPanics {
		defer Recover(n.name, &err)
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
	if r.Progress != nil {
		r.Progress(n.name, status)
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
		ctx = r.through // from its BeforeAction on
	}
	if err := r.takeSlot(ctx, n); err != nil {
		return err
	}
	live, err := r.inspect(ctx, n)
	if err != nil {
		return cutRead(ctx, n, err)
	}
	desired, err := r.desired(ctx, n, live.ID)
	if err != nil {
		return cutRead(ctx, n, err)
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
	if a := r.Actions[n.name]; r.AfterStart != nil && (a == ActionCreate || a == ActionRecreate) {
		if n.begun {
			ctx = swap
		}
		if err := r.AfterStart(ctx, n.name); err != nil {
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
		return waitSuccessfulExit(ctx, r.Engine, id, n)
	}
	err = r.awaitReady(ctx, n, id)
	if err == nil && n.fresh {
		r.mu.Lock()
		r.fresh = append(r.fresh, n.name)
		r.mu.Unlock()
	}
	return err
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

// beforeAction runs the caller's BeforeAction, noting first a
// container that it may stop and that rollback has to put back.
func (r *run) beforeAction(ctx context.Context, n *node) error {
	noted := r.Rollback && r.Actions[n.name] == ActionRecreate && r.ObserveFirst[n.name]
	if noted {
		live, err := r.inspect(ctx, n)
		if err == nil {
			err = r.observe(ctx, n, live.ID)
		}
		if err != nil {
			return cutRead(ctx, n, err)
		}
	}
	if r.BeforeAction == nil {
		return nil
	}
	err := r.BeforeAction(ctx, n.name, r.Actions[n.name])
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
	old, err := observeReplaced(ctx, r.Engine, n.name, r.container(n), id)
	if err != nil {
		return err
	}
	n.old = &old
	r.mu.Lock()
	r.previous = append(r.previous, old)
	r.mu.Unlock()
	return nil
}

func (r *run) container(n *node) string { return n.svc.EffectiveContainerName(r.Stack, n.name) }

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

// cutRead is err of a read before the service was changed. One that the end of
// the run cut off says nothing of the engine, which its connection error would.
func cutRead(ctx context.Context, n *node, err error) error {
	if ctx.Err() != nil && errors.Is(err, context.Canceled) {
		return fmt.Errorf("service %q: waiting to start: %w", n.name, ctx.Err())
	}
	return err
}

// inspect reads the service's container again just before it is acted on, so
// that changes are bound to its ID and not to a name another may have taken. A
// service that is created has none.
func (r *run) inspect(ctx context.Context, n *node) (*orchestrator.LiveConfig, error) {
	if r.Actions[n.name] == ActionCreate {
		return &orchestrator.LiveConfig{}, nil
	}
	name := r.container(n)
	live, err := r.Engine.InspectConfig(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("service %q: inspect before reconciliation: %w", n.name, err)
	}
	if err := orchestrator.CheckOwnership(name, r.Stack, n.name, live); err != nil {
		return nil, err
	}
	if live.ID == "" {
		return nil, fmt.Errorf("service %q: inspect returned an empty container ID", n.name)
	}
	if bound := r.NetworkOwners[n.name]; bound != "" && bound != live.ID {
		return nil, fmt.Errorf("network owner %q changed during replacement; retained", n.name)
	}
	return live, nil
}

// desired is the service as it is to be created now: on its network owner's
// container, and with the data its previous container holds.
func (r *run) desired(ctx context.Context, n *node, containerID string) (*config.Service, error) {
	desired := *n.svc
	creates := r.Actions[n.name] == ActionCreate || r.Actions[n.name] == ActionRecreate
	if owner := n.svc.NetworkOwner; owner != "" {
		parent := r.index[owner]
		ownerID, err := orchestrator.OwnedID(ctx, r.Engine, r.container(parent), r.Stack, owner)
		if err != nil {
			return nil, err
		}
		if ownerID == "" || parent.launchedID != "" && parent.launchedID != ownerID {
			return nil, fmt.Errorf("network owner %s changed before consumer %s", owner, n.name)
		}
		if creates {
			if err := waitOwner(ctx, r.Engine, ownerID, owner, parent.svc.Restart); err != nil {
				return nil, fmt.Errorf("service %q: %w", n.name, err)
			}
		} else {
			live, err := r.Engine.InspectConfig(ctx, containerID)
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
		desired.CarriedHeld = r.Rollback && r.Actions[n.name] == ActionRecreate
	}
	return &desired, nil
}

// act makes the service's container what the action asks, and returns its ID.
// swap is the context of what must not be left half done. exited says that the
// container is a one-shot one that has ended already.
func (r *run) act(ctx, swap context.Context, n *node, id string, desired *config.Service) (_ string, exited bool, err error) {
	switch r.Actions[n.name] {
	case ActionNoop:
		if n.waitCompletion {
			// Never replay a matching one-shot service just to observe its exit.
			exited, err := r.succeeded(ctx, n, id)
			if err != nil || exited {
				return id, exited, err
			}
		}
		r.emit(n, "unchanged")
		if err := r.noteStart(ctx, n, id); err != nil {
			return "", false, err
		}
		return id, false, r.start(ctx, n, id)

	case ActionRestart:
		r.emit(n, "restarting")
		if err := r.Engine.StopService(swap, id); err != nil {
			return "", false, fmt.Errorf("stop for restart %s: %w", n.name, err)
		}
		n.begun = true
		r.emit(n, "starting")
		n.fresh = hasAfterStart(n)
		return id, false, r.start(swap, n, id)

	case ActionStart:
		if n.begun {
			ctx = swap
		}
		r.emit(n, "starting")
		if err := r.noteStart(ctx, n, id); err != nil {
			return "", false, err
		}
		return id, false, r.start(ctx, n, id)

	case ActionRecreate:
		if r.Rollback {
			id, err = r.replaceKeeping(ctx, swap, n, id, desired)
			return id, false, err
		}
		r.emit(n, "stopping")
		if err := r.stopOld(swap, n, id); err != nil {
			return "", false, err
		}
		n.begun = true
		if err := r.Engine.RemoveService(swap, id); err != nil {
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
	status, err := r.Engine.ServiceStatus(ctx, id)
	if err != nil || status == nil || status.State == "" {
		return false, unknown
	}
	if status.State != "exited" && status.State != "stopped" {
		return false, nil
	}
	job, err := r.Engine.InspectJob(ctx, id)
	if err != nil || !job.Exited {
		return false, unknown
	}
	if job.ExitCode == 0 && n.waitReady {
		return false, fmt.Errorf("dependency %q already exited before readiness", n.name)
	}
	return job.ExitCode == 0, nil
}

func hasAfterStart(n *node) bool { return n.svc.Hooks != nil && len(n.svc.Hooks.AfterStart) > 0 }

// noteStart notes, before a container is started that may run already, whether
// this starts it. It looks only for a service that has something to do then.
func (r *run) noteStart(ctx context.Context, n *node, id string) error {
	if !hasAfterStart(n) {
		return nil
	}
	up, err := runs(ctx, r.Engine, id)
	if err != nil {
		return fmt.Errorf("service %q: read state before start: %w", n.name, err)
	}
	n.fresh = !up
	return nil
}

// runs reports whether a start would leave the container as it is. One between
// two restarts runs, as does a paused one.
func runs(ctx context.Context, engine orchestrator.Engine, id string) (bool, error) {
	status, err := engine.ServiceStatus(ctx, id)
	if err != nil {
		return false, err
	}
	if status == nil || status.State == "" {
		return false, errors.New("the engine gave no state")
	}
	return status.State == "running" || status.State == "paused" || status.State == "restarting", nil
}

// AwaitHealthy waits for the health check of a service's container, if it has
// one, for as long as it may take to decide.
func AwaitHealthy(ctx context.Context, engine orchestrator.Engine, id, service string, svc *config.Service) error {
	if !svc.HasHealthCheck() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, HealthWait(svc)+time.Second)
	defer cancel()
	return waitReady(ctx, engine, id, true, service, func(string) {})
}

// end settles the run and tells which services it leaves freshly started.
func (r *run) end(ctx context.Context, err error) error {
	if !r.Rollback {
		err = r.finish(ctx, err)
		r.tellStarted(r.fresh)
		return err
	}
	// Which of the previous containers would have to be started to be back.
	var down []replaced
	for _, p := range r.previous {
		if p.taken != nil || !p.running || !hasAfterStart(r.index[p.service]) {
			continue
		}
		look, cancel := context.WithTimeout(context.WithoutCancel(ctx), teardownTimeout)
		up, lerr := runs(look, r.Engine, p.id)
		cancel()
		if lerr == nil && !up {
			down = append(down, p)
		}
	}
	err = r.finish(ctx, err)
	var back []string
	var rolled *RolledBackError
	var partly *RollbackError
	switch {
	case errors.As(err, &rolled):
		back = rolled.Services
	case errors.As(err, &partly):
		back = partly.Restored
	case len(r.failures) == 0:
		r.tellStarted(r.fresh)
		return err
	}
	var restored []string
	for _, p := range down {
		svc := r.index[p.service].svc
		if slices.Contains(back, p.service) && AwaitHealthy(context.WithoutCancel(ctx), r.Engine, p.id, p.service, svc) == nil {
			restored = append(restored, p.service)
		}
	}
	r.tellStarted(restored)
	return err
}

func (r *run) tellStarted(services []string) {
	if r.Started == nil {
		return
	}
	slices.Sort(services)
	for _, name := range services {
		r.Started(name)
	}
}

func (r *run) start(ctx context.Context, n *node, id string) error {
	if err := r.Engine.StartExisting(ctx, id); err != nil {
		return &orchestrator.ResourceError{Operation: "start service " + n.name, Resource: r.container(n), ID: id, Err: err}
	}
	return nil
}

func (r *run) stopOld(ctx context.Context, n *node, id string) error {
	if err := r.Engine.StopService(ctx, id); err != nil {
		return &orchestrator.ResourceError{Operation: "stop before recreate", Resource: r.container(n), ID: id, Err: err}
	}
	return nil
}

// create creates and starts the service's container.
func (r *run) create(ctx context.Context, n *node, desired *config.Service) (string, error) {
	id, err := r.Engine.StartService(ctx, n.name, desired, r.Stack, r.Start)
	if err != nil {
		var kept *orchestrator.KeptError
		n.unmoored = n.unmoored && !errors.As(err, &kept)
		return "", fmt.Errorf("service %q: %w", n.name, err)
	}
	n.unmoored = false
	n.fresh = hasAfterStart(n)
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
	if err := n.old.setAside(ctx, r.Engine); err != nil {
		return "", fmt.Errorf("service %q: set the previous container aside: %w", n.name, err)
	}
	r.emit(n, "recreating")
	return r.create(ctx, n, desired)
}

// awaitReady polls until the container is as far as anything waits for. An
// image HEALTHCHECK gates only "healthy" edges; "ready" edges ignore it.
func (r *run) awaitReady(ctx context.Context, n *node, id string) error {
	if n.waitCompletion && !n.waitReady {
		return waitSuccessfulExit(ctx, r.Engine, id, n)
	}
	emit := func(status string) { r.emit(n, status) }
	if err := waitReady(ctx, r.Engine, id, n.svc.HasHealthCheck(), n.name, emit); err != nil {
		return err
	}
	close(n.done)
	if n.imageHealth {
		if err := waitReady(ctx, r.Engine, id, true, n.name, emit); err != nil {
			return err
		}
	}
	close(n.healthy)
	emit("ready")
	if n.waitCompletion {
		return waitSuccessfulExit(ctx, r.Engine, id, n)
	}
	return nil
}

// finish settles the run once every service has ended: err is what ended it
// early, or nil.
func (r *run) finish(ctx context.Context, err error) error {
	if r.Rollback {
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
		return settle(ctx, r.Engine, r.Stack, r.previous, nil, restoreTimeout, nil, nil)
	}
	logger.Warn("deployment failed, tearing down started services", "err", err)
	// The new containers are stopped one after another, and each previous one
	// may need its replacement stopped and its health check's time.
	var stops, restores time.Duration
	for _, service := range r.created {
		stops += StopGrace(r.index[service].svc, nil)
	}
	for _, p := range r.previous {
		svc := r.index[p.service].svc
		restores += StopGrace(svc, nil) + HealthWait(svc)
	}
	teardownCtx, teardownCancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackBound(teardownTimeout, stops, r.Timeout))
	defer teardownCancel()
	// Creation order is prerequisite-first; remove dependents first.
	slices.Reverse(r.started)
	if err := teardown(teardownCtx, r.Engine, r.started, nil); err != nil {
		r.failures = append(r.failures, &TeardownError{err})
	}
	return settle(ctx, r.Engine, r.Stack, r.previous, r.Made, rollbackBound(restoreTimeout, restores, r.Timeout), errors.Join(r.failures...), r.Undo)
}
