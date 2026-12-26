package web

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

// An upload refused because others are running says the host is busy, and
// nothing is applied.
func TestBusyHostSaysToTryAgain(t *testing.T) {
	t.Parallel()
	r := rollbackRig(t, "paired")
	r.host.UploadRefusal = agentapi.NewError(agentapi.ReasonBusy, "the host is busy with other uploads; try again")
	_, err := r.handler.Deploys.Run(context.Background(), "web", "api: k", hostdeploy.ActionUp, "", nil)
	if !errors.Is(err, hostdeploy.ErrHostBusy) || r.host.Applies != 0 {
		t.Fatalf("%v (applies %d)", err, r.host.Applies)
	}
	if page := r.plan(nil); !strings.Contains(page, "The host is busy with other uploads; try again. Nothing was sent.") {
		t.Fatal(page)
	}
	// A limit is not a busy host.
	r = rollbackRig(t, "paired")
	r.host.UploadRefusal = agentapi.NewError(agentapi.ReasonLimitExceeded, "the project is too large")
	_, err = r.handler.Deploys.Run(context.Background(), "web", "api: k", hostdeploy.ActionUp, "", nil)
	if err == nil || errors.Is(err, hostdeploy.ErrHostBusy) {
		t.Fatal(err)
	}
}
