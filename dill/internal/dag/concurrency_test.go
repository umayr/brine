package dag

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

// startEngine counts StartService calls in flight. The service name is its ID.
type startEngine struct {
	enginetest.Empty
	mu              sync.Mutex
	inFlight, peak  int
	starts, removed []string
	start           func(context.Context, string) error
	ready           func(string) (bool, error)
}

func (e *startEngine) EnsureNetwork(context.Context, string) error { return nil }
func (e *startEngine) StartService(ctx context.Context, name string, _ *config.Service, _ string, _ orchestrator.StartOptions) (string, error) {
	e.mu.Lock()
	e.starts = append(e.starts, name)
	e.inFlight++
	e.peak = max(e.peak, e.inFlight)
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.inFlight--
		e.mu.Unlock()
	}()
	if e.start != nil {
		return name, e.start(ctx, name)
	}
	return name, nil
}
func (e *startEngine) IsReady(_ context.Context, id string, _ bool) (bool, error) {
	if e.ready != nil {
		return e.ready(id)
	}
	return true, nil
}
func (e *startEngine) StopService(context.Context, string) error { return nil }
func (e *startEngine) RemoveService(_ context.Context, id string) error {
	e.removed = append(e.removed, id)
	return nil
}
func (e *startEngine) started() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.starts)
}

func services(deps map[string][]string) map[string]*config.Service {
	out := map[string]*config.Service{}
	for name, d := range deps {
		out[name] = &config.Service{PullPolicy: "never", DependsOn: d}
	}
	return out
}

func runServices(ctx context.Context, t *testing.T, e orchestrator.Engine, timeout time.Duration, svcs map[string]*config.Service) <-chan error {
	t.Helper()
	g, err := Build(svcs)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- g.Run(ctx, Options{Engine: e, Stack: "s", Timeout: timeout})
	}()
	return done
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
		panic("unreachable")
	}
}

func TestRunDiamondStartsMiddleNodesConcurrentlyWithinLimit(t *testing.T) {
	t.Parallel()
	deps := map[string][]string{"root": nil}
	var middle []string
	for i := range maxConcurrentStarts + 2 {
		name := fmt.Sprintf("middle%d", i)
		middle = append(middle, name)
		deps[name] = []string{"root"}
	}
	deps["sink"] = middle
	entered, release := make(chan string, len(middle)), make(chan struct{})
	e := &startEngine{start: func(ctx context.Context, name string) error {
		if !slices.Contains(middle, name) {
			return nil
		}
		entered <- name
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	done := runServices(context.Background(), t, e, 10*time.Second, services(deps))
	// None returns before release, so these are all in flight together.
	for range maxConcurrentStarts {
		receive(t, entered)
	}
	select {
	case name := <-entered:
		t.Fatalf("%s started over the limit", name)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := receive(t, done); err != nil {
		t.Fatal(err)
	}
	starts := e.started()
	if e.peak != maxConcurrentStarts || len(starts) != len(deps) || starts[0] != "root" || starts[len(starts)-1] != "sink" {
		t.Fatalf("peak=%d starts=%v", e.peak, starts)
	}
}

func TestRunChainLongerThanLimit(t *testing.T) {
	t.Parallel()
	deps := map[string][]string{"s00": nil}
	want := []string{"s00"}
	for i := 1; i < 3*maxConcurrentStarts; i++ {
		name := fmt.Sprintf("s%02d", i)
		deps[name] = []string{want[i-1]}
		want = append(want, name)
	}
	e := &startEngine{}
	if err := receive(t, runServices(context.Background(), t, e, 10*time.Second, services(deps))); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(e.started(), want) {
		t.Fatalf("starts=%v", e.starts)
	}
}

func TestRunDependencyWaitersHoldNoSlot(t *testing.T) {
	t.Parallel()
	deps := map[string][]string{"root": nil, "free": nil, "after-free": {"free"}}
	for i := range 2 * maxConcurrentStarts {
		deps[fmt.Sprintf("waiter%d", i)] = []string{"root"}
	}
	independent := make(chan struct{})
	e := &startEngine{start: func(ctx context.Context, name string) error {
		switch name {
		case "after-free":
			close(independent)
		case "root":
			select {
			case <-independent:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}}
	if err := receive(t, runServices(context.Background(), t, e, 3*time.Second, services(deps))); err != nil {
		t.Fatal(err)
	}
}

// Peers that are only healthy once all have started must not deadlock.
func TestRunReadinessWaitHoldsNoSlot(t *testing.T) {
	t.Parallel()
	deps := map[string][]string{}
	for i := range maxConcurrentStarts + 2 {
		deps[fmt.Sprintf("peer%d", i)] = nil
	}
	e := &startEngine{}
	e.ready = func(string) (bool, error) { return len(e.started()) == len(deps), nil }
	if err := receive(t, runServices(context.Background(), t, e, 5*time.Second, services(deps))); err != nil {
		t.Fatal(err)
	}
}

func TestRunAbortStartsNoQueuedService(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"failure", "timeout", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			deps := map[string][]string{}
			for i := range maxConcurrentStarts + 3 {
				deps[fmt.Sprintf("s%d", i)] = nil
			}
			failure := errors.New("injected start failure")
			entered, fail := make(chan struct{}, len(deps)), make(chan struct{}, 1)
			e := &startEngine{start: func(ctx context.Context, _ string) error {
				entered <- struct{}{}
				select {
				case <-fail:
					return failure
				case <-ctx.Done():
					return ctx.Err()
				}
			}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			timeout := 10 * time.Second
			if mode == "timeout" {
				timeout = 300 * time.Millisecond
			}
			done := runServices(ctx, t, e, timeout, services(deps))
			for range maxConcurrentStarts {
				receive(t, entered)
			}
			want := context.DeadlineExceeded
			switch mode {
			case "failure":
				want = failure
				fail <- struct{}{}
			case "cancel":
				want = context.Canceled
				cancel()
			}
			if err := receive(t, done); !errors.Is(err, want) {
				t.Fatalf("got %v, want %v", err, want)
			}
			if got := e.started(); len(got) != maxConcurrentStarts {
				t.Fatalf("queued service started: %v", got)
			}
		})
	}
}

func TestRollbackRemovesDependentsFirst(t *testing.T) {
	t.Parallel()
	e := &startEngine{ready: func(id string) (bool, error) {
		if id == "web" {
			return false, errors.New("readiness failed")
		}
		return true, nil
	}}
	g, err := Build(services(map[string][]string{"db": nil, "api": {"db"}, "web": {"api"}}))
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Run(context.Background(), Options{Engine: e, Stack: "s", Timeout: 5 * time.Second, Rollback: true}); err == nil {
		t.Fatal("expected failure")
	}
	if !slices.Equal(e.removed, []string{"web", "api", "db"}) {
		t.Fatalf("removed=%v", e.removed)
	}
}

func (*startEngine) ProbeService(context.Context, string, *config.Service, string, orchestrator.StartOptions) error {
	return nil
}
func (*startEngine) RemoveProbes(context.Context, string) error { return nil }
