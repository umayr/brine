package host

import (
	"context"
	"errors"
	"io"
	"net/url"
	"time"

	"github.com/umayr/dill/internal/orchestrator"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A panic while a section holds the lock must not leave it held, or the
// recording of the panic would wait for ever with the stack locked.
func TestApplyLockReleasedByPanic(t *testing.T) {
	a := &applyRun{}
	func() {
		defer func() { _ = recover() }()
		a.with(func() { panic("planted") })
	}()
	if !a.mu.TryLock() {
		t.Fatal("the lock stayed held")
	}
	a.mu.Unlock()
}

// with is the only place the lock is taken.
func TestApplyLockOnlyThroughWith(t *testing.T) {
	files, err := filepath.Glob("apply_*.go")
	if err != nil || len(files) == 0 {
		t.Fatal(err, files)
	}
	count := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		count += strings.Count(string(data), "a.mu.Lock()")
	}
	if count != 1 {
		t.Fatalf("%d places take the lock", count)
	}
}

// A panic inside the section that lists the resources is recorded and releases
// the stack. Before the first change that is a declined request.
func TestApplyPanicInBuild(t *testing.T) {
	a := &applyRun{ev: &evaluated{}}
	defer func() {
		if recover() == nil {
			t.Fatal("no panic")
		}
		if !a.mu.TryLock() {
			t.Fatal("the lock stayed held")
		}
		a.mu.Unlock()
	}()
	SetApplyHook(func(point string) {
		if point == "build" {
			panic("planted")
		}
	})
	defer SetApplyHook(nil)
	a.with(a.build)
}

// A job whose result the engine did not give is unknown, not failed.
func TestApplyUnknownJobResult(t *testing.T) {
	a := &applyRun{ev: &evaluated{}, out: newEmitter("id", nil), started: true}
	it := &item{res: ResourceResult{Resource: Resource{Kind: JobRun, Name: "migrate"}, Verb: VerbRun, State: ResourceNotAttempted}}
	a.items = []*item{it}
	a.byKey = map[string]*item{key(JobRun, "migrate"): it}
	a.jobIDs = map[string]string{"c1": "migrate"}
	a.pending = nil
	a.saveErr = nil
	a.started = false // nothing to journal in this test
	_, _ = a.waitJob(context.Background(), "c1", func() (orchestrator.JobResult, error) { return orchestrator.JobResult{}, nil })
	if it.res.State != ResourceUnknown {
		t.Fatal(it.res)
	}
	outcome, reason, _ := a.conclude(context.Background(), errors.New("job migrate outcome unknown"), true, nil)
	if outcome != OutcomeUnknown || reason == ReasonJobFailed {
		t.Fatal(outcome, reason)
	}
	// A known failure is a failure.
	b := &applyRun{ev: &evaluated{}, out: newEmitter("id", nil)}
	b.byKey = map[string]*item{key(JobRun, "migrate"): {res: ResourceResult{State: ResourceNotAttempted}}}
	b.jobIDs = map[string]string{"c1": "migrate"}
	_, _ = b.waitJob(context.Background(), "c1", func() (orchestrator.JobResult, error) { return orchestrator.JobResult{Known: true, ExitCode: 3}, nil })
	if outcome, reason, _ := b.conclude(context.Background(), errors.New("job failed"), true, nil); outcome != OutcomeFailed || reason != ReasonJobFailed {
		t.Fatal(outcome, reason)
	}
}

// A read the engine does not answer is repeated only until the request's
// timeout has passed, whatever context it runs on.
func TestApplyRetryIsBounded(t *testing.T) {
	a := &applyRun{started: true, readUntil: time.Now().Add(-time.Second)}
	calls := 0
	_, err := retried(a, context.Background(), func() (int, error) {
		calls++
		return 0, &url.Error{Op: "Get", URL: "http://engine", Err: io.EOF}
	})
	if err == nil || calls != 1 {
		t.Fatal(calls, err)
	}
	a.readUntil = time.Now().Add(2500 * time.Millisecond)
	calls = 0
	start := time.Now()
	retried(a, context.Background(), func() (int, error) {
		calls++
		return 0, &url.Error{Op: "Get", URL: "http://engine", Err: io.EOF}
	})
	if calls < 2 || time.Since(start) > 5*time.Second {
		t.Fatal(calls, time.Since(start))
	}
}
