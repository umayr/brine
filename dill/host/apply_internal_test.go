package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

// A panic while a section holds the lock must not leave it held, or the
// recording of the panic would wait for ever with the stack locked.
func TestApplyLockReleasedByPanic(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	a := &applyRun{ev: &evaluated{}, out: newEmitter("id", nil), started: true}
	it := &item{res: ResourceResult{Resource: Resource{Kind: JobRun, Name: "migrate"}, Verb: VerbRun, State: ResourceNotAttempted}}
	a.items = []*item{it}
	a.byKey = map[string]*item{key(JobRun, "migrate"): it}
	a.jobIDs = map[string]string{"c1": "migrate"}
	a.pending = nil
	a.saveErr = nil
	a.started = false // nothing to journal in this test
	_, _ = a.waitJob(context.Background(), nil, "c1", func() (orchestrator.JobResult, error) { return orchestrator.JobResult{}, nil })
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
	_, _ = b.waitJob(context.Background(), nil, "c1", func() (orchestrator.JobResult, error) { return orchestrator.JobResult{Known: true, ExitCode: 3}, nil })
	if outcome, reason, _ := b.conclude(context.Background(), errors.New("job failed"), true, nil); outcome != OutcomeFailed || reason != ReasonJobFailed {
		t.Fatal(outcome, reason)
	}
}

// A read the engine does not answer is repeated only until the request's
// timeout has passed, whatever context it runs on.
func TestApplyRetryIsBounded(t *testing.T) {
	t.Parallel()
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

// A read that hangs is cut when the request's timeout has passed, and is the
// engine not answering, not the caller's cancel.
func TestApplyBoundedReads(t *testing.T) {
	t.Parallel()
	a := &applyRun{timeout: 50 * time.Millisecond}
	err := a.bounded(context.Background(), func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	var failure *Error
	if !errors.As(err, &failure) || failure.Reason != ReasonEngineUnavailable {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = a.bounded(ctx, func(ctx context.Context) error { return ctx.Err() })
	if !errors.Is(err, context.Canceled) {
		t.Fatal("the caller's cancel became", err)
	}
}

// After a write of the journal has failed, a step that has not begun does not
// begin, and the engine is not called: the resource stays as it was.
func TestApplyNoChangeAfterAFailedWrite(t *testing.T) {
	t.Parallel()
	it := &item{res: ResourceResult{Resource: Resource{Kind: Network, Name: "n"}, State: ResourceNotAttempted}}
	a := &applyRun{out: newEmitter(strings.Repeat("0", 32), nil), started: true, saveErr: errors.New("disk full"), byKey: map[string]*item{key(Network, "n"): it}}
	defer a.out.close()
	called := false
	err := a.ensure(context.Background(), Network, "n", func(context.Context) error {
		called = true
		return nil
	})
	if !errors.Is(err, errNotJournaled) || called || it.begun || it.res.State != ResourceNotAttempted {
		t.Fatal(err, called, it.begun, it.res.State)
	}
	// A step that had begun before the failure is not made to look unbegun.
	it.begun = true
	var started error
	a.with(func() { started = a.start(it) })
	if !errors.Is(started, errNotJournaled) || !it.begun {
		t.Fatal(started, it.begun)
	}
}

// The final record never says a step was interrupted when the process did not
// end: every begun step is given its state when the request is settled.
func TestSettleLeavesNoBegunStepUnsettled(t *testing.T) {
	t.Parallel()
	for _, outcome := range []Outcome{OutcomeFailed, OutcomeCancelled, OutcomeUnknown, OutcomeSucceeded} {
		a := &applyRun{}
		begun := &item{begun: true, res: ResourceResult{State: ResourceNotAttempted}}
		idle := &item{res: ResourceResult{State: ResourceNotAttempted}}
		a.items = []*item{begun, idle}
		var err error
		if outcome != OutcomeSucceeded {
			err = errors.New("x")
		}
		a.settle(err, outcome, ReasonEngineError, "text")
		if outcome != OutcomeSucceeded && idle.res.State != ResourceNotAttempted {
			t.Fatal(outcome, "an unbegun step was settled")
		}
		if begun.res.State == ResourceNotAttempted {
			t.Fatal(outcome, "a begun step stayed not attempted")
		}
		for _, rec := range a.records() {
			if rec.Reason == string(ReasonInterrupted) {
				t.Fatal(outcome, "the final record claims an interruption")
			}
		}
	}
}

// An incomplete rollback still says which containers are back.
func TestIncompleteRollbackSaysWhatIsBack(t *testing.T) {
	back := &item{res: ResourceResult{Resource: Resource{Service: "db"}, State: ResourceFailed}}
	missing := &item{res: ResourceResult{Resource: Resource{Service: "web"}, State: ResourceFailed}}
	a := &applyRun{items: []*item{back, missing}, byService: map[string]*item{"db": back, "web": missing}}
	a.settle(&core.RollbackError{Restored: []string{"db"}, Missing: []string{"web"}, Err: errors.New("x")}, OutcomeUnknown, ReasonEngineError, "text")
	if back.res.State != ResourceRestored || missing.res.State != ResourceFailed {
		t.Fatal(back.res.State, missing.res.State)
	}
}

// imageEngine answers only what a teardown asks of an image.
type imageEngine struct {
	enginetest.Empty
	removeErr error
}

func (imageEngine) LocalImageID(context.Context, string, string) (string, error) {
	return "sha256:one", nil
}
func (e imageEngine) RemoveImage(context.Context, string, bool) error { return e.removeErr }

// tearingDown is a run of a teardown of r, with what it removes by kind and name.
func tearingDown(t *testing.T, engine orchestrator.Engine, r *core.StackRemoval, items ...*item) *applyRun {
	r.Action, r.Stack = core.RemovalTeardown, "app"
	if r.Intent == nil {
		r.Intent = new(orchestrator.RemovalIntent)
	}
	r.Intent.Stack = "app"
	a := &applyRun{out: newEmitter(strings.Repeat("0", 32), nil), ev: &evaluated{}, engine: engine, removal: &removing{StackRemoval: r},
		byKey: map[string]*item{}, items: items, known: map[string]string{"one": "app-job"}}
	for _, it := range items {
		a.byKey[key(it.res.Resource.Kind, it.res.Resource.Name)] = it
	}
	t.Cleanup(a.out.close)
	return a
}

func leaving(kind ResourceKind, name string) *item {
	return &item{res: ResourceResult{Resource: Resource{Kind: kind, Name: name}, Verb: VerbRemove, State: ResourceNotAttempted}}
}

func (a *applyRun) tearDown(ctx context.Context) error {
	return a.removal.Run(ctx, a.engine, a.engine, removalSteps{a})
}

// A teardown whose image another stack's container still uses keeps it, as a
// network the engine keeps is kept: the request has not failed. Any other
// refusal of the engine is still a failure.
func TestTeardownKeepsAnImageInUse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		err       error
		state     ResourceState
		requestOK bool
	}{
		{"removed", nil, ResourceDone, true},
		{"in use", fmt.Errorf("removing image sha256:one: %w: %w", orchestrator.ErrImageKept, errors.New("image is in use by a container")), ResourceKept, true},
		{"refused", errors.New("removing image sha256:one: permission denied"), ResourceFailed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := leaving(Image, "busybox:1.37")
			a := tearingDown(t, imageEngine{removeErr: tc.err}, &core.StackRemoval{Images: []core.ImageRef{{Name: "busybox:1.37", ID: "sha256:one"}}}, it)
			err := a.tearDown(context.Background())
			if tc.requestOK != (err == nil) || it.res.State != tc.state {
				t.Fatalf("err = %v, state = %s", err, it.res.State)
			}
			if tc.state == ResourceKept && !strings.Contains(it.res.Detail, "in use") {
				t.Fatalf("the engine's reason was not kept: %q", it.res.Detail)
			}
		})
	}
}

// replacedEngine has another container of the name than the one reviewed.
type replacedEngine struct{ enginetest.Empty }

func (replacedEngine) InspectConfig(context.Context, string) (*orchestrator.LiveConfig, error) {
	return &orchestrator.LiveConfig{ID: "two", SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": "web"}}, nil
}

// While a container of the stack is left, no volume is touched, and each that
// was to be deleted is reported as kept.
func TestTeardownKeepsVolumesWhileAContainerIsLeft(t *testing.T) {
	t.Parallel()
	web, volume := leaving(Container, "app_web"), leaving(Volume, "app_data")
	// The engine panics at any change.
	a := tearingDown(t, replacedEngine{}, &core.StackRemoval{Owned: []orchestrator.Owned{{Kind: string(Volume), Name: "app_data"}},
		Intent: &orchestrator.RemovalIntent{Resources: []orchestrator.OwnedResource{{Name: "app_web", Service: "web", ID: "one"}}}}, web, volume)
	if err := a.tearDown(context.Background()); !errors.Is(err, orchestrator.ErrOwnershipConflict) || web.res.State != ResourceFailed {
		t.Fatal(err, web.res)
	}
	if volume.res.State != ResourceKept || !strings.Contains(volume.res.Detail, "not attempted") {
		t.Fatalf("%+v", volume.res)
	}
}

// startedEngine has containers that run. It panics if it is told to remove one.
type startedEngine struct{ enginetest.Empty }

func (startedEngine) InspectJob(context.Context, string) (orchestrator.JobState, error) {
	return orchestrator.JobState{ID: "one", Running: true}, nil
}
func (startedEngine) InspectConfig(context.Context, string) (*orchestrator.LiveConfig, error) {
	return &orchestrator.LiveConfig{ID: "two", SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": "web"}}, nil
}
func (startedEngine) ServiceStatus(context.Context, string) (*orchestrator.ContainerStatus, error) {
	return &orchestrator.ContainerStatus{State: "running"}, nil
}

func TestRmLeavesAContainerStartedSinceTheReview(t *testing.T) {
	t.Parallel()
	// The review reads the state of web once, and rm once more.
	review, err := core.ReviewRemoval(context.Background(), startedEngine{}, core.RemovalRequest{Action: core.RemovalStopped, Stack: "app",
		Config: &config.DillConfig{Services: map[string]*config.Service{"web": {}}}, Services: []string{"web"}})
	if err != nil {
		t.Fatal(err)
	}
	review.States = nil
	review.Jobs = []orchestrator.JobContainer{{Name: "app-job", ID: "one"}}
	web, job := leaving(Container, review.Intent.Resources[0].Name), leaving(Container, "app-job")
	a := tearingDown(t, startedEngine{}, review, web, job)
	a.removal.Action = core.RemovalStopped
	if err := a.tearDown(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, it := range a.items {
		if it.res.State != ResourceKept || it.res.Detail != "running, so rm leaves it" {
			t.Error(it.res)
		}
	}
}

// cancellingEngine cancels the run as its job container is removed.
type cancellingEngine struct {
	enginetest.Empty
	cancel context.CancelFunc
}

func (cancellingEngine) InspectJob(context.Context, string) (orchestrator.JobState, error) {
	return orchestrator.JobState{ID: "one"}, nil
}
func (cancellingEngine) StopService(context.Context, string) error { return nil }
func (e cancellingEngine) RemoveJob(context.Context, string) error {
	e.cancel()
	return nil
}

// cancelledAtStop cancels the run as a container is stopped.
type cancelledAtStop struct{ cancellingEngine }

func (e cancelledAtStop) StopService(context.Context, string) error {
	e.cancel()
	return nil
}

func (cancelledAtStop) InspectConfig(_ context.Context, name string) (*orchestrator.LiveConfig, error) {
	return &orchestrator.LiveConfig{ID: name, SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": name}}, nil
}
func (e cancelledAtStop) RemoveService(ctx context.Context, _ string) error { return ctx.Err() }

// A container whose stop had begun as the cancel arrived is removed too, and
// the next one is not begun.
func TestCancelledDownFinishesTheContainerItIsAt(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	one, two := leaving(Container, "one"), leaving(Container, "two")
	a := tearingDown(t, cancelledAtStop{cancellingEngine{cancel: cancel}}, &core.StackRemoval{Intent: &orchestrator.RemovalIntent{
		Resources: []orchestrator.OwnedResource{{Name: "one", Service: "one", ID: "one"}, {Name: "two", Service: "two", ID: "two"}}}}, one, two)
	a.known = map[string]string{"one": "one", "two": "two"}
	if err := a.tearDown(ctx); !errors.Is(err, context.Canceled) || one.res.State != ResourceDone || two.res.State != ResourceNotAttempted {
		t.Error(err, one.res, two.res)
	}
}

// A restart that stops for a cancel while stopping has not succeeded either.
func TestRestartStoppedByACancelHasNotSucceeded(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	it := &item{res: ResourceResult{Resource: Resource{Kind: Container, Name: "app_web"}, Verb: VerbRecreate, State: ResourceNotAttempted}}
	a := &applyRun{out: newEmitter(strings.Repeat("0", 32), nil), stack: "app", ev: &evaluated{},
		engine: cancelledAtStop{cancellingEngine{cancel: cancel}}, items: []*item{it},
		byKey: map[string]*item{key(Container, "app_web"): it}, known: map[string]string{"one": "app_web"}, created: map[string]bool{"one": true},
		starting: &starting{names: []string{"web"}, selected: map[string]*config.Service{"web": {ContainerName: "app_web"}}, ids: map[string]string{"app_web": "one"}, restart: map[string]bool{"web": true}}}
	t.Cleanup(a.out.close)
	if stopped, err := a.stopForRestart(ctx); !errors.Is(err, context.Canceled) || !slices.Equal(stopped, []string{"web"}) {
		t.Error(stopped, err)
	}
}

// A teardown that stops for a cancel says so, so that it cannot end as
// succeeded, and changes nothing after it.
func TestTeardownStoppedByACancelHasNotSucceeded(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	// The last container is removed as the cancel arrives. The engine panics at
	// any other change.
	job, volume, tag, image := leaving(Container, "app-job"), leaving(Volume, "app_data"), leaving(Image, "dill/app/web:1"), leaving(Image, "busybox")
	a := tearingDown(t, cancellingEngine{cancel: cancel}, &core.StackRemoval{
		Jobs:   []orchestrator.JobContainer{{Name: "app-job", ID: "one"}},
		Owned:  []orchestrator.Owned{{Kind: string(Volume), Name: "app_data"}},
		Tags:   []orchestrator.KeptImage{{Ref: "dill/app/web:1"}},
		Images: []core.ImageRef{{Name: "busybox", ID: "sha256:one"}}}, job, volume, tag, image)
	if err := a.tearDown(ctx); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	var got []ResourceState
	for _, it := range a.items {
		got = append(got, it.res.State)
	}
	if !slices.Equal(got, []ResourceState{ResourceDone, ResourceKept, ResourceNotAttempted, ResourceNotAttempted}) {
		t.Error(got)
	}
}

// unansweredStop does not answer for the stop of a, and stops b only once that
// is known.
type unansweredStop struct {
	enginetest.Empty
	bStopping, aDone chan struct{}
	removed          []string
}

func (e *unansweredStop) InspectConfig(_ context.Context, name string) (*orchestrator.LiveConfig, error) {
	return &orchestrator.LiveConfig{ID: name, SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": name}}, nil
}
func (e *unansweredStop) StopService(_ context.Context, id string) error {
	if id == "a" {
		<-e.bStopping
		return context.DeadlineExceeded
	}
	close(e.bStopping)
	<-e.aDone
	return nil
}
func (e *unansweredStop) RemoveService(_ context.Context, id string) error {
	e.removed = append(e.removed, id)
	return nil
}

// Two containers of a down are stopped side by side. The result of one stop is
// not known, so the other container is not removed any more.
func TestDownRemovesNothingAfterAnUnknownStop(t *testing.T) {
	t.Parallel()
	one, two := leaving(Container, "a"), leaving(Container, "b")
	engine := &unansweredStop{bStopping: make(chan struct{}), aDone: make(chan struct{})}
	cfg := &config.DillConfig{Services: map[string]*config.Service{"a": {}, "b": {}}}
	live := &orchestrator.LiveConfig{SystemLabels: map[string]string{}}
	a := tearingDown(t, engine, &core.StackRemoval{Intent: &orchestrator.RemovalIntent{
		Resources: []orchestrator.OwnedResource{{Name: "a", Service: "a", ID: "a"}, {Name: "b", Service: "b", ID: "b"}},
		Lives:     map[string]*orchestrator.LiveConfig{"a": live, "b": live}}}, one, two)
	a.removal.Action, a.removal.Config = core.RemovalDown, cfg
	a.known = map[string]string{"a": "a", "b": "b"}
	// The unknown result ends the run, which is when b's stop returns.
	var once sync.Once
	a.stop = func() { once.Do(func() { close(engine.aDone) }) }
	err := a.tearDown(context.Background())
	if !errors.Is(err, orchestrator.ErrHalted) || len(engine.removed) != 0 || one.res.State != ResourceUnknown ||
		two.res.State != ResourceFailed || !strings.Contains(two.res.Detail, "not known") {
		t.Error(err, engine.removed, one.res, two.res)
	}
}
