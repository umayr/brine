//go:build linux || darwin

package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/testutil"
)

// followed reads a request until it has the state.
func (rig *proposeRig) followed(token, id, state string) map[string]any {
	rig.t.Helper()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		got := rig.ok(token, "GET", "/api/stacks/local/app/requests/"+id, nil)
		if got["state"] == state {
			return got
		}
		if time.Now().After(end) {
			rig.t.Fatalf("not %s: %v", state, got)
		}
	}
}

func (rig *proposeRig) refusedWith(why, token, path string, body any) {
	rig.t.Helper()
	applied := rig.host.appliesNow()
	if w := rig.do(token, "POST", path, body); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "("+why+")") || rig.host.appliesNow() != applied {
		rig.t.Errorf("%s: %d %s, sent %d", why, w.Code, w.Body, rig.host.appliesNow()-applied)
	}
}

func TestAPlanIsAppliedOnceByItsIDAndFollowed(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	rig.host.outcome, rig.host.images, rig.host.existing = "succeeded", &agentapi.PlanImages{}, nil
	reads, plans, deploys := rig.limited("r", auth.RightRead, "app"), rig.limited("p", auth.RightPlan, "app"), rig.limited("d", auth.RightDeploy, "app")
	const planned, apply = "/api/stacks/local/app/plan", "/api/stacks/local/app/apply"
	plan := func() map[string]any {
		t.Helper()
		got := rig.ok(plans, "POST", planned, nil)
		if got["request_id"] == nil || got["rollback"] != true || got["up_to_date"] != false || got["plan"] == nil {
			t.Fatal(got)
		}
		return map[string]any{"request": got["request_id"]}
	}

	first := plan()
	if rig.host.appliesNow() != 0 {
		t.Fatal("a plan was sent")
	}
	if w := rig.do(plans, "POST", apply, first); w.Code != http.StatusForbidden {
		t.Fatal("a token that plans applied:", w.Code)
	}
	if got := rig.ok(reads, "GET", "/api/stacks/local/app/requests/"+first["request"].(string), nil); got["state"] != "planned" {
		t.Fatal(got)
	}
	if w := rig.do(reads, "GET", "/api/stacks/local/app/requests", nil); w.Code != 200 || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatal("a plan that was not sent is listed:", w.Body)
	}
	second := plan()
	rig.refusedWith("review_replaced", deploys, apply, first)
	testutil.OK(t, rig.stacks.WriteFile("app", "extra.pkl", "x = 1\n"))
	rig.refusedWith("files_changed", deploys, apply, second)

	// It answers while the request runs, and never sends one twice.
	gate := make(chan struct{})
	rig.host.gate = gate
	third := plan()
	w := rig.do(deploys, "POST", apply, third)
	// The answer does not wait for the host to have been sent the request.
	for end := time.Now().Add(10 * time.Second); rig.host.appliesNow() == 0 && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	if w.Code != http.StatusAccepted || rig.host.appliesNow() != 1 {
		t.Fatal(w.Code, w.Body)
	}
	id := third["request"].(string)
	rig.followed(reads, id, "running")
	rig.refusedWith("review_replaced", deploys, apply, third)
	close(gate)
	if got := rig.followed(reads, id, "ended"); got["outcome"] != "success" || got["actor"] != "api: token:d" || got["sent_at"] == nil {
		t.Fatal(got)
	}
	rig.refusedWith("review_replaced", deploys, apply, third)
	var listed []map[string]any
	w = rig.do(reads, "GET", "/api/stacks/local/app/requests", nil)
	if json.Unmarshal(w.Body.Bytes(), &listed) != nil || len(listed) != 1 || listed[0]["id"] != id {
		t.Fatal(w.Body)
	}

	// Nothing to change is no plan to apply.
	rig.host.verb = "none"
	if got := rig.ok(plans, "POST", planned, nil); got["up_to_date"] != true || got["request_id"] != nil {
		t.Fatal(got)
	}
	// An update's plan is sent the same way.
	rig.host.verb = "recreate"
	pulled := rig.ok(deploys, "POST", "/api/stacks/local/app/update/pull", map[string]any{"rollback": true})
	if w := rig.do(deploys, "POST", apply, map[string]any{"request": pulled["request_id"]}); w.Code != http.StatusAccepted {
		t.Fatal(w.Code, w.Body)
	}
	if got := rig.followed(reads, pulled["request_id"].(string), "ended"); got["action"] != "update" {
		t.Fatal(got)
	}
	if w := rig.do(reads, "GET", "/api/stacks/local/app/requests/absent", nil); w.Code != http.StatusNotFound {
		t.Fatal(w.Code, w.Body)
	}
}

// An answer that was lost is asked for, and never called a failure.
func TestALostAnswerIsUnconfirmedUntilTheHostSays(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	rig.host.outcome, rig.host.existing = "", nil
	token := rig.limited("d", auth.RightDeploy, "app")
	id := rig.ok(token, "POST", "/api/stacks/local/app/plan", nil)["request_id"].(string)
	if w := rig.do(token, "POST", "/api/stacks/local/app/apply", map[string]any{"request": id}); w.Code != http.StatusAccepted {
		t.Fatal(w.Code, w.Body)
	}
	if got := rig.followed(token, id, "unconfirmed"); got["outcome"] != nil {
		t.Fatal(got)
	}
	rig.host.mu.Lock()
	rig.host.status = "failed"
	rig.host.mu.Unlock()
	if got := rig.followed(token, id, "ended"); got["outcome"] != "failure" || got["reason"] != "execution_failed" {
		t.Fatal(got)
	}
}
