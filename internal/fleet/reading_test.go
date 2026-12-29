package fleet

import (
	"testing"
	"time"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
)

// A reading is known, out of date or unknown, and an unknown one has no list.
func TestContainersSaysWhatAReadingIsGoodFor(t *testing.T) {
	t.Parallel()
	eng := hosttest.NewEngine("e", running("web"))
	f := testFleet(directory{host("alpha", "docker:a")}, map[string]*hosttest.Engine{"alpha": eng})
	now := time.Now()
	f.Now = func() time.Time { return now }
	read := func() {
		t.Helper()
		_, _ = f.Read(t.Context(), "alpha", KindContainers)
	}
	expect := func(when string, state State, rows int, why Failure) {
		t.Helper()
		r := f.Containers("alpha")
		if r.State != state || len(r.Containers) != rows || (r.Containers == nil) != (state == Unknown) || r.At.IsZero() != (state == Unknown) || r.Why != why || r.FailedAt.IsZero() != (why == "") {
			t.Errorf("%s: %+v", when, r)
		}
	}
	expect("never read", Unknown, 0, "")
	eng.SetDown(true)
	read()
	expect("a first read that failed", Unknown, 0, ReadFailed)
	eng.SetDown(false)
	read()
	expect("read", Known, 1, "")
	now = now.Add(Fresh)
	expect("old", OutOfDate, 1, "")
	read()
	eng.SetDown(true)
	read()
	expect("a later read failed", OutOfDate, 1, ReadFailed)
	now = now.Add(Fresh)
	expect("an old failure", OutOfDate, 1, "")
	if !f.Failing("alpha") {
		t.Error("an old failure is forgotten")
	}
}

// A reading is used only for the engine the host has now: an engine unknown
// when it was read, or unknown now, is not guessed to be the same.
func TestContainersNeedsTheSameKnownEngine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		read, now string
		ok        bool
	}{{"docker:a", "docker:a", true}, {"docker:a", "docker:b", false}, {"", "docker:a", false}, {"docker:a", "", false}, {"", "", false}} {
		dir := directory{host("alpha", tc.read)}
		f := testFleet(dir, map[string]*hosttest.Engine{"alpha": hosttest.NewEngine("e", running("x"))})
		if _, err := f.Read(t.Context(), "alpha", KindContainers); err != nil {
			t.Fatal(err)
		}
		dir[0] = host("alpha", tc.now)
		r := f.Containers("alpha")
		_, _, kept := f.Kept("alpha", KindContainers)
		if (r.State == Known) != tc.ok || (r.Containers != nil) != tc.ok || kept != tc.ok {
			t.Errorf("read on %q, now %q: %+v, kept=%v", tc.read, tc.now, r, kept)
		}
		if f.ReadAt("alpha").IsZero() {
			t.Error("the time of the read is gone")
		}
	}
}

// Forgetting a host drops every kind of read of it, the failures too.
func TestForgetDropsAHostsReads(t *testing.T) {
	t.Parallel()
	eng := hosttest.NewEngine("e", running("x"))
	eng.SetResources(engine.ResourceInventory{Networks: []engine.NetworkResource{}})
	f := testFleet(directory{host("alpha", "docker:a")}, map[string]*hosttest.Engine{"alpha": eng})
	for _, k := range kinds {
		if _, err := f.Read(t.Context(), "alpha", k); err != nil {
			t.Fatal(k, err)
		}
	}
	eng.SetDown(true)
	_, _ = f.Read(t.Context(), "alpha", KindContainers)
	if !f.Failing("alpha") {
		t.Fatal("no failure to forget")
	}
	f.Forget("alpha")
	for _, k := range kinds {
		if _, _, ok := f.Kept("alpha", k); ok {
			t.Errorf("%s read kept", k)
		}
	}
	if f.Failing("alpha") || !f.ReadAt("alpha").IsZero() {
		t.Error("a failure or a read is kept")
	}
}

// Another engine than the one noted before drops what was read.
func TestNoteEngineDropsAReplacedEnginesReads(t *testing.T) {
	t.Parallel()
	f := testFleet(directory{host("alpha", "docker:a")}, map[string]*hosttest.Engine{"alpha": hosttest.NewEngine("e", running("x"))})
	val, err := f.Read(t.Context(), "alpha", KindContainers)
	if err != nil || len(val.([]engine.ContainerInfo)) != 1 {
		t.Fatal(val, err)
	}
	for _, tc := range []struct {
		engine         string
		replaced, kept bool
	}{{"docker:a", false, true}, {"", false, true}, {"docker:a", false, true}, {"docker:b", true, false}} {
		if got := f.NoteEngine("alpha", tc.engine); got != tc.replaced || f.ReadAt("alpha").IsZero() == tc.kept {
			t.Errorf("engine %q: replaced=%v, read at %v", tc.engine, got, f.ReadAt("alpha"))
		}
	}
}
