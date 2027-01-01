// Package dag carries a deployment out on the engine: it starts, replaces and
// waits for services in dependency order, and puts them back after a failure. It
// must not decide what has to change: its caller gives each service an Action,
// from the plan. Start at Build and Graph.Run.
package dag

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime/debug"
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
	fresh  bool          // this run started it, and it has an afterStart hook
	old    *replaced     // with rollback: the container being replaced
	ended  chan struct{} // closed once it has failed, softly or not
}

// Graph is a validated dependency graph of services.
type Graph struct {
	preflighted bool // Preflight passed
	nodes       []*node
	index       map[string]*node
}

// Options is what a graph is checked and run with. A function that is nil is
// not called.
type Options struct {
	Engine   orchestrator.Engine
	Stack    string
	Timeout  time.Duration
	Actions  map[string]Action // by service
	Start    orchestrator.StartOptions
	Progress Progress
	PullSink MakePullSink // nil, or one that returns nil, discards what pulls say
	// RecoverPanics makes a panic in a goroutine its error.
	RecoverPanics bool

	// BeforeChange is called by Preflight after its pulls and checks,
	// immediately before its first change to the stack, and AlsoProbe after its
	// own probes, for what else needs a container to be checked.
	BeforeChange func(context.Context) error
	AlsoProbe    func(context.Context) error

	// BeforeAction is called before a service's container is acted on, and
	// AfterStart when it has been created and started, before it is waited for.
	BeforeAction func(context.Context, string, Action) error
	AfterStart   func(context.Context, string) error
	// Started is told, when the run is over, of each service with an afterStart
	// hook whose container the run started and saw ready: also of one it put
	// back. It is not called for one that ran already.
	Started func(service string)
	// Check is called once every service is ready, before a previous container
	// is removed. Its error fails the run, which with Rollback puts the
	// previous containers back.
	Check func(context.Context) error
	// StackNetwork makes Run create the network named after the stack also when
	// none of the graph's services joins it, for jobs and saves.
	StackNetwork bool
	// NetworkOwners has the container IDs that owners of a shared network must
	// still have when they are replaced.
	NetworkOwners map[string]string

	// Rollback makes Run keep each container it replaces, renamed and stopped,
	// until the whole run is ready, and put them all back if it is not. The
	// caller must refuse what cannot be put back: network owners and their
	// consumers, jobs and removals.
	Rollback bool
	// Undo is called when a run with Rollback has failed, after the containers
	// it created are removed and before a previous one is started again: what
	// the caller changed for the new containers goes back here.
	Undo func(context.Context) error
	// TakeOver are containers Dill did not make that give way to services this
	// run creates, in the order they started. It needs Rollback.
	TakeOver []Taken
	// Made are the containers the take-over creates. All are removed before a
	// previous container goes back.
	Made []Made

	// ObserveFirst names services whose previous container, with Rollback, is
	// noted before BeforeAction, which may stop it.
	ObserveFirst map[string]bool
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

// PanicError is a recovered panic. It does not keep the value, which can hold
// configuration.
type PanicError struct{}

func (*PanicError) Error() string { return "internal panic" }

// Recover turns a panic of a service's work into *err, and logs where it
// happened. It is for deferring in a goroutine.
func Recover(service string, err *error) {
	if value := recover(); value != nil {
		logger.Error("recovered a panic", "service", service, "type", fmt.Sprintf("%T", value), "trace", string(debug.Stack()))
		*err = &PanicError{}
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

// Pull pulls a service's image, telling its sink.
func (o Options) Pull(ctx context.Context, service string, svc *config.Service) error {
	if o.PullSink != nil {
		if sink := o.PullSink(service); sink != nil {
			sink.Begin()
			defer sink.Done()
			return Pull(ctx, o.Engine, svc.Image, svc.Platform, sink)
		}
	}
	return Pull(ctx, o.Engine, svc.Image, svc.Platform, io.Discard)
}

// pullAsConfigured pulls the image if the service's pullPolicy says so.
func (o Options) pullAsConfigured(ctx context.Context, service string, svc *config.Service) error {
	switch svc.PullPolicy {
	case "always":
		return o.Pull(ctx, service, svc)
	case "never":
		return nil
	default: // "missing" is the default
		exists, err := o.Engine.ImageExists(ctx, svc.ImageRef(), svc.Platform)
		if err != nil {
			return fmt.Errorf("checking image existence: %w", err)
		}
		if !exists {
			return o.Pull(ctx, service, svc)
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
