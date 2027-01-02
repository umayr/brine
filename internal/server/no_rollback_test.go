//go:build linux || darwin

package server

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/testutil"
)

const (
	whyNoRollback  = `service "web" uses the network of "vpn"`
	saysNoRollback = "without rollback the old containers are not put back if it fails"
)

// routinePlanPage is the plan of a run's first item as its page reads it.
func routinePlanPage(t *testing.T, s *Server, id, run string) string {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/web/routines/"+id+"/runs/"+run+"/items/0", nil)
	for k, v := range bearer {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("the plan's page: %d %s", w.Code, w.Body.String())
	}
	return w.Body.String()
}

// A stack whose recipe cannot be rolled back does not block a routine started by
// hand: its plan is without, says so where it changes something, and is sent so.
func TestRoutineSaysThatAPlanHasNoRollback(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		action, verb, why string
		says              bool
	}{
		"deploy":              {action: routines.Deploy, why: whyNoRollback, says: true},
		"update":              {action: routines.Update, why: whyNoRollback, says: true},
		"nothing changes":     {action: routines.Deploy, verb: "none", why: whyNoRollback},
		"rollback":            {action: routines.Deploy},
		"restart has no such": {action: routines.Restart, why: whyNoRollback},
	} {
		s, d, host, tr := hostAutomationRig(t)
		host.images = &agentapi.PlanImages{}
		// A deploy that would change nothing is of a stack Brine has deployed.
		if c.action == routines.Update || c.verb != "" {
			running(t, d, host, tr)
		}
		host.noRollback, host.verb = c.why, c.verb
		id := saveSteps(t, s, step(tr, c.action))
		planned := planRoutine(t, s, id)
		if planned.State != routines.Planned || slices.Contains(planned.Items[0].Changes, saysNoRollback) != c.says {
			t.Errorf("%s plan: %+v", name, planned)
			continue
		}
		if c.action != routines.Restart && strings.Contains(routinePlanPage(t, s, id, planned.ID), "Without rollback") != c.says {
			t.Errorf("%s: the page says otherwise", name)
		}
		got := sendRoutine(t, s, id, planned)
		if got.State != routines.Done || host.applies != 1 || host.last.GetRollback() != (name == "rollback") {
			t.Errorf("%s: %v applies=%d %+v", name, itemStates(got), host.applies, host.last)
		}
	}
}

// A rollback that was reviewed and is gone when the item's turn comes is a
// change: nothing is sent. One that was not there at the review is none.
func TestRoutineSendsNoPlanThatLostItsRollback(t *testing.T) {
	t.Parallel()
	for name, atReview := range map[string]string{"lost": "", "reviewed without": whyNoRollback} {
		s, d, host, tr := hostAutomationRig(t)
		host.images = &agentapi.PlanImages{}
		running(t, d, host, tr)
		host.noRollback = atReview
		id := saveSteps(t, s, step(tr, routines.Stop), step(tr, routines.Deploy))
		planned := planRoutine(t, s, id)
		if planned.State != routines.Planned {
			t.Fatalf("%s plan: %+v", name, planned)
		}
		host.noRollback = whyNoRollback
		got := sendRoutine(t, s, id, planned)
		item := got.Items[1]
		if atReview != "" {
			if got.State != routines.Done || host.applies != 2 || host.last.GetRollback() {
				t.Errorf("%s: %v applies=%d", name, itemStates(got), host.applies)
			}
			continue
		}
		if item.State != routines.Refused || item.Reason != "plan_changed" || item.RequestID != "" || host.applies != 1 {
			t.Errorf("%s: %+v applies=%d", name, item, host.applies)
		}
		for _, rec := range records(t, s) {
			if rec.State == hostdeploy.StateReviewed {
				t.Errorf("%s leaves a review: %+v", name, rec)
			}
		}
	}
}

// Nobody reads the plan of a scheduled step, so the stack's setting decides: on,
// it is refused for the rollback; off, it goes without.
func TestScheduledRoutineKeepsTheStacksRollbackSetting(t *testing.T) {
	t.Parallel()
	for _, action := range []string{routines.Deploy, routines.Update} {
		s, d, host, tr := hostAutomationRig(t)
		host.images = &agentapi.PlanImages{}
		running(t, d, host, tr)
		go s.webhooks.RunTriggers(t.Context(), d)
		host.noRollback = whyNoRollback
		if got := scheduled(t, s, tr, action); got.State != routines.Refused || got.Reason != "rollback_unsupported" || host.applies != 0 {
			t.Errorf("%s with the setting on: %+v applies=%d", action, got, host.applies)
		}
		testutil.OK(t, s.Stacks.SetAutoRollback("example", false))
		if got := scheduled(t, s, tr, action); got.State != routines.Succeeded || host.applies != 1 || host.last.GetRollback() {
			t.Errorf("%s with the setting off: %+v applies=%d", action, got, host.applies)
		}
	}
}

// brinectl plans and deploys such a stack, and says that a failure is not undone.
func TestBrinectlSaysThatAPlanHasNoRollback(t *testing.T) {
	t.Parallel()
	rig := newBrinectlRig(t)
	rig.host.RollbackRefusal = whyNoRollback
	owner, _ := rig.login(rig.ownerToken)
	const said = "If it fails, the previous containers are not put back."
	rig.has(owner.run(0, "plan", "local/blog"), said)
	rig.has(owner.run(0, "plan", "local/blog", "--json"), `"rollback": false`)
	rig.has(owner.run(0, "deploy", "local/blog", "--yes"), said, "local/blog: deploy succeeded")
	if rig.host.Applies != 1 || rig.host.Applied.GetRequest().GetRollback() {
		t.Fatal(rig.host.Applies, rig.host.Applied.GetRequest())
	}
}
