package agenthost

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

func (f *fakeDeployer) WatchJobs(ctx context.Context) error {
	if f.watch != nil {
		return f.watch(ctx)
	}
	<-ctx.Done()
	return &host.Error{Reason: host.ReasonCancelled}
}

// watched is a Deployer that closes started once its jobs are watched.
func watched(started chan struct{}) *fakeDeployer {
	f := newFakeDeployer()
	f.watch = func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return &host.Error{Reason: host.ReasonCancelled}
	}
	return f
}

// keepOpen runs KeepOpen until the returned function, or the test, ends it, and
// waits for it as the agent does.
func keepOpen(t *testing.T, s *Service, open func(context.Context) (*Deploying, error), logf ...func(string, ...any)) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	log := t.Logf
	if len(logf) > 0 {
		log = logf[0]
	}
	over := make(chan struct{})
	go func() {
		defer close(over)
		KeepOpen(ctx, s, open, log)
	}()
	stop = sync.OnceFunc(func() {
		cancel()
		select {
		case <-over:
		case <-time.After(10 * time.Second):
			t.Error("KeepOpen did not end with the agent")
		}
	})
	t.Cleanup(stop)
	return stop
}

// Not parallel: it shortens the pauses.
func TestTheJobWatcherRunsWhileTheAgentServes(t *testing.T) {
	first, most := watchRetryFirst, watchRetryMax
	watchRetryFirst, watchRetryMax = time.Millisecond, 4*time.Millisecond
	defer func() { watchRetryFirst, watchRetryMax = first, most }()

	const value = "made-up-value-5150"
	ends := []error{
		&host.Error{Reason: host.ReasonStateUnavailable, Detail: value},
		&host.Error{Reason: host.ReasonStateUnavailable},
		errors.New(value),
		nil,
	}
	var starts, running atomic.Int32
	watching, release := make(chan struct{}), make(chan struct{})
	fake := newFakeDeployer()
	fake.watch = func(ctx context.Context) error {
		n := int(starts.Add(1))
		if n <= len(ends) {
			return ends[n-1]
		}
		running.Add(1)
		defer running.Add(-1)
		close(watching)
		<-ctx.Done()
		// It takes a moment to end, and is waited for.
		<-release
		return &host.Error{Reason: host.ReasonCancelled}
	}
	var mu sync.Mutex
	var lines []string
	_, _, service := connect(t)
	stop := keepOpen(t, service, func(context.Context) (*Deploying, error) {
		return &Deploying{Deployer: fake, Snapshots: t.TempDir()}, nil
	}, func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, fmt.Sprintf(format, args...))
	})
	select {
	case <-watching:
	case <-time.After(5 * time.Second):
		t.Fatal("it was not started again: ", starts.Load())
	}
	stopped := make(chan struct{})
	go func() { defer close(stopped); stop() }()
	select {
	case <-stopped:
		t.Fatal("the agent did not wait for the watcher")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-stopped
	if running.Load() != 0 || starts.Load() != int32(len(ends)+1) {
		t.Fatal(running.Load(), starts.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	const again = "the runs of jobs are not followed for now, and this is tried again: "
	want := []string{"deploying is available", again + "dill host: state_unavailable", again + "an unexpected error", again + "it ended"}
	if !slices.Equal(lines, want) || strings.Contains(strings.Join(lines, " "), value) {
		t.Fatalf("%q", lines)
	}
}
