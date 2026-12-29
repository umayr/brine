package fleet

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
)

// withHere adds this machine to f, with the engine ID that id holds.
func withHere(f *Fleet, eng engine.Engine, id *string) *Fleet {
	f.Here = &Here{ID: "local", Engine: func() engine.Engine { return eng }, EngineID: func() string { return *id }, Timeout: 3 * time.Second}
	return f
}

func TestHereIsReadAsAHost(t *testing.T) {
	t.Parallel()
	eng, id := hosttest.NewEngine("here", running("web")), "docker:here"
	// Brine without paired hosts reads this machine too.
	f := withHere(New(nil), eng, &id)

	if r := f.Containers("local"); r.State != Unknown || r.Containers != nil {
		t.Errorf("before a read: %+v", r)
	}
	r, err := f.ReadContainers(t.Context(), "local")
	if err != nil || r.State != Known || len(r.Containers) != 1 || r.At.IsZero() {
		t.Fatalf("read: %+v %v", r, err)
	}
	// The rows are the caller's: changing them does not change what is kept.
	r.Containers[0].Name = "changed"
	if kept := f.Containers("local"); kept.State != Known || kept.Containers[0].Name != "web" || kept.At.IsZero() || kept.Why != "" {
		t.Errorf("kept: %+v", kept)
	}

	eng.SetDown(true)
	r, err = f.ReadContainers(t.Context(), "local")
	if err == nil || r.State != OutOfDate || r.Why != EngineDown || r.FailedAt.IsZero() || len(r.Containers) != 1 {
		t.Errorf("after a failed read: %+v %v", r, err)
	}

	// Another engine than the one read, or one not known, has no reading.
	for _, now := range []string{"docker:other", ""} {
		id = now
		if r := f.Containers("local"); r.State != Unknown || r.Containers != nil || r.Why != EngineDown {
			t.Errorf("engine %q: %+v", now, r)
		}
	}
}

// An engine that answers gives its rows also where its ID is not known, so that
// nothing can be kept of it.
func TestHereWithNoEngineID(t *testing.T) {
	t.Parallel()
	eng, id := hosttest.NewEngine("here", running("web")), ""
	f := withHere(New(nil), eng, &id)
	if r, err := f.ReadContainers(t.Context(), "local"); err != nil || r.State != Known || len(r.Containers) != 1 {
		t.Fatalf("read: %+v %v", r, err)
	}
	if r := f.Containers("local"); r.State != Unknown {
		t.Errorf("kept: %+v", r)
	}
	eng.SetDown(true)
	if r, err := f.ReadContainers(t.Context(), "local"); err == nil || r.State != Unknown || r.Containers != nil || r.Why != EngineDown {
		t.Errorf("after a failed read: %+v %v", r, err)
	}
}

// This machine has its own limit, longer than a paired host's, and a caller that
// stops waiting does not end the read.
func TestHereHasItsOwnTimeLimit(t *testing.T) {
	t.Parallel()
	eng, id := hosttest.NewEngine("here", running("web")), "docker:here"
	f := withHere(New(nil), eng, &id)
	f.Timeout = time.Millisecond
	eng.SetListDelay(100 * time.Millisecond)
	if r, err := f.ReadContainers(t.Context(), "local"); err != nil || r.State != Known {
		t.Fatalf("a slow read within the limit: %+v %v", r, err)
	}
	gone, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	if _, err := f.ReadContainers(gone, "local"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a caller that stopped waiting: %v", err)
	}
	// The read that was left still runs, so the limit is another fleet's.
	short := withHere(New(nil), eng, &id)
	short.Here.Timeout = time.Millisecond
	eng.SetListDelay(time.Hour)
	if r, err := short.ReadContainers(t.Context(), "local"); err == nil || r.Why != TimedOut {
		t.Errorf("past the limit: %+v %v", r, err)
	}
}

// ctxEngine records whether its last list was a shared read.
type ctxEngine struct {
	*hosttest.Engine
	shared *bool
}

func (e ctxEngine) ListContainers(ctx context.Context) ([]engine.ContainerInfo, error) {
	*e.shared = engine.IsSharedRead(ctx)
	return e.Engine.ListContainers(ctx)
}

// This machine's engine shares reads with the pages that read it directly, so a
// read for a page that only shows asks it to.
func TestHereReadKeepsTheSharedMark(t *testing.T) {
	t.Parallel()
	shared, id := false, ""
	f := withHere(New(nil), ctxEngine{hosttest.NewEngine("here"), &shared}, &id)
	for _, want := range []bool{true, false} {
		ctx := t.Context()
		if want {
			ctx = engine.SharedRead(ctx)
		}
		if _, err := f.Read(ctx, "local", KindContainers); err != nil || shared != want {
			t.Errorf("shared = %v, want %v (%v)", shared, want, err)
		}
	}
}

// This machine has a sampler of its own: a watcher that told of it too would
// repeat its alerts and restarts.
func TestWatcherNeverReadsHere(t *testing.T) {
	t.Parallel()
	here, id := hosttest.NewEngine("here", running("mine")), "docker:here"
	f := withHere(testFleet(directory{host("alpha", "docker:a")}, map[string]*hosttest.Engine{"alpha": hosttest.NewEngine("e", running("x"))}), here, &id)
	var told []string
	watch := f.Watcher(func(_ context.Context, r HostRead) { told = append(told, r.Host.ID) })
	for range 3 {
		watch.Pass(t.Context())
		watch.Wait()
	}
	if len(told) != 3 || told[0] != "alpha" || told[1] != "alpha" || told[2] != "alpha" || here.Calls() != 0 {
		t.Errorf("told of %v, this machine asked %d times", told, here.Calls())
	}
}

// failingList is an engine whose list fails as told.
type failingList struct {
	*hosttest.Engine
	err error
}

func (e failingList) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	return nil, e.err
}

// What an agent takes as its engine not answering is taken so of this machine,
// and of no paired host, whose agent says so itself.
func TestWhatIsAnEngineThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	id := ""
	for _, tc := range []struct {
		err          error
		here, paired Failure
	}{
		{fmt.Errorf("list containers: %w", cerrdefs.ErrUnavailable), EngineDown, ReadFailed},
		{fmt.Errorf("list containers: %w", io.ErrUnexpectedEOF), EngineDown, ReadFailed},
		{context.DeadlineExceeded, TimedOut, TimedOut},
		{errors.New("something else"), ReadFailed, ReadFailed},
	} {
		eng := failingList{hosttest.NewEngine("e"), tc.err}
		f := withHere(New(directory{host("alpha", "docker:a")}), eng, &id)
		f.Engine = func(string) engine.Engine { return eng }
		for name, want := range map[string]Failure{"local": tc.here, "alpha": tc.paired} {
			if r, err := f.ReadContainers(t.Context(), name); err == nil || r.Why != want {
				t.Errorf("%s, %v: %q, want %q", name, tc.err, r.Why, want)
			}
			if r := f.Containers(name); r.Why != want {
				t.Errorf("%s, %v: kept %q, want %q", name, tc.err, r.Why, want)
			}
		}
	}
}

func TestEngineOfHereThatCannotBeReachedIsDown(t *testing.T) {
	t.Parallel()
	eng, err := engine.NewDockerEngineWithHost("unix:///nonexistent/brine-test.sock")
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	id := ""
	if r, err := withHere(New(nil), eng, &id).ReadContainers(t.Context(), "local"); err == nil || r.Why != EngineDown {
		t.Errorf("an engine that is not there: %q %v", r.Why, err)
	}
}

// The newest reading is had also without the engine's ID, until a read fails or
// another engine is known to have replaced the one that was read.
func TestLatestNeedsNoEngineID(t *testing.T) {
	t.Parallel()
	eng, id := hosttest.NewEngine("here", running("web")), ""
	f := withHere(New(nil), eng, &id)
	if rows, at, ok := f.Latest("local"); ok || rows != nil || !at.IsZero() {
		t.Errorf("before a read: %v %v %v", rows, at, ok)
	}
	for _, now := range []string{"", "docker:here"} {
		id = now
		if _, err := f.ReadContainers(t.Context(), "local"); err != nil {
			t.Fatal(err)
		}
		if rows, at, ok := f.Latest("local"); !ok || len(rows) != 1 || at.IsZero() {
			t.Errorf("engine %q: %v %v %v", now, rows, at, ok)
		}
	}
	id = "docker:other"
	if rows, at, ok := f.Latest("local"); ok || rows != nil || at.IsZero() {
		t.Errorf("replaced engine: %v %v %v", rows, at, ok)
	}
	id = "docker:here"
	eng.SetDown(true)
	if _, err := f.ReadContainers(t.Context(), "local"); err == nil {
		t.Fatal("a down engine answered")
	}
	if rows, at, ok := f.Latest("local"); ok || rows != nil || at.IsZero() {
		t.Errorf("after a failed read: %v %v %v", rows, at, ok)
	}
}

// Anew takes no earlier result, however recent.
func TestReadAnew(t *testing.T) {
	t.Parallel()
	eng, id := hosttest.NewEngine("here", running("web")), "docker:here"
	f := withHere(New(nil), eng, &id)
	shared := engine.SharedRead(t.Context())
	for range 3 {
		if _, err := f.ReadWithin(shared, "local", KindContainers, Anew); err != nil {
			t.Fatal(err)
		}
	}
	if n := eng.Lists(); n != 3 {
		t.Errorf("three reads made anew listed %d times", n)
	}
}
