package host_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// The mark alone holds a stack still, as when dill or a new state folder meets
// it: nothing starts it, and nothing deletes its data. It can still be stopped.
func TestMovingStackStaysDown(t *testing.T) {
	r := newUpRig(t, faultJobs, nil)
	r.up()
	engineCalls := func() []string {
		r.engine.mu.Lock()
		defer r.engine.mu.Unlock()
		return slices.DeleteFunc(slices.Clone(r.engine.log), func(call string) bool { return len(call) > 4 && call[:4] == "GET " })
	}
	mark := orchestrator.MoveMarkName("app")
	r.engine.mu.Lock()
	r.engine.base.volumes[mark] = map[string]string{orchestrator.MoveMarkLabel: "app", orchestrator.MoveLabel: "0123456789abcdef0123456789abcdef", orchestrator.MoveRoleLabel: "source", orchestrator.MoveHostLabel: "nas"}
	r.engine.mu.Unlock()
	r.engine.arm(0, "")
	plain := host.Request{Stack: "app", Timeout: r.request().Timeout}
	for name, change := range map[string]func(*host.Request){
		"up":      func(q *host.Request) { *q = r.request() },
		"start":   func(q *host.Request) { q.Action = host.Start },
		"restart": func(q *host.Request) { q.Action = host.Restart },
		"job": func(q *host.Request) {
			*q = r.request()
			q.Action, q.JobName, q.Recipe.ShipBinds, q.Timeout = host.Job, "before", false, 0
		},
		"recover":  func(q *host.Request) { q.Action, q.Recover = host.Recover, host.RecoverPrevious },
		"teardown": func(q *host.Request) { q.Action, q.DeleteVolumes = host.Teardown, true },
	} {
		request := plain
		change(&request)
		err := r.run(request)
		var refused *host.Error
		if !errors.As(err, &refused) || refused.Reason != host.ReasonStackMoving || refused.MoveID != "0123456789abcdef0123456789abcdef" {
			t.Errorf("%s: %v %s", name, err, detailOf(err))
		}
	}
	if changes := engineCalls(); len(changes) > 0 {
		t.Errorf("a refused request changed the engine: %v", changes)
	}
	down := plain
	down.Action = host.Down
	if err := r.run(down); err != nil {
		t.Fatalf("down: %v %s", err, detailOf(err))
	}
	if r.engine.base.volumes[mark] == nil {
		t.Error("down removed the mark")
	}
}
