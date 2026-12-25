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
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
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

func TestConsumersFirst(t *testing.T) {
	owner := orchestrator.OwnedResource{Name: "s_vpn", ID: "a"}
	web := orchestrator.OwnedResource{Name: "s_web", ID: "b"}
	deep := orchestrator.OwnedResource{Name: "s_deep", ID: "c"}
	other := orchestrator.OwnedResource{Name: "s_other", ID: "d"}
	resources := []orchestrator.OwnedResource{owner, other, web, deep}
	consumersFirst(resources, map[string]*orchestrator.LiveConfig{
		"b": {NetworkMode: "container:a"},
		"c": {NetworkMode: "container:s_web"},
		"d": {NetworkMode: "bridge"},
	})
	var got []string
	for _, r := range resources {
		got = append(got, r.Name)
	}
	if !slices.Equal(got, []string{"s_deep", "s_web", "s_vpn", "s_other"}) {
		t.Fatal(got)
	}
}

// With a recipe, the recipe's order stands: X depends on app, which uses vpn's
// network, so X goes first, then app, then vpn.
func TestOrderRemovalKeepsTheRecipe(t *testing.T) {
	cfg := &config.DillConfig{Services: map[string]*config.Service{
		"vpn": {Image: "i"},
		"app": {Image: "i", NetworkOwner: "vpn", DependsOn: []string{"vpn"}},
		"x":   {Image: "i", DependsOn: []string{"app"}},
	}}
	order, err := dag.NewRemovalOrder(cfg, "s")
	if err != nil {
		t.Fatal(err)
	}
	lives := map[string]*orchestrator.LiveConfig{"b": {NetworkMode: "container:a"}}
	resources := func() []orchestrator.OwnedResource {
		return []orchestrator.OwnedResource{{Name: "s_vpn", Service: "vpn", ID: "a"}, {Name: "s_app", Service: "app", ID: "b"}, {Name: "s_x", Service: "x", ID: "c"}}
	}
	names := func(rs []orchestrator.OwnedResource) []string {
		var out []string
		for _, r := range rs {
			out = append(out, r.Service)
		}
		return out
	}
	with := resources()
	orderRemoval(order, cfg, with, lives)
	if got := names(with); !slices.Equal(got, []string{"x", "app", "vpn"}) {
		t.Fatal("with a recipe", got)
	}
	// Found by its labels, the engine's record decides.
	without := resources()
	orderRemoval(nil, nil, without, lives)
	if got := names(without); got[0] != "app" || got[2] != "x" && got[1] != "x" {
		t.Fatal("without a recipe", got)
	}
}

// After a write of the journal has failed, a step that has not begun does not
// begin, and the engine is not called: the resource stays as it was.
func TestApplyNoChangeAfterAFailedWrite(t *testing.T) {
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

// imageEngine answers only what dropImages asks.
type imageEngine struct {
	enginetest.Empty
	removeErr error
}

func (imageEngine) LocalImageID(context.Context, string, string) (string, error) {
	return "sha256:one", nil
}
func (e imageEngine) RemoveImage(context.Context, string, bool) error { return e.removeErr }

// A teardown whose image another stack's container still uses keeps it, as a
// network the engine keeps is kept: the request has not failed. Any other
// refusal of the engine is still a failure.
func TestTeardownKeepsAnImageInUse(t *testing.T) {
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
			it := &item{res: ResourceResult{Resource: Resource{Kind: Image, Name: "busybox:1.37"}, Verb: VerbRemove, State: ResourceNotAttempted}}
			a := &applyRun{
				out:     newEmitter(strings.Repeat("0", 32), nil),
				engine:  imageEngine{removeErr: tc.err},
				removal: &removing{images: []imageRef{{Name: "busybox:1.37", ID: "sha256:one"}}},
				byKey:   map[string]*item{key(Image, "busybox:1.37"): it},
				items:   []*item{it},
			}
			defer a.out.close()
			err := a.dropImages(context.Background())
			if tc.requestOK != (err == nil) || it.res.State != tc.state {
				t.Fatalf("err = %v, state = %s", err, it.res.State)
			}
			if tc.state == ResourceKept && !strings.Contains(it.res.Detail, "in use") {
				t.Fatalf("the engine's reason was not kept: %q", it.res.Detail)
			}
		})
	}
}

// While a container of the stack is left, no volume is touched, and each that
// was to be deleted is reported as kept.
func TestTeardownKeepsVolumesWhileAContainerIsLeft(t *testing.T) {
	it := &item{res: ResourceResult{Resource: Resource{Kind: Volume, Name: "app_data"}, Verb: VerbRemove, State: ResourceNotAttempted}}
	a := &applyRun{
		out:     newEmitter(strings.Repeat("0", 32), nil),
		removal: &removing{owned: []orchestrator.Owned{{Kind: string(Volume), Name: "app_data"}}},
		byKey:   map[string]*item{key(Volume, "app_data"): it},
		items:   []*item{it},
	}
	defer a.out.close()
	// No engine is set: asking it anything would panic.
	if err := a.dropOwned(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	a.holdVolumes()
	if it.res.State != ResourceKept || !strings.Contains(it.res.Detail, "not attempted") {
		t.Fatalf("%+v", it.res)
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

// A restart that stops for a cancel while stopping has not succeeded either.
func TestRestartStoppedByACancelHasNotSucceeded(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	it := &item{res: ResourceResult{Resource: Resource{Kind: Container, Name: "app_web"}, Verb: VerbRecreate, State: ResourceNotAttempted}}
	a := &applyRun{out: newEmitter(strings.Repeat("0", 32), nil), stack: "app", ev: &evaluated{},
		engine: cancelledAtStop{cancellingEngine{cancel: cancel}}, items: []*item{it},
		byKey: map[string]*item{key(Container, "app_web"): it}, known: map[string]string{"one": "app_web"}, created: map[string]bool{"one": true},
		starting: &starting{names: []string{"web"}, selected: map[string]*config.Service{"web": {ContainerName: "app_web"}}, ids: map[string]string{"app_web": "one"}}}
	t.Cleanup(a.out.close)
	if stopped, err := a.stopForRestart(ctx); !errors.Is(err, context.Canceled) || !slices.Equal(stopped, []string{"web"}) {
		t.Error(stopped, err)
	}
}

// A teardown that stops for a cancel says so, wherever it stops, so that it
// cannot end as succeeded.
func TestTeardownStoppedByACancelHasNotSucceeded(t *testing.T) {
	planned := func(kind ResourceKind, name string) *item {
		return &item{res: ResourceResult{Resource: Resource{Kind: kind, Name: name}, Verb: VerbRemove, State: ResourceNotAttempted}}
	}
	run := func(removal *removing, items ...*item) *applyRun {
		a := &applyRun{out: newEmitter(strings.Repeat("0", 32), nil), removal: removal, byKey: map[string]*item{}, items: items}
		for _, it := range items {
			a.byKey[key(it.res.Resource.Kind, it.res.Resource.Name)] = it
		}
		t.Cleanup(a.out.close)
		return a
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	volume := planned(Volume, "app_data")
	owned := run(&removing{owned: []orchestrator.Owned{{Kind: string(Volume), Name: "app_data"}}}, volume)
	if err := owned.dropOwned(ctx, true); !errors.Is(err, context.Canceled) || volume.res.State != ResourceNotAttempted {
		t.Error("owned:", err, volume.res.State)
	}
	for name, removal := range map[string]*removing{
		"kept image": {tags: []orchestrator.KeptImage{{Ref: "dill/app/web:1"}}},
		"image":      {images: []imageRef{{Name: "busybox", ID: "sha256:one"}}},
	} {
		if err := run(removal).dropImages(ctx); !errors.Is(err, context.Canceled) {
			t.Error(name, err)
		}
	}
	// The last container is removed as the cancel arrives.
	ctx, cancel = context.WithCancel(context.Background())
	a := run(&removing{intent: &orchestrator.RemovalIntent{Stack: "app"}, jobs: []jobContainer{{Name: "app-job", ID: "one"}}}, planned(Container, "app-job"))
	a.engine = cancellingEngine{cancel: cancel}
	a.known, a.ev = map[string]string{"one": "app-job"}, &evaluated{}
	a.req.Request.Action = Teardown
	if err := a.remove(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Error("containers:", err)
	}
}
