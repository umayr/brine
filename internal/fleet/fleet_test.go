package fleet

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
)

// directory is the hosts a test lists.
type directory []hosts.Host

func (d directory) List() []hosts.Host { return d }

func (d directory) Get(id string) (hosts.Host, bool) {
	for _, h := range d {
		if h.ID == id {
			return h, true
		}
	}
	return hosts.Host{}, false
}

func (d directory) Client(string) (agentapi.HostServiceClient, error) {
	return nil, hosts.ErrNotConnected
}

// host is a connected host with this engine, or with none known.
func host(id, engineID string) hosts.Host {
	h := hosts.Host{ID: id, Name: id, Connected: true}
	if engineID != "" {
		h.Description = &agentapi.DescribeResponse{Engine: &agentapi.EngineInfo{Id: engineID}}
	}
	return h
}

func running(name string) engine.ContainerInfo {
	return engine.ContainerInfo{Name: name, State: "running"}
}

// testFleet reads each host of dir from the engine of its ID.
func testFleet(dir directory, engines map[string]*hosttest.Engine) *Fleet {
	f := New(dir)
	f.Engine = func(id string) engine.Engine { return engines[id] }
	return f
}

// Not parallel: a change that another test makes ends the sharing of a read.
func TestOneReadAtATimeForAHost(t *testing.T) {
	eng := hosttest.NewEngine("e", running("web"))
	f := testFleet(directory{host("alpha", "docker:a")}, map[string]*hosttest.Engine{"alpha": eng})
	// The host answers only once all six wait for it, however late the last one
	// comes.
	f.Timeout = time.Minute
	var waiting atomic.Int32
	all := make(chan struct{})
	f.waiting = func() {
		if waiting.Add(1) == 6 {
			close(all)
		}
	}
	eng.OnList = func() {
		select {
		case <-all:
		case <-time.After(30 * time.Second):
			t.Errorf("%d of six waited for the read", waiting.Load())
		}
	}
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			val, err := f.Read(t.Context(), "alpha", KindContainers)
			if err != nil || len(val.([]engine.ContainerInfo)) != 1 {
				t.Errorf("read: %v %v", val, err)
			}
		})
	}
	wg.Wait()
	if eng.Lists() != 1 {
		t.Errorf("six at once made %d reads", eng.Lists())
	}
}

// Those who ask a host together share one read, and none is answered from
// before a change.
func TestSharedReadsAreSharedUntilAChange(t *testing.T) {
	eng := hosttest.NewEngine("e", running("web"))
	f := testFleet(directory{host("alpha", "docker:a")}, map[string]*hosttest.Engine{"alpha": eng})
	read := func(ctx context.Context) {
		t.Helper()
		if _, err := f.Read(ctx, "alpha", KindContainers); err != nil {
			t.Fatal(err)
		}
	}
	shared := engine.SharedRead(context.Background())
	for range 10 {
		read(shared)
	}
	if n := eng.Lists(); n != 1 {
		t.Errorf("ten pages made %d reads", n)
	}
	engine.Changed()
	read(shared)
	if n := eng.Lists(); n != 2 {
		t.Errorf("after a change: %d reads, want 2", n)
	}
	// A reader that decides something reads for itself.
	read(context.Background())
	if n := eng.Lists(); n != 3 {
		t.Errorf("an unshared read was answered from another: %d reads, want 3", n)
	}
	// A read that fails is not kept.
	engine.Changed()
	eng.SetDown(true)
	if _, err := f.Read(shared, "alpha", KindContainers); err == nil {
		t.Fatal("a down engine answered")
	}
	eng.SetDown(false)
	read(shared)
}

// A recent read of another engine, or of an engine not known then, is not
// reused.
func TestReuseNeedsTheSameKnownEngine(t *testing.T) {
	eng := hosttest.NewEngine("e", running("web"))
	dir := directory{host("alpha", "docker:a")}
	f := testFleet(dir, map[string]*hosttest.Engine{"alpha": eng})
	for i, tc := range []struct {
		engine string
		lists  int
	}{{"docker:a", 1}, {"docker:a", 1}, {"docker:b", 2}, {"", 3}, {"", 4}} {
		dir[0] = host("alpha", tc.engine)
		if _, err := f.ReadWithin(t.Context(), "alpha", KindContainers, time.Minute); err != nil {
			t.Fatal(err)
		}
		if n := eng.Lists(); n != tc.lists {
			t.Errorf("read %d, on engine %q: %d lists, want %d", i, tc.engine, n, tc.lists)
		}
	}
}
