package dag

import (
	"context"
	"slices"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// outlastBound is how long what has begun may go on after its deployment
// failed, was cancelled or ran out of time, besides a stop's grace period.
const outlastBound = 2 * time.Minute

// Outlast returns a context for a change that must not be left half done: it
// ends only once ctx has been over for two minutes and grace.
func Outlast(ctx context.Context, grace time.Duration) (context.Context, context.CancelFunc) {
	out, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() {
		select {
		case <-out.Done():
		case <-time.After(outlastBound + grace):
			cancel()
		}
	})
	return out, func() {
		stop()
		cancel()
	}
}

// Whole makes a change that must not be left half done: not at all once ctx is
// over, and otherwise on a context that outlasts it.
func Whole(ctx context.Context, grace time.Duration, change func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	whole, done := Outlast(ctx, grace)
	defer done()
	return change(whole)
}

// StopWhole stops a container, Whole.
func StopWhole(ctx context.Context, engine orchestrator.RemovalEngine, id string) error {
	live, _ := engine.InspectConfig(ctx, id) // only for its grace period
	return Whole(ctx, StopGrace(nil, live), func(ctx context.Context) error { return engine.StopService(ctx, id) })
}

// RemoveWhole stops and removes a container of intent, Whole.
func RemoveWhole(ctx context.Context, engine orchestrator.RemovalEngine, intent *orchestrator.RemovalIntent, r orchestrator.OwnedResource) error {
	live, _ := engine.InspectConfig(ctx, r.ID) // only for its grace period
	return Whole(ctx, StopGrace(nil, live), func(ctx context.Context) error { return intent.Remove(ctx, engine, r) })
}

// RemoveJobsWhole is [orchestrator.RemoveJobs], Whole.
func RemoveJobsWhole(ctx context.Context, engine orchestrator.RemovalEngine, stack string, stopRunning bool) (removed []string, err error) {
	err = Whole(ctx, StopGrace(nil, nil), func(ctx context.Context) error {
		removed, err = orchestrator.RemoveJobs(ctx, engine, stack, stopRunning)
		return err
	})
	return removed, err
}

// StopGrace is how long the engine may take to stop a container: the longest
// its recipe or the container itself gives it, and the engines' own ten seconds
// at least. Either may be nil.
func StopGrace(svc *config.Service, live *orchestrator.LiveConfig) time.Duration {
	seconds := int64(10)
	if svc != nil && svc.StopGracePeriod != nil {
		seconds = max(seconds, int64(*svc.StopGracePeriod))
	}
	if live != nil && live.StopTimeout != nil {
		seconds = max(seconds, int64(*live.StopTimeout))
	}
	return time.Duration(seconds) * time.Second
}

// Begun names services whose containers are stopped or gone already, for this
// deployment to start or create. They, and what they depend on, are seen
// through whatever else fails or cancels it. A BeforeAction function may call
// it for its own service.
func (g *Graph) Begun(services ...string) {
	for _, name := range services {
		if n := g.index[name]; n != nil {
			n.begun = true
		}
	}
}

// need marks what the services already begun depend on.
func (g *Graph) need() (any bool) {
	var visit func(*node)
	visit = func(n *node) {
		for _, dep := range n.deps {
			if !dep.needed {
				dep.needed = true
				visit(dep)
			}
		}
	}
	for _, n := range g.nodes {
		if n.begun {
			any = true
			visit(n)
		}
	}
	return any
}

// down lists the services whose container was stopped or removed and that none
// was started for.
func (g *Graph) down() []string {
	var out []string
	for _, n := range g.nodes {
		if n.begun && n.launchedID == "" {
			out = append(out, n.name)
		}
	}
	slices.Sort(out)
	return out
}
