package web

import (
	"context"
	"errors"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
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
			r.host.applyRefusal = refusal
			for try := 1; try <= 3; try++ {
				out, err := r.handler.AutoDeployGit(context.Background(), "g")
				if err != nil || !out.Deploy.Sent || r.host.applies != try || out.Deploy.Record.Outcome != hostdeploy.OutcomeDeclined {
					t.Fatalf("try %d: %+v %v (applies %d)", try, out, err, r.host.applies)
				}
			}
			out, err := r.handler.AutoDeployGit(context.Background(), "g")
			if err != nil || !out.AlreadySent || string(out.Sent.Reason) != refusal.Reason || r.host.applies != 3 {
				t.Fatalf("after the limit: %+v %v (applies %d)", out, err, r.host.applies)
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
			r.host.applyRefusal = &agentapi.Refusal{Reason: reason}
			if out, err := r.handler.AutoDeployGit(context.Background(), "g"); err != nil || !out.Deploy.Sent {
				t.Fatalf("%+v %v", out, err)
			}
			if out, err := r.handler.AutoDeployGit(context.Background(), "g"); err != nil || !out.AlreadySent || r.host.applies != 1 {
				t.Fatalf("again: %+v %v (applies %d)", out, err, r.host.applies)
			}
		})
	}
}

func TestPullTimedOut(t *testing.T) {
	for words, want := range map[string]bool{
		"Get https://r.example/v2/: net/http: TLS handshake timeout": true,
		"dial tcp 192.0.2.1:443: i/o timeout":                        true,
		// Docker 29 with the containerd image store, from a registry that accepts and never answers.
		`failed to do request: Head "https://localhost:5000/v2/app/manifests/v1": net/http: timeout awaiting response headers`: true,
		"unauthorized: authentication required": false,
		"manifest unknown":                      false,
		// Podman 4.9, when Dill's time limit ends a pull that never answered.
		"pull localhost:5000/app:v1: failed to decode message from stream: context deadline exceeded": true,
		"denied: requested access to the resource is denied (timeout)":                                false,
		"": false,
	} {
		if got := pullTimedOut(&agentapi.DeployResult{Detail: words}); got != want {
			t.Errorf("%q: %v", words, got)
		}
	}
}

// Waiting for the stack's lock in vain is not a failed pull.
func TestGitAutoDeploySaysTheStackIsBusy(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	gitAutoDeployStack(t, r)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := r.handler.AutoDeployGit(ctx, "g")
	if !errors.Is(err, ErrGitStackBusy) || errors.Is(err, ErrGitPull) || r.host.applies != 0 {
		t.Fatalf("%v (applies %d)", err, r.host.applies)
	}
}
