package dag

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

type lifecycleEngine struct {
	enginetest.Empty
	removed, stopped   []string
	stopErr, removeErr error
}

func (e *lifecycleEngine) StopService(_ context.Context, id string) error {
	e.stopped = append(e.stopped, id)
	return e.stopErr
}
func (e *lifecycleEngine) RemoveService(_ context.Context, id string) error {
	e.removed = append(e.removed, id)
	return e.removeErr
}
func (e *lifecycleEngine) EnsureNetwork(context.Context, string) error { return nil }
func (e *lifecycleEngine) StartService(context.Context, string, *config.Service, string, orchestrator.StartOptions) (string, error) {
	return "created-id", nil
}
func (e *lifecycleEngine) IsReady(context.Context, string, bool) (bool, error) {
	return false, errors.New("readiness failed")
}

type concurrentFailures struct {
	enginetest.Empty
	ready         sync.WaitGroup
	first, second error
}

func (e *concurrentFailures) EnsureNetwork(context.Context, string) error { return nil }
func (e *concurrentFailures) StartService(_ context.Context, name string, _ *config.Service, _ string, _ orchestrator.StartOptions) (string, error) {
	e.ready.Done()
	e.ready.Wait()
	if name == "one" {
		return "", e.first
	}
	return "", e.second
}
func TestRunRetainsConcurrentErrors(t *testing.T) {
	e := &concurrentFailures{first: errors.New("first failure"), second: errors.New("second cleanup failure")}
	e.ready.Add(2)
	g, _ := Build(map[string]*config.Service{"one": {PullPolicy: "never"}, "two": {PullPolicy: "never"}})
	err := g.Run(context.Background(), e, "stack", time.Second, nil, nil, func(string) PullSink { return discardSink{io.Discard} })
	if !errors.Is(err, e.first) || !errors.Is(err, e.second) {
		t.Fatalf("lost concurrent error: %v", err)
	}
}

func TestRunReturnsOriginalAndCleanupErrors(t *testing.T) {
	failure := errors.New("cleanup failure")
	e := &lifecycleEngine{stopErr: failure, removeErr: failure}
	g, _ := Build(map[string]*config.Service{"a": {PullPolicy: "never"}})
	g.Rollback(true)
	err := g.Run(context.Background(), e, "stack", time.Second, nil, nil, func(string) PullSink { return discardSink{io.Discard} })
	if !errors.Is(err, failure) || !strings.Contains(err.Error(), "readiness failed") || !strings.Contains(err.Error(), "created-id") {
		t.Fatalf("lost failure: %v", err)
	}
}

func (*lifecycleEngine) ProbeService(context.Context, string, *config.Service, string, orchestrator.StartOptions) error {
	return nil
}
func (*lifecycleEngine) RemoveProbes(context.Context, string) error { return nil }

func (*concurrentFailures) ProbeService(context.Context, string, *config.Service, string, orchestrator.StartOptions) error {
	return nil
}
func (*concurrentFailures) RemoveProbes(context.Context, string) error { return nil }
