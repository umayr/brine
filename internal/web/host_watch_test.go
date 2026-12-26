package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hosttest"
)

func TestHostWatcherNeedsPairedHosts(t *testing.T) {
	t.Parallel()
	if (newHandler(t, Deps{})).HostWatcher(nil) != nil {
		t.Fatal("a watcher with paired hosts off")
	}
}

func TestAttentionShowsAProblemNoPageHasRead(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", unhealthy("sick"))
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	if body := rig.get("/attention").Body.String(); strings.Contains(body, "sick") || eng.Lists() != 0 {
		t.Fatalf("before the watcher: %d reads", eng.Lists())
	}
	watch := rig.handler.HostWatcher(nil)
	watch.Pass(t.Context())
	watch.Wait()
	body := rig.get("/attention").Body.String()
	for _, want := range []string{"sick", `href="/hosts/` + id + `/containers/`, "is unhealthy"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %s", want, body)
		}
	}
	if eng.Lists() != 1 {
		t.Errorf("reads: %d", eng.Lists())
	}
}

func TestSlowHostDoesNotBlockOthersAndIsReadOnce(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	slow := hosttest.NewEngine("es", running("s"))
	slow.SetListDelay(time.Hour)
	arrived := make(chan struct{}, 4)
	slow.OnList = func() { arrived <- struct{}{} }
	rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, slow)
	rig.pair("beta", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("ef", running("f")))
	reads := make(chan HostRead, 4)
	watch := rig.handler.HostWatcher(func(_ context.Context, r HostRead) { reads <- r })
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

func TestHostWatcherReportsNoHostOfflineJustAfterStarting(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", running("x"))
	eng.SetDown(true)
	rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	calls := 0
	watch := rig.handler.HostWatcher(func(context.Context, HostRead) { calls++ })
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
	rig := newGroupsRig(t)
	rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("e", running("x")))
	ctx, cancel := context.WithCancel(t.Context())
	read := make(chan struct{}, 1)
	watch := rig.handler.HostWatcher(func(context.Context, HostRead) {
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
