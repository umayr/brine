package fleet

import (
	"context"
	"testing"
	"time"

	"github.com/umayr/brine/internal/hosttest"
)

func TestSlowHostDoesNotBlockOthersAndIsReadOnce(t *testing.T) {
	t.Parallel()
	slow := hosttest.NewEngine("es", running("s"))
	slow.SetListDelay(time.Hour)
	arrived := make(chan struct{}, 4)
	slow.OnList = func() { arrived <- struct{}{} }
	f := testFleet(directory{host("alpha", "docker:a"), host("beta", "docker:b")},
		map[string]*hosttest.Engine{"alpha": slow, "beta": hosttest.NewEngine("ef", running("f"))})
	reads := make(chan HostRead, 4)
	watch := f.Watcher(func(_ context.Context, r HostRead) { reads <- r })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	watch.Pass(ctx)
	select {
	case r := <-reads:
		if r.Host.Name != "beta" || r.Err != nil {
			t.Fatalf("read: %s %v", r.Host.Name, r.Err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the other host was not read")
	}
	// The other host answering says nothing of how far the slow read has got.
	select {
	case <-arrived:
	case <-time.After(3 * time.Second):
		t.Fatal("the slow host was not read")
	}
	// A pass while the slow read runs starts no second one.
	watch.Pass(ctx)
	// Stopping does not wait for the slow read and reports nothing of it.
	cancel()
	watch.Wait()
	for len(reads) > 0 {
		if r := <-reads; r.Host.Name != "beta" {
			t.Error("a stopped watcher reported the slow host")
		}
	}
	if slow.Lists() != 1 {
		t.Errorf("the slow host was read %d times at once", slow.Lists())
	}
}

// The watcher asks the host every time: it is never given a kept reading.
func TestWatcherIsNeverGivenAKeptReading(t *testing.T) {
	t.Parallel()
	eng := hosttest.NewEngine("e", running("x"))
	f := testFleet(directory{host("alpha", "docker:a")}, map[string]*hosttest.Engine{"alpha": eng})
	var got []HostRead
	watch := f.Watcher(func(_ context.Context, r HostRead) { got = append(got, r) })
	watch.Pass(t.Context())
	watch.Wait()
	eng.SetDown(true)
	watch.Pass(t.Context())
	watch.Wait()
	if eng.Lists() != 2 || len(got) != 2 || got[0].Err != nil || got[1].Err == nil || got[1].Containers != nil {
		t.Errorf("%d lists, %+v", eng.Lists(), got)
	}
}

func TestHostWatcherReportsNoHostOfflineJustAfterStarting(t *testing.T) {
	t.Parallel()
	eng := hosttest.NewEngine("e", running("x"))
	eng.SetDown(true)
	f := testFleet(directory{host("alpha", "docker:a")}, map[string]*hosttest.Engine{"alpha": eng})
	calls := 0
	watch := f.Watcher(func(context.Context, HostRead) { calls++ })
	watch.started = time.Now()
	watch.Pass(t.Context())
	watch.Wait()
	if calls != 0 {
		t.Fatal("reported during the grace")
	}
	watch.started = time.Now().Add(-watchGrace)
	watch.Pass(t.Context())
	watch.Wait()
	if calls != 1 {
		t.Fatalf("after the grace: %d", calls)
	}
}

func TestHostWatcherRunStops(t *testing.T) {
	t.Parallel()
	f := testFleet(directory{host("alpha", "docker:a")}, map[string]*hosttest.Engine{"alpha": hosttest.NewEngine("e", running("x"))})
	ctx, cancel := context.WithCancel(t.Context())
	read := make(chan struct{}, 1)
	watch := f.Watcher(func(context.Context, HostRead) {
		select {
		case read <- struct{}{}:
		default:
		}
	})
	done := make(chan struct{})
	go func() { defer close(done); watch.Run(ctx, time.Millisecond) }()
	<-read
	cancel()
	<-done
}
