package server

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
)

// The API's up, stop and down of a host stack plan and apply on the host, saved
// before they are sent, and what a person would have to read first is refused.
func TestAPILifecycleOfAHostStackRunsThroughTheHost(t *testing.T) {
	s, _, host, _ := hostAutomationRig(t)
	host.actions = []string{"up", "stop", "down"}
	hs := hostStacks{s}
	run := func(action string) (string, string, string) {
		r := httptest.NewRequest("POST", "/api/stacks/example/"+action, nil)
		out := hs.Run(r, "example", "owner", action)
		return out.Refused, out.Outcome, out.RequestID
	}
	for i, action := range []string{"up", "stop", "down"} {
		refused, outcome, id := run(action)
		if refused != "" || outcome != "success" || id == "" || host.applies != i+1 {
			t.Fatalf("%s: refused=%q outcome=%q id=%q applies=%d", action, refused, outcome, id, host.applies)
		}
	}
	if host.last.GetAction().String() != "DEPLOY_ACTION_DOWN" {
		t.Fatalf("last action: %v", host.last.GetAction())
	}
	recs := records(t, s)
	if len(recs) != 3 {
		t.Fatalf("records: %d", len(recs))
	}
	for _, rec := range recs {
		if rec.State != hostdeploy.StateRecorded || rec.Outcome != "succeeded" || !strings.HasPrefix(rec.Actor, "api: ") {
			t.Fatalf("record: %+v", rec)
		}
	}
	// An action the host does not list is refused and nothing is sent.
	host.actions = []string{"up"}
	if refused, _, _ := run("stop"); refused != "action_unavailable" || host.applies != 3 {
		t.Fatalf("unlisted stop: %q applies=%d", refused, host.applies)
	}
	// A stack that is gone is refused, and nothing is sent.
	if out := hs.Run(httptest.NewRequest("POST", "/", nil), "missing", "owner", "stop"); out.Refused == "" || host.applies != 3 {
		t.Fatalf("missing stack: %+v applies=%d", out, host.applies)
	}
}
