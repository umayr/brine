package host_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// The mark alone holds a stack still, as when dill or a new state folder meets
// it: nothing starts it, and nothing deletes its data. It can still be stopped.
func TestMovingStackStaysDown(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, faultJobs, nil)
	r.up()
	engineCalls := func() []string {
		r.engine.mu.Lock()
		defer r.engine.mu.Unlock()
		return slices.DeleteFunc(slices.Clone(r.engine.log), func(call string) bool { return strings.HasPrefix(call, "GET ") || strings.HasPrefix(call, "HEAD ") })
	}
	mark := orchestrator.MoveMarkName("app")
	r.engine.mu.Lock()
	r.engine.base.volumes[mark] = map[string]string{orchestrator.MoveMarkLabel: "app", orchestrator.MoveLabel: "0123456789abcdef0123456789abcdef", orchestrator.MoveRoleLabel: "source", orchestrator.MoveHostLabel: "nas"}
	r.engine.mu.Unlock()
	r.engine.arm(0, "")
	with := func(action host.Action) host.Request {
		request := r.request()
		request.Action, request.Recipe.ShipBinds, request.Timeout = action, false, 0
		return request
	}
	job, teardown := with(host.Job), with(host.Teardown)
	job.JobName, teardown.DeleteVolumes = "before", true
	for _, request := range []host.Request{r.request(), with(host.Start), with(host.Restart), job, teardown,
		{Action: host.Recover, Stack: "app", Recover: host.RecoverPrevious}} {
		err := r.run(request)
		var refused *host.Error
		if !errors.As(err, &refused) || refused.Reason != host.ReasonStackMoving || refused.MoveID != "0123456789abcdef0123456789abcdef" {
			t.Errorf("%s: %v %s", request.Action, err, detailOf(err))
		}
	}
	if changes := engineCalls(); len(changes) > 0 {
		t.Errorf("a refused request changed the engine: %v", changes)
	}
	if err := r.run(host.Request{Action: host.Down, Stack: "app"}); err != nil {
		t.Fatalf("down: %v %s", err, detailOf(err))
	}
	if r.engine.base.volumes[mark] == nil {
		t.Error("down removed the mark")
	}
}
