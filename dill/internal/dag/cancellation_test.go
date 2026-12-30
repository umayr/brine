package dag

import (
	"context"
	"errors"
	"io"
	"net/url"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

type cancellationEngine struct {
	enginetest.Empty
	goodReady       chan struct{}
	requestStarted  chan struct{}
	requestCanceled chan struct{}
	cleanupErrors   []error
	removed         []string
}

func (e *cancellationEngine) EnsureNetwork(context.Context, string) error { return nil }
func (e *cancellationEngine) StartService(ctx context.Context, name string, _ *config.Service, _ string, _ orchestrator.StartOptions) (string, error) {
	switch name {
	case "good":
		return "good-id", nil
	case "blocked":
		select {
		case <-e.goodReady:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		close(e.requestStarted)
		<-ctx.Done()
		close(e.requestCanceled)
		return "", ctx.Err()
	case "failure":
		select {
		case <-e.requestStarted:
			return "", errors.New("injected sibling failure")
		case <-ctx.Done():
			return "", ctx.Err()
		}
	default:
		return "", errors.New("unexpected service")
	}
}
func (e *cancellationEngine) IsReady(context.Context, string, bool) (bool, error) {
	close(e.goodReady)
	return true, nil
}
func (e *cancellationEngine) StopService(ctx context.Context, _ string) error {
	e.checkCleanupContext(ctx)
	return ctx.Err()
}
func (e *cancellationEngine) RemoveService(ctx context.Context, id string) error {
	e.checkCleanupContext(ctx)
	e.removed = append(e.removed, id)
	return ctx.Err()
}
func (e *cancellationEngine) checkCleanupContext(ctx context.Context) {
	if err := ctx.Err(); err != nil {
		e.cleanupErrors = append(e.cleanupErrors, err)
	}
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) <= 0 || time.Until(deadline) > time.Minute {
		e.cleanupErrors = append(e.cleanupErrors, errors.New("cleanup must have an independent, bounded deadline"))
	}
}

type cancelReadyEngine struct {
	enginetest.Empty
	cancel     context.CancelFunc
	cleanupErr error
	removed    []string
}

func (e *cancelReadyEngine) EnsureNetwork(context.Context, string) error { return nil }
func (e *cancelReadyEngine) StartService(context.Context, string, *config.Service, string, orchestrator.StartOptions) (string, error) {
	return "created-immutable-id", nil
}
func (e *cancelReadyEngine) IsReady(context.Context, string, bool) (bool, error) {
	e.cancel()
	return true, nil
}
func (e *cancelReadyEngine) StopService(ctx context.Context, id string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("cleanup deadline missing")
	}
	return nil
}
func (e *cancelReadyEngine) RemoveService(ctx context.Context, id string) error {
	e.removed = append(e.removed, id)
	return e.cleanupErr
}

func TestRunCancellationRacingReadinessPreservesCleanupFailure(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cleanupErr := errors.New("remove denied")
	e := &cancelReadyEngine{cancel: cancel, cleanupErr: cleanupErr}
	g, err := Build(map[string]*config.Service{"web": {PullPolicy: "never"}})
	if err != nil {
		t.Fatal(err)
	}
	err = g.Run(ctx, Options{Engine: e, Stack: "stack", Timeout: time.Second, Rollback: true})
	if !errors.Is(err, context.Canceled) || !errors.Is(err, cleanupErr) {
		t.Fatalf("lost cancellation or cleanup failure: %v", err)
	}
	if len(e.removed) != 1 || e.removed[0] != "created-immutable-id" {
		t.Fatalf("cleanup targeted %v", e.removed)
	}
}

func TestRunCancellationAfterFinalReadinessCleansUp(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cleanupErr := errors.New("remove denied")
	e := &cancelReadyEngine{cancel: func() {}, cleanupErr: cleanupErr}
	g, err := Build(map[string]*config.Service{"web": {PullPolicy: "never"}})
	if err != nil {
		t.Fatal(err)
	}
	err = g.Run(ctx, Options{Engine: e, Stack: "stack", Timeout: time.Second, Rollback: true, Progress: func(_ string, status string) {
		if status == "ready" {
			cancel()
		}
	}})
	if !errors.Is(err, context.Canceled) || !errors.Is(err, cleanupErr) {
		t.Fatalf("lost cancellation or cleanup failure: %v", err)
	}
	if len(e.removed) != 1 || e.removed[0] != "created-immutable-id" {
		t.Fatalf("cleanup targeted %v", e.removed)
	}
}

type cancelPullEngine struct {
	*cancellationEngine
	cancel context.CancelFunc
	pulls  int
	starts []string
}

func (e *cancelPullEngine) ImageExists(context.Context, string, string) (bool, error) {
	return false, nil
}
func (e *cancelPullEngine) PullImage(ctx context.Context, _ string, _ orchestrator.PullOptions, _ io.Writer) error {
	e.pulls++
	e.cancel()
	return ctx.Err()
}
func (e *cancelPullEngine) StartService(ctx context.Context, name string, svc *config.Service, stack string, o orchestrator.StartOptions) (string, error) {
	e.starts = append(e.starts, name)
	return e.cancellationEngine.StartService(ctx, name, svc, stack, o)
}

// Images are resolved before anything starts, so a canceled pull changes nothing.
func TestCancelDuringPullStartsNothing(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := &cancelPullEngine{cancellationEngine: &cancellationEngine{goodReady: make(chan struct{})}, cancel: cancel}
	g, err := Build(map[string]*config.Service{
		"good":    {Image: "good", PullPolicy: "never"},
		"blocked": {Image: "blocked", PullPolicy: "missing", DependsOn: []string{"good"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	err = g.Run(ctx, Options{Engine: e, Stack: "stack", Timeout: time.Second})
	if !errors.Is(err, context.Canceled) || e.pulls != 1 || len(e.starts) != 0 || len(e.removed) != 0 {
		t.Fatalf("err=%v pulls=%d starts=%v removed=%v", err, e.pulls, e.starts, e.removed)
	}
}

func TestRunCancellationAndIndependentRollback(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"timeout", "parent cancellation", "sibling failure"} {
		t.Run(mode, func(t *testing.T) {
			engine := &cancellationEngine{goodReady: make(chan struct{}), requestStarted: make(chan struct{}), requestCanceled: make(chan struct{})}
			services := map[string]*config.Service{
				"good":    {Image: "image", PullPolicy: "never"},
				"blocked": {Image: "image", PullPolicy: "never"},
			}
			if mode == "sibling failure" {
				services["failure"] = &config.Service{Image: "image", PullPolicy: "never"}
			}
			g, err := Build(services)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			timeout := 3 * time.Second
			if mode == "timeout" {
				timeout = 200 * time.Millisecond
			}
			if mode == "parent cancellation" {
				go func() {
					select {
					case <-engine.requestStarted:
						cancel()
					case <-ctx.Done():
					}
				}()
			}
			err = g.Run(ctx, Options{Engine: engine, Stack: "test", Timeout: timeout, Rollback: true})
			if err == nil {
				t.Fatal("expected deployment failure")
			}
			select {
			case <-engine.requestCanceled:
			default:
				t.Fatal("blocked sibling was not cancelled")
			}
			if len(engine.cleanupErrors) != 0 {
				t.Fatalf("rollback contexts: %v", engine.cleanupErrors)
			}
			if len(engine.removed) != 1 || engine.removed[0] != "good-id" {
				t.Fatalf("rollback removed %v, want good-id", engine.removed)
			}
		})
	}
}

func (*cancellationEngine) ProbeService(context.Context, string, *config.Service, string, orchestrator.StartOptions) error {
	return nil
}
func (*cancellationEngine) RemoveProbes(context.Context, string) error { return nil }

func (*cancelReadyEngine) ProbeService(context.Context, string, *config.Service, string, orchestrator.StartOptions) error {
	return nil
}
func (*cancelReadyEngine) RemoveProbes(context.Context, string) error { return nil }

// readFailsWhenCanceled answers a canceled read as Podman's client does.
type readFailsWhenCanceled struct{ orchestrator.Engine }

func (readFailsWhenCanceled) IsReady(ctx context.Context, _ string, _ bool) (bool, error) {
	<-ctx.Done()
	return false, &url.Error{Op: "Get", URL: "http://d/json", Err: context.Cause(ctx)}
}

func TestReadinessCanceledByAnotherFailureIsNotTheEngineAway(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(orchestrator.ErrConditionFailed)
	err := waitReady(ctx, readFailsWhenCanceled{}, "id", true, "web", func(string) {})
	if !errors.Is(err, context.Canceled) || errors.As(err, new(*url.Error)) {
		t.Fatal(err)
	}
}

// readCut has the run end while a container is read.
type readCut struct {
	orchestrator.Engine
	end context.CancelFunc
}

func (e readCut) InspectConfig(ctx context.Context, _ string) (*orchestrator.LiveConfig, error) {
	e.end()
	<-ctx.Done()
	return nil, &url.Error{Op: "Get", URL: "http://d/json", Err: ctx.Err()}
}

// A service that fails ends the run, and with it the read of another that has
// not been changed yet.
func TestAReadCanceledByAnotherFailureIsNotTheEngineAway(t *testing.T) {
	t.Parallel()
	for name, observed := range map[string]bool{"before its change": false, "before its BeforeAction": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			n := &node{name: "web", svc: &config.Service{}}
			r := &run{Graph: &Graph{nodes: []*node{n}}, slots: make(chan struct{}, 1), ctx: ctx, through: ctx,
				Options: Options{Stack: "app", Engine: readCut{end: cancel}, Rollback: observed,
					Actions: map[string]Action{"web": ActionRecreate}, ObserveFirst: map[string]bool{"web": observed}}}
			if err := r.service(n); !errors.Is(err, context.Canceled) || orchestrator.Transport(err) {
				t.Fatal(err)
			}
		})
	}
}
