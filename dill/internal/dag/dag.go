package dag

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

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
	old    *replaced     // with rollback: the container being replaced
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
		removed, err := RemoveJobsWhole(ctx, engine, stackName, true)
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
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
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
		err := RemoveWhole(ctx, engine, intent, resource)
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
