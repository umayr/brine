package web

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

// An upload refused because others are running says the host is busy, from
// this release's agent and from an older one's words, and nothing is applied.
func TestBusyHostSaysToTryAgain(t *testing.T) {
	for name, refusal := range map[string]error{
		"this release": agentapi.NewError(agentapi.ReasonBusy, "the host is busy with other uploads; try again"),
		"older":        agentapi.NewError(agentapi.ReasonLimitExceeded, "too many uploads are running"),
	} {
		r := rollbackRig(t, "paired")
		r.host.uploadRefusal = refusal
		_, err := r.handler.AutomateHostDeploy(context.Background(), "web", "api: k", hostdeploy.ActionUp, "", true, nil)
		if !errors.Is(err, hostdeploy.ErrHostBusy) || r.host.applies != 0 {
			t.Fatalf("%s: %v (applies %d)", name, err, r.host.applies)
		}
		if page := r.plan(nil); !strings.Contains(page, "The host is busy with other uploads; try again. Nothing was sent.") {
			t.Fatalf("%s: %s", name, page)
		}
	}
	// Another limit is not a busy host.
	r := rollbackRig(t, "paired")
	r.host.uploadRefusal = agentapi.NewError(agentapi.ReasonLimitExceeded, "the project is too large")
	_, err := r.handler.AutomateHostDeploy(context.Background(), "web", "api: k", hostdeploy.ActionUp, "", true, nil)
	if err == nil || errors.Is(err, hostdeploy.ErrHostBusy) {
		t.Fatal(err)
	}
}
