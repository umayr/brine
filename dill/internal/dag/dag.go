package dag

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/log"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Action describes what up should do for a given service.
type Action int

const (
	ActionCreate   Action = iota // container does not exist; create fresh
	ActionRecreate               // container exists but config changed; stop+remove+create
	ActionNoop                   // container exists, config matches, already running; ensure it stays up
	ActionRestart                // stop then start the same owned ID
	ActionStart                  // container exists and is stopped; start it (used by start/restart)
)

// Progress is called to report user-visible status changes for a service.
// Pass nil to suppress progress output (e.g. during failure cleanup).
type Progress func(service, status string)

// Unchecked is the status of a service that was started, and not waited for
// because the run was over.
const Unchecked = "started, health not checked"

// PullSink receives streaming download progress for a single image pull.
// Begin is called immediately before the pull starts so the sink can print
// an initial status line. Done is called when the pull completes (success
// or failure) so the sink can finalise the line (e.g. append a newline).
type PullSink interface {
	io.Writer
	Begin()
	Done()
}

// MakePullSink constructs a PullSink for a named service. Run receives one
// from the caller so that main.go owns all terminal/formatting decisions.
type MakePullSink func(service string) PullSink

type node struct {
	launchedID                string // published by close(launched) after creation/inspection
	name                      string
	svc                       *config.Service
	deps                      []*node
	missingOptional           []string
	softTarget                bool
	failed                    chan struct{}
	launched, completed       chan struct{}
	waitCompletion, waitReady bool
	done                      chan struct{} // closed once the container is confirmed UP
	imageHealth               bool          // a "healthy" edge relies on the image's HEALTHCHECK
	healthy                   chan struct{} // closed once "healthy" edges may proceed

	carried  []config.VolumeMount // anonymous volumes of the replaced container
	unmoored bool                 // no container holds them now

	begun  bool          // its container is stopped or gone, and is to run again
	needed bool          // what has begun waits for it
	slot   bool          // it holds one
	ended  chan struct{} // closed once it has failed, softly or not
}

// Graph is a validated dependency graph of services.
func (g *Graph) PinNamespaceOwners(ids map[string]string) { g.namespaceOwners = ids }

type Graph struct {
	after           func(context.Context, string) error
	preflighted     bool // Preflight passed
	namespaceOwners map[string]string
	nodes           []*node
	index           map[string]*node

	beforeChange  func(context.Context) error
	observeFirst  map[string]bool
	alsoProbe     func(context.Context) error
	recoverPanics bool
	rollback      bool
	undo          func(context.Context) error
	before        func(context.Context, string, Action) error
}

// Build constructs a Graph from the services map.
// Returns an error if any dependsOn reference is missing or a cycle is detected.
func Build(services map[string]*config.Service) (*Graph, error) {
	g := &Graph{
		nodes: make([]*node, 0, len(services)),
		index: make(map[string]*node, len(services)),
	}

	// First pass: create all nodes.
	for name, svc := range services {
		n := &node{
			name: name,
			svc:  svc,
			done: make(chan struct{}), failed: make(chan struct{}), launched: make(chan struct{}), completed: make(chan struct{}),
			healthy: make(chan struct{}), ended: make(chan struct{}),
		}
		g.nodes = append(g.nodes, n)
		g.index[name] = n
	}

	// Second pass: wire dependencies.
	for _, n := range g.nodes {
		if owner := n.svc.NetworkOwner; owner != "" && (!slices.Contains(n.svc.DependsOn, owner) || g.index[owner] == nil || n.svc.Policies[owner].Optional) {
			return nil, fmt.Errorf("service %q: network owner is required; --no-deps cannot bypass it", n.name)
		}
		for _, dep := range n.svc.DependsOn {
			d, ok := g.index[dep]
			if !ok {
				if n.svc.Policies[dep].Optional {
					n.missingOptional = append(n.missingOptional, dep)
					continue
				}
				return nil, fmt.Errorf("service %q depends on %q which is not defined", n.name, dep)
			}
			if n.svc.Policies[dep].Optional {
				d.softTarget = true
			}
			switch n.svc.Conditions[dep] {
			case config.Completed:
				d.waitCompletion = true
			case config.Started:
			case config.Healthy:
				d.waitReady = true
				d.imageHealth = d.imageHealth || d.svc.HealthCheck == nil
			default:
				d.waitReady = true
			}
			n.deps = append(n.deps, d)
		}
	}

	// Validate: detect cycles via DFS.
	if err := detectCycles(g); err != nil {
		return nil, err
	}

	return g, nil
}

// BeforeAction installs the deployment's pre-mutation job callback before Run.
func (g *Graph) BeforeAction(f func(context.Context, string, Action) error) { g.before = f }

// AfterStart installs a callback run when a service's container has been
// created and started, before it is waited for.
func (g *Graph) AfterStart(f func(context.Context, string) error) { g.after = f }

// ObserveFirst names services whose previous container, with rollback, is
// noted before the BeforeAction function, which may stop it.
func (g *Graph) ObserveFirst(names map[string]bool) { g.observeFirst = names }

// BeforeChange installs a callback Preflight calls after its pulls and checks,
// immediately before its first change to the stack.
func (g *Graph) BeforeChange(f func(context.Context) error) { g.beforeChange = f }

// AlsoProbe installs checks Preflight runs with its service probes, after the
// BeforeChange callback, for what else needs a container to be checked.
func (g *Graph) AlsoProbe(f func(context.Context) error) { g.alsoProbe = f }

// RecoverPanics makes a panic in a goroutine of Preflight or Run its error.
func (g *Graph) RecoverPanics(recover bool) { g.recoverPanics = recover }

// PanicError is a recovered panic. The value is left out of its text.
type PanicError struct{ Value any }

func (*PanicError) Error() string { return "internal panic" }

// Recover turns a panic into *err. It is for deferring in a goroutine.
func Recover(err *error) {
	if value := recover(); value != nil {
		*err = &PanicError{value}
	}
}

// TeardownError is a failed removal of containers a failed run created.
type TeardownError struct{ Err error }

func (e *TeardownError) Error() string { return e.Err.Error() }
func (e *TeardownError) Unwrap() error { return e.Err }

// maxConcurrentStarts bounds how many services Run acts on at once (inspect,
// pull, create, start). It does not cover waiting for dependencies, readiness or
// exit: a service can need a later one to start before it becomes healthy, so
// holding a slot across those waits could deadlock.
const maxConcurrentStarts = 4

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
	runCtx, stopRun := context.WithCancel(ctx)
	defer stopRun()
	through, done := Outlast(runCtx, 0)
	defer done()
	first := ctx
	if g.need() {
		first = through
	}
	if err := engine.EnsureNetwork(first, stackName); err != nil {
		return fmt.Errorf("creating stack network: %w", err)
	}

	var mu sync.Mutex
	var started []string    // immutable container IDs created during this run (for rollback)
	var created []string    // the services they are of
	var previous []replaced // with rollback: the containers being replaced, in that order
	var failures []error
	slots := make(chan struct{}, maxConcurrentStarts)

	// A detached consumer is created anew; until then nothing holds its data.
	for _, n := range g.nodes {
		n.unmoored = actions[n.name] == ActionCreate && len(n.carried) > 0
	}

	var eg errgroup.Group
	recordFailure := func(n *node, run func() error) func() error {
		return func() error {
			err := func() (err error) {
				if g.recoverPanics {
					defer Recover(&err)
				}
				return run()
			}()
			if err != nil {
				mu.Lock()
				failures = append(failures, err)
				mu.Unlock()
				if prog != nil && n.launchedID != "" && errors.Is(err, context.Canceled) && runCtx.Err() == context.Canceled {
					prog(n.name, Unchecked)
				}
				if errors.Is(err, orchestrator.ErrConditionFailed) && (n.softTarget || errors.Is(err, errBlockedBySoftFailure)) {
					close(n.failed)
					err = nil // reported below, but do not cancel successful independent work
				} else {
					// Before its slot is free, or a queued service would start mutating.
					stopRun()
				}
				close(n.ended)
				if n.slot {
					<-slots
				}
			}
			return err
		}
	}

	for _, n := range g.nodes {
		n := n
		eg.Go(recordFailure(n, func() error {
			ctx := runCtx
			if n.begun || n.needed {
				ctx = through
			}
			for _, dep := range n.missingOptional {
				logger.Warn("optional dependency absent", "service", n.name, "dependency", dep)
			}
			// Wait for all dependencies to be UP.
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
						break
					default:
						if n.begun && dep.name == n.svc.NetworkOwner && dep.launchedID == "" {
							// The owner was not replaced: back onto the one that is there.
							break
						}
						if !n.svc.Policies[dep.name].Optional {
							return fmt.Errorf("%w: %w: %s blocked by %s", orchestrator.ErrConditionFailed, errBlockedBySoftFailure, n.name, dep.name)
						}
						logger.Warn("optional dependency condition failed", "service", n.name, "dependency", dep.name)
					}
				case <-gate:
					logger.Debug("dependency ready", "service", n.name, "dep", dep.name)
				case <-ctx.Done():
					return fmt.Errorf("service %q: waiting for dependency %q: %w", n.name, dep.name, ctx.Err())
				}
			}

			containerName := n.svc.EffectiveContainerName(stackName, n.name)
			var noted *replaced
			if g.rollback && actions[n.name] == ActionRecreate && g.observeFirst[n.name] {
				live, err := engine.InspectConfig(ctx, containerName)
				if err != nil {
					return fmt.Errorf("service %q: inspect before reconciliation: %w", n.name, err)
				}
				if err := orchestrator.CheckOwnership(containerName, stackName, n.name, live); err != nil {
					return err
				}
				old, err := observeReplaced(ctx, engine, n.name, containerName, live.ID)
				if err != nil {
					return err
				}
				noted = &old
				mu.Lock()
				previous = append(previous, old)
				mu.Unlock()
			}

			if g.before != nil {
				if err := g.before(ctx, n.name, actions[n.name]); err != nil {
					// What may still be written to is not put back.
					if noted != nil && errors.Is(err, orchestrator.ErrStillWriting) {
						mu.Lock()
						previous = slices.DeleteFunc(previous, func(r replaced) bool { return r.service == n.name })
						mu.Unlock()
					}
					return err
				}
			}

			if n.begun {
				ctx = through // from its BeforeAction function on
			}

			// Taken only now, so a waiting service never holds a slot.
			select {
			case slots <- struct{}{}:
				n.slot = true
			case <-ctx.Done():
			}
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("service %q: waiting to start: %w", n.name, err)
			}

			emit := func(status string) {
				if prog != nil {
					prog(n.name, status)
				}
			}

			// Recheck before acting and bind mutations to the inspected ID, so a
			// replacement container cannot be targeted by reusing the same name.
			containerID := containerName
			grace := StopGrace(n.svc, nil)
			if action := actions[n.name]; action == ActionNoop || action == ActionStart || action == ActionRestart || action == ActionRecreate {
				live, err := engine.InspectConfig(ctx, containerName)
				if err != nil {
					return fmt.Errorf("service %q: inspect before reconciliation: %w", n.name, err)
				}
				if err := orchestrator.CheckOwnership(containerName, stackName, n.name, live); err != nil {
					return err
				}
				if live.ID == "" {
					return fmt.Errorf("service %q: inspect returned an empty container ID", n.name)
				}
				containerID = live.ID
				grace = StopGrace(n.svc, live)
				if bound := g.namespaceOwners[n.name]; bound != "" && bound != containerID {
					return fmt.Errorf("network owner %q changed during replacement; retained", n.name)
				}
			}

			desired := n.svc
			if owner := n.svc.NetworkOwner; owner != "" {
				parent := g.index[owner]
				ownerID, err := orchestrator.OwnedID(ctx, engine, parent.svc.EffectiveContainerName(stackName, owner), stackName, owner)
				if err != nil {
					return err
				}
				if ownerID == "" || parent.launchedID != "" && parent.launchedID != ownerID {
					return fmt.Errorf("network owner %s changed before consumer %s", owner, n.name)
				}
				if actions[n.name] != ActionCreate && actions[n.name] != ActionRecreate {
					live, err := engine.InspectConfig(ctx, containerID)
					if err != nil {
						return err
					}
					if live.NetworkMode != "container:"+ownerID {
						return fmt.Errorf("service %q: stale network owner; reconcile with up", n.name)
					}
				}
				if a := actions[n.name]; a == ActionCreate || a == ActionRecreate {
					if err := waitOwner(ctx, engine, ownerID, owner, parent.svc.Restart); err != nil {
						return fmt.Errorf("service %q: %w", n.name, err)
					}
				}
				cp := *n.svc
				cp.NamespaceID = ownerID
				desired = &cp
			}
			if len(n.carried) > 0 {
				cp := *desired
				cp.CarriedVolumes = n.carried
				cp.CarriedHeld = g.rollback && actions[n.name] == ActionRecreate
				desired = &cp
			}

			// From a stop on, the service is seen through to its start.
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("service %q: waiting to start: %w", n.name, err)
			}
			swap, swapped := Outlast(ctx, grace)
			defer swapped()

			switch actions[n.name] {
			case ActionNoop:
				// Never replay a matching one-shot service just to observe its exit.
				if n.waitCompletion {
					st, err := engine.ServiceStatus(ctx, containerID)
					if err != nil || st == nil || st.State == "" {
						return fmt.Errorf("unknown state for completion dependency %q", n.name)
					}
					failed := false
					if st.State == "exited" || st.State == "stopped" {
						job, err := engine.(exitWaiter).InspectJob(ctx, containerID)
						if err != nil || !job.Exited {
							return fmt.Errorf("unknown state for completion dependency %q", n.name)
						}
						// One that failed is run again: its failure is all an
						// earlier up left.
						failed = job.ExitCode != 0
					}
					if !failed && (st.State == "exited" || st.State == "stopped") {
						if n.waitReady {
							return fmt.Errorf("dependency %q already exited before readiness", n.name)
						}
						n.launchedID = containerID
						close(n.launched)
						n.slot = false
						<-slots
						return waitSuccessfulExit(ctx, engine, containerID, n)
					}
				}
				emit("unchanged")
				if err := engine.StartExisting(ctx, containerID); err != nil {
					return &orchestrator.ResourceError{Operation: "start service " + n.name, Resource: containerName, ID: containerID, Err: err}
				}

			case ActionRestart:
				emit("restarting")
				if err := engine.StopService(swap, containerID); err != nil {
					return fmt.Errorf("stop for restart %s: %w", n.name, err)
				}
				n.begun = true
				fallthrough
			case ActionStart:
				emit("starting")
				start := ctx
				if n.begun {
					start = swap
				}
				if err := engine.StartExisting(start, containerID); err != nil {
					return &orchestrator.ResourceError{Operation: "start service " + n.name, Resource: containerName, ID: containerID, Err: err}
				}

			case ActionRecreate:
				if g.rollback {
					var old replaced
					if noted != nil {
						old = *noted
					} else {
						var err error
						if old, err = observeReplaced(ctx, engine, n.name, containerName, containerID); err != nil {
							return err
						}
						// Before the stop: from here on, a failure puts it back.
						mu.Lock()
						previous = append(previous, old)
						mu.Unlock()
					}
					emit("stopping")
					// Seen through, so that the engine is not still stopping the
					// container when it is put back.
					if err := engine.StopService(swap, containerID); err != nil {
						return &orchestrator.ResourceError{Operation: "stop before recreate", Resource: containerName, ID: containerID, Err: err}
					}
					if err := old.setAside(ctx, engine); err != nil {
						return fmt.Errorf("service %q: set the previous container aside: %w", n.name, err)
					}
					emit("recreating")
					id, err := engine.StartService(ctx, n.name, desired, stackName)
					if err != nil {
						return fmt.Errorf("service %q: %w", n.name, err)
					}
					mu.Lock()
					started = append(started, id)
					mu.Unlock()
					containerID = id
					break
				}
				emit("stopping")
				if err := engine.StopService(swap, containerID); err != nil {
					return &orchestrator.ResourceError{Operation: "stop before recreate", Resource: containerName, ID: containerID, Err: err}
				}
				n.begun = true
				if err := engine.RemoveService(swap, containerID); err != nil {
					return fmt.Errorf("service %q: remove before recreate: %w", n.name, err)
				}
				n.unmoored = len(n.carried) > 0
				emit("recreating")
				id, err := engine.StartService(swap, n.name, desired, stackName)
				if err != nil {
					var kept *orchestrator.KeptError
					n.unmoored = n.unmoored && !errors.As(err, &kept)
					return fmt.Errorf("service %q: %w", n.name, err)
				}
				n.unmoored = false
				mu.Lock()
				created = append(created, n.name)
				mu.Unlock()
				containerID = id

			default: // ActionCreate
				emit("creating")
				id, err := engine.StartService(ctx, n.name, desired, stackName)
				if err != nil {
					var kept *orchestrator.KeptError
					n.unmoored = n.unmoored && !errors.As(err, &kept)
					return fmt.Errorf("service %q: %w", n.name, err)
				}
				n.unmoored = false
				mu.Lock()
				started, created = append(started, id), append(created, n.name)
				mu.Unlock()
				containerID = id
			}

			if a := actions[n.name]; g.after != nil && (a == ActionCreate || a == ActionRecreate) {
				after := ctx
				if n.begun {
					after = swap
				}
				if err := g.after(after, n.name); err != nil {
					return err
				}
			}

			n.launchedID = containerID
			close(n.launched)
			n.slot = false
			<-slots
			if !n.needed {
				ctx = runCtx // it runs, and nothing that has begun waits for more
			}
			if n.waitCompletion && !n.waitReady {
				return waitSuccessfulExit(ctx, engine, containerID, n)
			}
			// Poll until the container is ready. An image HEALTHCHECK gates only
			// "healthy" edges; "ready" edges ignore it.
			if err := waitReady(ctx, engine, containerID, n.svc.HasHealthCheck(), n.name, emit); err != nil {
				return err
			}
			close(n.done)
			if n.imageHealth {
				if err := waitReady(ctx, engine, containerID, true, n.name, emit); err != nil {
					return err
				}
			}
			close(n.healthy)
			emit("ready")
			if n.waitCompletion {
				return waitSuccessfulExit(ctx, engine, containerID, n)
			}
			return nil
		}))
	}

	err := eg.Wait()
	// All workers can finish successfully while cancellation arrives after the
	// final readiness check. Do not turn that cancellation into success.
	if err == nil && ctx.Err() != nil {
		err = fmt.Errorf("deployment canceled after readiness: %w", ctx.Err())
		failures = append(failures, err)
	}
	if g.rollback && err == nil {
		// A service that failed softly fails the update as a whole.
		err = errors.Join(failures...)
	}
	for _, n := range g.nodes {
		if err != nil && n.unmoored {
			failures = append(failures, fmt.Errorf("service %q: %s is not attached to any container", n.name, orchestrator.DescribeVolumes(n.carried)))
		}
	}
	if down := g.down(); len(down) > 0 && !g.rollback {
		failures = append(failures, fmt.Errorf("left without a running container: %s", strings.Join(down, ", ")))
	}
	if err != nil && !g.rollback {
		// The old containers are gone, so the new ones are all the stack has.
		if len(created) > 0 {
			slices.Sort(created)
			failures = append(failures, fmt.Errorf("the new containers were left in place: %s", strings.Join(created, ", ")))
			for _, n := range g.nodes {
				if len(n.carried) > 0 && slices.Contains(created, n.name) {
					failures = append(failures, fmt.Errorf("service %q: %s", n.name, orchestrator.KeptMessage))
				}
			}
		}
		return errors.Join(failures...)
	}
	if err != nil {
		logger.Warn("deployment failed, tearing down started services", "err", err)
		teardownCtx, teardownCancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
		defer teardownCancel()
		// Creation order is prerequisite-first; remove dependents first.
		slices.Reverse(started)
		if err := teardown(teardownCtx, engine, started, nil); err != nil {
			failures = append(failures, &TeardownError{err})
		}
		return settle(ctx, engine, stackName, previous, errors.Join(failures...), g.undo)
	}
	if g.rollback {
		return settle(ctx, engine, stackName, previous, nil, nil)
	}
	if err := errors.Join(failures...); err != nil {
		return fmt.Errorf("partial deployment (successful services retained): %w", err)
	}
	return nil
}

// waitReady polls until the container is running, or healthy when hasHealthCheck.
func waitReady(ctx context.Context, engine orchestrator.Engine, containerID string, hasHealthCheck bool, name string, emit func(string)) error {
	pollStart := time.Now()
	var lastWaitEmit time.Time
	for {
		ready, err := engine.IsReady(ctx, containerID, hasHealthCheck)
		// Another service's failure cancels this read. Podman's client words
		// that as a request that failed, which is not the engine being away.
		if err != nil && ctx.Err() != nil {
			err = ctx.Err()
		}
		if err != nil {
			return fmt.Errorf("service %q readiness check: %w", name, err)
		}
		// A readiness response can race cancellation, including when an
		// engine returns success after the request was canceled.
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("service %q readiness check: %w", name, err)
		}
		if ready {
			return nil
		}
		elapsed := time.Since(pollStart)
		if elapsed >= 5*time.Second && time.Since(lastWaitEmit) >= 5*time.Second {
			emit(fmt.Sprintf("waiting (%s)", elapsed.Round(time.Second)))
			lastWaitEmit = time.Now()
		}
		select {
		case <-time.After(500 * time.Millisecond):
		case <-ctx.Done():
			return fmt.Errorf("service %q did not become ready: %w", name, ctx.Err())
		}
	}
}

var errBlockedBySoftFailure = errors.New("required dependency condition failed")

// Down queries the engine for all containers in the stack and stops + removes them.
// It does not require the config file — it relies solely on the dill.stack label.
type DownEngine interface {
	orchestrator.RemovalEngine
	ListStack(context.Context, string) ([]string, error)
}

// DownEvent reports an attempted capture or removal.
type DownEvent func(phase, name string, err error)

func Down(ctx context.Context, engine DownEngine, stackName string, prog Progress) error {
	return DownWithEvents(ctx, engine, stackName, prog, nil)
}

func DownWithEvents(ctx context.Context, engine DownEngine, stackName string, prog Progress, event DownEvent) error {
	return DownWithHookEvents(ctx, engine, stackName, nil, prog, nil, event)
}
func DownWithHookEvents(ctx context.Context, engine DownEngine, stackName string, order *RemovalOrder, prog Progress, prepare func(*orchestrator.RemovalIntent) (func() error, error), event DownEvent) error {
	names, err := engine.ListStack(ctx, stackName)
	if err != nil {
		return fmt.Errorf("listing stack %q: %w", stackName, err)
	}
	intent := &orchestrator.RemovalIntent{Stack: stackName}
	var errs []error
	for _, name := range names {
		captured, err := orchestrator.CaptureRemovalIntent(ctx, engine, stackName, []orchestrator.RemovalTarget{{Name: name}})
		if event != nil {
			event("capture", name, err)
		}
		if err != nil {
			// A failed capture of an unrecognized name could be a renamed
			// dependent. Without its service label no removals are safe to order.
			service := order.DeclaredService(name)
			if order != nil && service == "" {
				return errors.Join(errors.Join(errs...), err)
			}
			order.KeepPrerequisites(service)
			errs = append(errs, err)
			continue
		}
		if len(captured.DownHookDigests) > 0 {
			if intent.DownHookDigests == nil {
				intent.DownHookDigests = map[string]string{}
			}
			for id, d := range captured.DownHookDigests {
				intent.DownHookDigests[id] = d
			}
		}
		if len(captured.SharedNetworks) > 0 {
			if intent.SharedNetworks == nil {
				intent.SharedNetworks = map[string]string{}
			}
			maps.Copy(intent.SharedNetworks, captured.SharedNetworks)
		}
		intent.Resources = append(intent.Resources, captured.Resources...)
	}
	// Preserve legacy best-effort independent cleanup while never authorizing a
	// failed ownership target. All identities are captured before any mutation.
	order.SortResources(intent.Resources)
	if order == nil {
		// Without a recipe's edges, the engine's record of who shares whose
		// network decides. A recipe's order already has consumers first.
		orchestrator.ConsumersFirst(intent.Resources, intent.SharedNetworks)
	}
	var after func() error
	if prepare != nil {
		if len(errs) > 0 && len(intent.DownHookDigests) > 0 {
			return errors.Join(errs...)
		}
		after, err = prepare(intent)
		if err != nil {
			return errors.Join(errors.Join(errs...), err)
		}
		if len(errs) > 0 {
			after = nil
		}
	}
	// Job records go only with a removal that fully succeeded, hooks included.
	cleanup := func() error {
		removed, err := orchestrator.RemoveJobs(ctx, engine, stackName, true)
		for _, name := range removed {
			if event != nil {
				event("remove", name, nil)
			}
		}
		return err
	}
	finish := func() error {
		if after != nil {
			if err := after(); err != nil {
				return err
			}
		}
		if len(errs) > 0 {
			return nil
		}
		return cleanup()
	}
	errs = append(errs, removeIntent(ctx, engine, intent, order, prog, event, finish))
	return errors.Join(errs...)
}

// DownIntent applies only identities captured before the caller confirmed.
// It removes no network: its caller, a teardown, removes the stack's own.
func DownIntent(ctx context.Context, engine DownEngine, intent *orchestrator.RemovalIntent, order *RemovalOrder, prog Progress) error {
	return removeIntent(ctx, engine, intent, order, prog, nil, nil)
}

// removeIntent removes the containers of intent, then runs after if all went.
func removeIntent(ctx context.Context, engine DownEngine, intent *orchestrator.RemovalIntent, order *RemovalOrder, prog Progress, event DownEvent, after func() error) error {
	var errs []error
	for _, resource := range intent.Resources {
		name := resource.Name
		if err := order.Check(resource.Service); err != nil {
			errs = append(errs, err)
			if event != nil {
				event("retain", name, err)
			}
			continue
		}
		if prog != nil {
			prog(name, "removing")
		}
		err := intent.Remove(ctx, engine, resource)
		if event != nil {
			event("remove", name, err)
		}
		if err != nil {
			order.KeepPrerequisites(resource.Service)
			errs = append(errs, err)
		}
	}
	if len(errs) == 0 && after != nil {
		errs = append(errs, after())
	}
	return errors.Join(errs...)
}

// teardown stops and removes created container IDs during failure cleanup.
// prog is called with (name, "removing") for each container; pass nil to suppress.
func teardown(ctx context.Context, engine orchestrator.Engine, names []string, prog Progress) error {
	var errs []error
	for _, id := range names {
		if prog != nil {
			prog(id, "removing")
		}
		if err := orchestrator.RemoveContainer(ctx, engine, id, id); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// maybePull pulls the image based on the service's pullPolicy.
// sink.Begin/Done bracket the pull so the caller can render progress.
func maybePull(ctx context.Context, engine orchestrator.Engine, svc *config.Service, sink PullSink) error {
	pull := func() error {
		sink.Begin()
		defer sink.Done()
		return Pull(orchestrator.WithPlatform(ctx, svc.Platform), engine, svc.Image, sink)
	}
	switch svc.PullPolicy {
	case "always":
		return pull()
	case "never":
		return nil
	default: // "missing" is the default
		exists, err := engine.ImageExists(orchestrator.WithPlatform(ctx, svc.Platform), svc.ImageRef())
		if err != nil {
			return fmt.Errorf("checking image existence: %w", err)
		}
		if !exists {
			return pull()
		}
		logger.Debug("image already present, skipping pull", "image", svc.Image)
		return nil
	}
}

// detectCycles runs DFS from every node and returns an error on first cycle found.
func detectCycles(g *Graph) error {
	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	state := make(map[string]int, len(g.nodes))

	var dfs func(n *node) error
	dfs = func(n *node) error {
		switch state[n.name] {
		case visited:
			return nil
		case visiting:
			return fmt.Errorf("cycle detected involving service %q", n.name)
		}
		state[n.name] = visiting
		for _, dep := range n.deps {
			if err := dfs(dep); err != nil {
				return err
			}
		}
		state[n.name] = visited
		return nil
	}

	for _, n := range g.nodes {
		if err := dfs(n); err != nil {
			return err
		}
	}
	return nil
}
