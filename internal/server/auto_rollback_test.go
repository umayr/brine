//go:build linux || darwin

package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/webhooks"
)

// A trigger, scheduled or not, rolls back by the stack's setting, and a
// rolled-back deploy is a failure.
func TestTriggeredDeployRollsBackByTheStacksSetting(t *testing.T) {
	for name, schedule := range map[string]*webhooks.DailySchedule{"incoming": nil, "schedule": {At: "03:00", Zone: "UTC"}} {
		t.Run(name, func(t *testing.T) {
			s, d, host, tr := hostAutomationRig(t)
			tr.Schedule = schedule
			host.actions = []string{"up", "recover"}
			host.outcome = "failed"
			host.resources = []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app"}, Verb: "recreate", State: "restored"}}

			got := run(d, tr, "one")
			if got.Status != "completed" || got.Outcome != "failure" || got.Reason != "rolled_back" || !host.last.GetRollback() {
				t.Fatalf("on: %+v %+v", got, host.last)
			}
			if recs := records(t, s); len(recs) != 1 || recs[0].RollbackState() != hostdeploy.RolledBack {
				t.Fatalf("records: %+v", recs)
			}
			if status := recordStatus(records(t, s)[0]); status.State != "failed" || status.Reason != "rolled_back" {
				t.Fatalf("status: %+v", status)
			}

			if err := s.store.SetAutoRollback("example", false); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Millisecond) // records are ordered by time
			host.outcome, host.resources = "succeeded", nil
			if got = run(d, tr, "two"); got.Outcome != "success" || host.last.GetRollback() {
				t.Fatalf("off: %+v %+v", got, host.last)
			}
		})
	}
}

func TestAPISetsAutoRollbackForTheOwnerOnly(t *testing.T) {
	s, _, _, _ := hostAutomationRig(t)
	for _, c := range []struct {
		name, body string
		header     map[string]string
		code       int
		want       bool
	}{
		{"nobody", `{"auto_rollback":false}`, nil, http.StatusUnauthorized, true},
		{"no choice", `{}`, bearer, http.StatusBadRequest, true},
		{"owner", `{"auto_rollback":false}`, bearer, http.StatusOK, false},
	} {
		r := httptest.NewRequest("PUT", "/api/stacks/example/auto-rollback", strings.NewReader(c.body))
		for k, v := range c.header {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		stack, err := s.store.Get("example")
		if err != nil || w.Code != c.code || stack.AutoRollback != c.want {
			t.Fatalf("%s: %d %s %v", c.name, w.Code, w.Body.String(), err)
		}
	}
}

// With the setting on, a host that cannot roll back is sent nothing.
func TestTriggeredDeployIsNotSentWithoutItsRollback(t *testing.T) {
	s, d, host, tr := hostAutomationRig(t)
	host.actions = []string{"up"}
	got := run(d, tr, "one")
	if got.Status != "rejected" || got.Reason != "rollback_unsupported" || host.applies != 0 || host.plans != 0 || len(records(t, s)) != 0 {
		t.Fatalf("%+v: %d plans, %d applies", got, host.plans, host.applies)
	}
}
