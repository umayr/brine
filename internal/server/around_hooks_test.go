package server

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

func bothHooks() []*agentapi.PlannedHook {
	return []*agentapi.PlannedHook{
		{Phase: "beforeStop", Job: "save-world", Services: []string{"web"}},
		{Phase: "afterStart", Job: "open-doors", Services: []string{"web"}},
	}
}

func worldNotSaved() []*agentapi.DeployStep {
	return []*agentapi.DeployStep{{Kind: "exec", State: "failed", Cause: "job_failed", Resource: &agentapi.DeployResource{Kind: "job", Name: "save-world"}}}
}

// A stack with jobs around its stop: the plan lists them, and a failed
// beforeStop changed nothing, which the person who saw it can go ahead over.
func TestAStackWithBothHooks(t *testing.T) {
	t.Parallel()
	rig := newBrinectlRig(t)
	rig.host.Hooks = bothHooks()
	const stack = "/web/stacks/local/blog/host"
	submit := func(p principal, path string, form url.Values) string {
		t.Helper()
		w := rig.send(rig.submit(p, stack+path, form))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		return w.Body.String()
	}
	var request string
	for _, action := range []string{"stop", "restart"} {
		review := submit(rig.owner, "/plan", url.Values{"action": {action}})
		for _, line := range []string{"before the stop: save-world", "after the start: open-doors"} {
			if !strings.Contains(review, line) {
				t.Fatalf("%s: no %q in %s", action, line, review)
			}
		}
		request = rig.request(review)
	}

	rig.host.Outcome, rig.host.Reason = "failed", "job_failed"
	rig.host.Detail = `service "web": beforeStop job "save-world" failed: disk full`
	rig.host.Did = worldNotSaved()
	rig.host.Resources = []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "job", Name: "save-world"}, Verb: "run", State: "failed"}}
	record := func(p principal, id string) string {
		t.Helper()
		return rig.send(rig.as(p, false, "GET", stack+"/status?request="+id)).Body.String()
	}
	submit(rig.owner, "/apply", url.Values{"request": {request}, "take_over": {"on"}})
	testutil.Eventually(t, "the restart has failed", func() bool { return strings.Contains(record(rig.owner, request), "Restart failed, nothing changed") })
	shown := record(rig.owner, request)
	for _, part := range []string{"data-not-now=", "save-world failed", "Running save-world failed", "disk full"} {
		if !strings.Contains(shown, part) {
			t.Fatalf("no %q in %s", part, shown)
		}
	}
	if viewer := record(rig.session(t, "sso:viewer", auth.RoleViewer), request); strings.Contains(viewer, "data-not-now=") {
		t.Fatal("a viewer is offered to go ahead: ", viewer)
	}

	// Naming a service whose hook did not fail goes nowhere.
	applied := rig.host.Applies
	rig.send(rig.submit(rig.owner, stack+"/apply", url.Values{"request": {request}, "take_over": {"on"}, "stop_anyway": {"db"}}))
	if rig.host.Applies != applied {
		t.Fatal("sent: ", rig.host.Applied.GetStopAnyway())
	}
	submit(rig.owner, "/apply", url.Values{"request": {request}, "take_over": {"on"}, "stop_anyway": {"web"}})
	if rig.host.Applies != applied+1 {
		t.Fatal("not sent again")
	}
	if got := rig.host.Applied; !slices.Equal(got.GetStopAnyway(), []string{"web"}) || got.GetRequestId() == request {
		t.Fatalf("%v, request %s", got.GetStopAnyway(), got.GetRequestId())
	}
}

// A webhook's deploy that a beforeStop job ends has failed, and does not wait.
func TestAWebhookDeployThatABeforeStopEndsFails(t *testing.T) {
	t.Parallel()
	_, d, host, tr := hostAutomationRig(t)
	host.hooks, host.steps = bothHooks(), worldNotSaved()
	host.outcome, host.reason = "failed", "job_failed"
	before := host.appliesNow()
	got := run(d, tr, "failed")
	if got.Status == webhooks.StatusWaiting || got.Outcome != webhooks.OutcomeFailure || host.appliesNow() != before+1 {
		t.Fatalf("%+v, applies %d", got, host.appliesNow()-before)
	}
}
