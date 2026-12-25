package web

import (
	"context"
	"errors"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
)

// A deploy the host declined for a passing reason changed nothing, so the same
// commit is sent again, three times in all.
func TestGitAutoDeploySendsADeclinedCommitAgain(t *testing.T) {
	for name, refusal := range map[string]*agentapi.Refusal{
		"lock":   {Reason: "stack_busy"},
		"engine": {Reason: "engine_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := newLocalDeployRig(t)
			gitAutoDeployStack(t, r)
			r.host.ApplyRefusal = refusal
			for try := 1; try <= 3; try++ {
				out, err := r.handler.deploys.AutoDeployGit(context.Background(), "g")
				if err != nil || !out.Deploy.Sent || r.host.Applies != try || out.Deploy.Record.Outcome != hostdeploy.OutcomeDeclined {
					t.Fatalf("try %d: %+v %v (applies %d)", try, out, err, r.host.Applies)
				}
			}
			out, err := r.handler.deploys.AutoDeployGit(context.Background(), "g")
			if err != nil || !out.AlreadySent || string(out.Sent.Reason) != refusal.Reason || r.host.Applies != 3 {
				t.Fatalf("after the limit: %+v %v (applies %d)", out, err, r.host.Applies)
			}
		})
	}
}

// Anything else is sent once: the answer may not be nothing, or will not change.
func TestGitAutoDeployDoesNotSendTheRestAgain(t *testing.T) {
	for _, reason := range []string{"data_unknown", "check_failed", "snapshot_failed", "image_unavailable", "ownership_conflict"} {
		t.Run(reason, func(t *testing.T) {
			r, _ := newLocalDeployRig(t)
			gitAutoDeployStack(t, r)
			r.host.ApplyRefusal = &agentapi.Refusal{Reason: reason}
			if out, err := r.handler.deploys.AutoDeployGit(context.Background(), "g"); err != nil || !out.Deploy.Sent {
				t.Fatalf("%+v %v", out, err)
			}
			if out, err := r.handler.deploys.AutoDeployGit(context.Background(), "g"); err != nil || !out.AlreadySent || r.host.Applies != 1 {
				t.Fatalf("again: %+v %v (applies %d)", out, err, r.host.Applies)
			}
		})
	}
}

// Waiting for the stack's lock in vain is not a failed pull.
func TestGitAutoDeploySaysTheStackIsBusy(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	gitAutoDeployStack(t, r)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := r.handler.deploys.AutoDeployGit(ctx, "g")
	if !errors.Is(err, deploys.ErrGitBusy) || errors.Is(err, deploys.ErrGitPull) || r.host.Applies != 0 {
		t.Fatalf("%v (applies %d)", err, r.host.Applies)
	}
}
