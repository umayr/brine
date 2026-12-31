package server

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
)

// The API's up, stop and down of a host stack plan and apply on the host, saved
// before they are sent, and what a person would have to read first is refused.
func TestAPILifecycleOfAHostStackRunsThroughTheHost(t *testing.T) {
	t.Parallel()
	s, _, host, _ := hostAutomationRig(t)
	hs := hostStacks{s}
	run := func(action string) (string, string, string) {
		r := httptest.NewRequest("POST", "/api/stacks/local/example/"+action, nil)
		out := hs.Run(r, "example", "owner", action, "")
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
	// A host without deploy access is sent nothing.
	host.readOnly = true
	if refused, _, _ := run("stop"); refused == "" || host.applies != 3 {
		t.Fatalf("read-only host: %q applies=%d", refused, host.applies)
	}
	host.readOnly = false
	// A stack that is gone is refused, and nothing is sent.
	if out := hs.Run(httptest.NewRequest("POST", "/", nil), "missing", "owner", "stop", ""); out.Refused == "" || host.applies != 3 {
		t.Fatalf("missing stack: %+v applies=%d", out, host.applies)
	}
}

// An API down of a stack Brine never deployed to the host is refused, and a
// stop of it is not: a down removes whatever carries the stack's name.
func TestAPIDownOfAStackBrineDidNotDeployIsRefused(t *testing.T) {
	t.Parallel()
	s, _, host, _ := hostAutomationRig(t)
	hs := hostStacks{s}
	r := httptest.NewRequest("POST", "/api/stacks/local/example/down", nil)
	if out := hs.Run(r, "example", "owner", "down", ""); out.Refused != "not_deployed_by_brine" || host.applies != 0 {
		t.Fatalf("down: %+v applies=%d", out, host.applies)
	}
	if out := hs.Run(r, "example", "owner", "stop", ""); out.Refused != "" || out.Outcome != "success" || host.applies != 1 {
		t.Fatalf("stop: %+v applies=%d", out, host.applies)
	}
	// Once Brine has deployed it, down is allowed.
	if out := hs.Run(r, "example", "owner", "up", ""); out.Refused != "" || out.Outcome != "success" {
		t.Fatalf("up: %+v", out)
	}
	if out := hs.Run(r, "example", "owner", "down", ""); out.Refused != "" || out.Outcome != "success" {
		t.Fatalf("down after up: %+v", out)
	}
}

// A teardown through the API is sent only with the stack's exact name, which
// is checked again here whatever the route checked.
func TestAPITeardownOfAHostStackNeedsTheExactName(t *testing.T) {
	t.Parallel()
	s, _, host, _ := hostAutomationRig(t)
	hs := hostStacks{s}
	r := httptest.NewRequest("POST", "/api/stacks/local/example/teardown", nil)
	if out := hs.Run(r, "example", "owner", "up", ""); out.Refused != "" || out.Outcome != "success" {
		t.Fatalf("up: %+v", out)
	}
	// The route refuses another name itself, so ask what is below it.
	for _, typed := range []string{"", "Example", "other"} {
		_, err := s.deploys.Run(context.Background(), "example", "api: owner", hostdeploy.ActionTeardown, typed, nil)
		if got := s.deploys.ReasonInFull(context.Background(), err); got != "confirmation_mismatch" || host.applies != 1 {
			t.Fatalf("typed %q: %v applies=%d", typed, err, host.applies)
		}
	}
	if out := hs.Run(r, "example", "owner", "teardown", "example"); out.Refused != "" || out.Outcome != "success" || host.applies != 2 || host.last.GetAction().String() != "DEPLOY_ACTION_TEARDOWN" {
		t.Fatalf("teardown: %+v applies=%d", out, host.applies)
	}
}

// Deleting a local stack with its containers takes it down through Brine's own
// agent. When its project cannot be read, the down runs by labels only with
// the name the person typed, and says so; nothing automated has that name.
func TestRemoveForDeleteRunsByLabelsOnlyWithTheTypedName(t *testing.T) {
	t.Parallel()
	s, _, host, _, enable := localAgentRig(t)
	enable()
	host.unevaluable = true
	hs := hostStacks{s}
	r := httptest.NewRequest("DELETE", "/api/stacks/h1/example", nil)
	for _, typed := range []string{"", "Example"} {
		if out := hs.Remove(r, "example", "owner", typed); out.Refused != "project_does_not_evaluate" || host.applies != 0 {
			t.Fatalf("typed %q: %+v applies=%d", typed, out, host.applies)
		}
	}
	if out := hs.Run(r, "example", "owner", "down", ""); out.Refused != "project_does_not_evaluate" || host.applies != 0 {
		t.Fatalf("the API's down with a name: %+v applies=%d", out, host.applies)
	}
	out := hs.Remove(r, "example", "owner", "example")
	if out.Refused != "" || out.Outcome != "success" || !out.ByLabels || host.applies != 1 || host.last.GetRecipe() != nil || host.last.GetAction() != agentapi.DeployAction_DEPLOY_ACTION_DOWN {
		t.Fatalf("with the name: %+v applies=%d last=%v", out, host.applies, host.last)
	}
}

// A source Brine cannot pack is refused as source_unavailable: nothing was sent.
func TestUnreadableSourceIsRefusedAsSourceUnavailable(t *testing.T) {
	t.Parallel()
	s, _, host, _ := hostAutomationRig(t)
	svc := hosttest.Requester(t, syntheticDir{host}, hostdeploy.NewStore(t.TempDir()))
	_, err := svc.Plan(context.Background(), hostdeploy.PlanInput{
		Stack: "example", Host: "h1", Actor: "owner", Entrypoint: "compose.pkl",
		Source: hostdeploy.Source{Kind: "workspace", Archive: func() (io.ReadCloser, error) { return nil, errors.New("synthetic unreadable file") }},
	})
	if got := s.deploys.Reason(err); got != "source_unavailable" || host.plans != 0 {
		t.Fatalf("%v: %s plans=%d", err, got, host.plans)
	}
}
